// Package sequence numbers the documents and the staff of a company. A company uses the standard format
// of a kind until it changes it, and gets a row of its own with the first number or the first change.
package sequence

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/authtenant"
	"github.com/Bengo-Hub/erp-api/internal/ent/documentsequence"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/modules/attendance"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// Service gives out numbers. The row of a kind is locked while a number is taken, so no number is given
// twice. Days and years are those of the company's time zone.
type Service struct {
	orm   *ent.Client
	clock func() time.Time
}

// New creates the Service.
func New(orm *ent.Client) *Service { return &Service{orm: orm, clock: time.Now} }

// Sequence is one kind of number of a company, with the number that comes next.
type Sequence struct {
	DocType string `json:"doc_type"`
	Format
	CurrentVal int64  `json:"current_val"`
	NextVal    int64  `json:"next_val"`
	Next       string `json:"next"`
}

// List returns every kind of number, those the company never used included.
func (s *Service) List(ctx context.Context, tenantID uuid.UUID) ([]Sequence, error) {
	now, err := s.now(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	rows, err := s.orm.DocumentSequence.Query().Where(documentsequence.TenantID(tenantID), documentsequence.DocTypeIn(kinds...)).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("sequence: list: %w", err)
	}
	own := make(map[string]*ent.DocumentSequence, len(rows))
	for _, r := range rows {
		own[r.DocType] = r
	}
	out := make([]Sequence, 0, len(kinds))
	for _, kind := range kinds {
		row := own[kind]
		if row == nil {
			if row, err = unused(ctx, s.orm, tenantID, kind); err != nil {
				return nil, err
			}
		}
		v, err := view(ctx, s.orm, row, now)
		if err != nil {
			return nil, err
		}
		out = append(out, *v)
	}
	return out, nil
}

// Save changes the format of a kind. The counter goes on.
func (s *Service) Save(ctx context.Context, tenantID uuid.UUID, kind string, f Format) (*Sequence, error) {
	f.Prefix = strings.TrimSpace(f.Prefix)
	if err := f.check(); err != nil {
		return nil, err
	}
	now, err := s.now(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var out *Sequence
	err = s.locked(ctx, tenantID, kind, func(tx *ent.Client, row *ent.DocumentSequence) error {
		u := row.Update().SetPrefix(f.Prefix).SetSeparator(f.Separator).SetDateFormat(f.DateFormat).SetPadding(f.Padding).SetResetFreq(f.ResetFreq)
		if row.CurrentVal > 0 {
			u.SetLastReset(since(row)) // this change is not the day the counter started
		}
		saved, err := u.Save(ctx)
		if err != nil {
			return fmt.Errorf("sequence: save: %w", err)
		}
		out, err = view(ctx, tx, saved, now)
		return err
	})
	return out, err
}

// GenerateNumber gives out the next number of a kind.
func (s *Service) GenerateNumber(ctx context.Context, tenantID uuid.UUID, kind string) (string, error) {
	now, err := s.now(ctx, tenantID)
	if err != nil {
		return "", err
	}
	var number string
	err = s.locked(ctx, tenantID, kind, func(tx *ent.Client, row *ent.DocumentSequence) error {
		var val int64
		var again bool
		if val, number, again, err = next(ctx, tx, row, now); err != nil {
			return err
		}
		u := row.Update().SetCurrentVal(val)
		if again || row.LastReset == nil {
			u.SetLastReset(now)
		}
		if err := u.Exec(ctx); err != nil {
			return fmt.Errorf("sequence: count: %w", err)
		}
		return nil
	})
	return number, err
}

// GenerateEmployeeNumber gives out the next staff number, e.g. ACME/2027/001.
func (s *Service) GenerateEmployeeNumber(ctx context.Context, tenantID uuid.UUID) (string, error) {
	return s.GenerateNumber(ctx, tenantID, DocTypeEmployeeNumber)
}

// PeekEmployeeNumber is the staff number that comes next. Nothing is taken.
func (s *Service) PeekEmployeeNumber(ctx context.Context, tenantID uuid.UUID) (string, error) {
	now, err := s.now(ctx, tenantID)
	if err != nil {
		return "", err
	}
	row, err := s.orm.DocumentSequence.Query().Where(documentsequence.TenantID(tenantID), documentsequence.DocType(DocTypeEmployeeNumber)).Only(ctx)
	if ent.IsNotFound(err) {
		row, err = unused(ctx, s.orm, tenantID, DocTypeEmployeeNumber)
	}
	if err != nil {
		return "", fmt.Errorf("sequence: staff number: %w", err)
	}
	_, number, _, err := next(ctx, s.orm, row, now)
	return number, err
}

// RestartEmployeeNumbers starts the staff numbers at one again and gives out the first n. A number of a
// removed record is left out, because that person's old papers carry it.
func (s *Service) RestartEmployeeNumbers(ctx context.Context, tenantID uuid.UUID, n int) ([]string, error) {
	now, err := s.now(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	numbers := make([]string, 0, n)
	err = s.locked(ctx, tenantID, DocTypeEmployeeNumber, func(tx *ent.Client, row *ent.DocumentSequence) error {
		gone, err := tx.Employee.Query().Where(employee.TenantID(tenantID), employee.Deleted(true), employee.EmployeeNumberNotNil()).
			Select(employee.FieldEmployeeNumber).Strings(ctx)
		if err != nil {
			return fmt.Errorf("sequence: numbers of removed records: %w", err)
		}
		keep := make(map[string]bool, len(gone))
		for _, number := range gone {
			keep[number] = true
		}
		var val int64
		for f := formatOf(row); len(numbers) < n; {
			val++
			if number := f.number(val, now); !keep[number] {
				numbers = append(numbers, number)
			}
		}
		if err := row.Update().SetCurrentVal(val).SetLastReset(now).Exec(ctx); err != nil {
			return fmt.Errorf("sequence: restart: %w", err)
		}
		return nil
	})
	return numbers, err
}

// next is the value and the number that follow, and whether the counter starts again with it. A staff
// number somebody typed by hand is skipped.
func next(ctx context.Context, orm *ent.Client, row *ent.DocumentSequence, now time.Time) (val int64, number string, again bool, err error) {
	f := formatOf(row)
	val = row.CurrentVal + 1
	if again = row.CurrentVal > 0 && f.startsAgain(since(row), now); again {
		val = 1
	}
	for ; ; val++ {
		number = f.number(val, now)
		if row.DocType != DocTypeEmployeeNumber {
			return val, number, again, nil
		}
		taken, err := orm.Employee.Query().Where(employee.TenantID(row.TenantID), employee.EmployeeNumber(number)).Exist(ctx)
		if err != nil {
			return 0, "", false, fmt.Errorf("sequence: is %s taken: %w", number, err)
		}
		if !taken {
			return val, number, again, nil
		}
	}
}

// since is the moment the counter counts from. Older rows have none; they last changed with a number.
func since(row *ent.DocumentSequence) time.Time {
	if row.LastReset != nil {
		return *row.LastReset
	}
	return row.UpdatedAt
}

func formatOf(row *ent.DocumentSequence) Format {
	return Format{Prefix: row.Prefix, Separator: row.Separator, DateFormat: row.DateFormat, Padding: row.Padding, ResetFreq: row.ResetFreq}
}

func view(ctx context.Context, orm *ent.Client, row *ent.DocumentSequence, now time.Time) (*Sequence, error) {
	val, number, _, err := next(ctx, orm, row, now)
	if err != nil {
		return nil, err
	}
	return &Sequence{DocType: row.DocType, Format: formatOf(row), CurrentVal: row.CurrentVal, NextVal: val, Next: number}, nil
}

// now is the time at the company.
func (s *Service) now(ctx context.Context, tenantID uuid.UUID) (time.Time, error) {
	zone, err := attendance.CompanyZone(ctx, s.orm, tenantID)
	if err != nil {
		return time.Time{}, fmt.Errorf("sequence: company time zone: %w", err)
	}
	return s.clock().In(zone), nil
}

// unused is the row of a kind the company has not used yet, in the standard format and not saved.
func unused(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, kind string) (*ent.DocumentSequence, error) {
	f := standards[kind]
	if kind == DocTypeEmployeeNumber {
		slug, err := orm.AuthTenant.Query().Where(authtenant.ID(tenantID)).Select(authtenant.FieldSlug).Strings(ctx)
		if err != nil {
			return nil, fmt.Errorf("sequence: company name: %w", err)
		}
		if name := strings.NewReplacer("-", "", "_", "", " ", "").Replace(strings.Join(slug, "")); name != "" {
			f.Prefix = strings.ToUpper(name)
		}
	}
	return &ent.DocumentSequence{TenantID: tenantID, DocType: kind, Prefix: f.Prefix, Separator: f.Separator,
		DateFormat: f.DateFormat, Padding: f.Padding, ResetFreq: f.ResetFreq}, nil
}

// locked runs fn in a transaction that holds the row of a kind, and makes the row first when there is none.
func (s *Service) locked(ctx context.Context, tenantID uuid.UUID, kind string, fn func(tx *ent.Client, row *ent.DocumentSequence) error) error {
	if _, known := standards[kind]; !known {
		return refuse.Because("There are no numbers for this kind of document.")
	}
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return fmt.Errorf("sequence: begin: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	find := func() (*ent.DocumentSequence, error) {
		return tx.DocumentSequence.Query().Where(documentsequence.TenantID(tenantID), documentsequence.DocType(kind)).ForUpdate().Only(ctx)
	}
	row, err := find()
	if ent.IsNotFound(err) {
		first, ferr := unused(ctx, tx.Client(), tenantID, kind)
		if ferr != nil {
			return ferr
		}
		// Ignore waits for another request that is making the same row.
		if err = tx.DocumentSequence.Create().SetTenantID(tenantID).SetDocType(kind).SetPrefix(first.Prefix).SetSeparator(first.Separator).
			SetDateFormat(first.DateFormat).SetPadding(first.Padding).SetResetFreq(first.ResetFreq).
			OnConflictColumns(documentsequence.FieldTenantID, documentsequence.FieldDocType).Ignore().Exec(ctx); err == nil {
			row, err = find()
		}
	}
	if err != nil {
		return fmt.Errorf("sequence: lock %s: %w", kind, err)
	}
	if err := fn(tx.Client(), row); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sequence: commit: %w", err)
	}
	return nil
}
