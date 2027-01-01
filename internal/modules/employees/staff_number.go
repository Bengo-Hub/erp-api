package employees

import (
	"context"
	"fmt"
	"strings"

	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/sqljson"
	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeebenefit"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// metaMemberNumber is where a pay component keeps the person's member number (payrollsettings).
const metaMemberNumber = "reference"

// moved is a staff number that changed.
type moved struct{ from, to string }

func numberOf(e *ent.Employee) string {
	if e.EmployeeNumber == nil {
		return ""
	}
	return *e.EmployeeNumber
}

// staffNumber is the number a record gets: the one HR typed when nobody else on staff has it, or the
// next of the company. A new record has no id yet.
func (s *Service) staffNumber(ctx context.Context, tenantID, id uuid.UUID, typed string) (string, error) {
	typed = strings.TrimSpace(typed)
	if typed == "" {
		if s.seq == nil {
			return "", nil
		}
		number, err := s.seq.GenerateEmployeeNumber(ctx, tenantID)
		if err != nil {
			return "", fmt.Errorf("employees: staff number: %w", err)
		}
		return number, nil
	}
	holder, err := s.orm.Employee.Query().
		Where(employee.TenantID(tenantID), employee.IDNEQ(id), employee.Deleted(false), employee.EmployeeNumberEqualFold(typed)).First(ctx)
	if ent.IsNotFound(err) {
		return typed, nil
	}
	if err != nil {
		return "", fmt.Errorf("employees: who has the staff number: %w", err)
	}
	return "", refuse.Because("%s already has the staff number %s.", people.FullName(holder), typed)
}

// NextNumber is the staff number a new employee gets when HR types none.
func (s *Service) NextNumber(ctx context.Context, tenantID uuid.UUID) (string, error) {
	if s.seq == nil {
		return "", nil
	}
	return s.seq.PeekEmployeeNumber(ctx, tenantID)
}

// RenumberEmployees gives everybody on record a new staff number, from the first number on, in the order
// they were added. Payslips and contracts name the record, not the number. It returns how many changed.
func (s *Service) RenumberEmployees(ctx context.Context, tenantID uuid.UUID) (int, error) {
	if s.seq == nil {
		return 0, fmt.Errorf("employees: no staff numbers are set up")
	}
	staff, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.Deleted(false)).
		Order(ent.Asc(employee.FieldCreatedAt, employee.FieldID)).All(ctx)
	if err != nil {
		return 0, fmt.Errorf("employees: renumber: %w", err)
	}
	numbers, err := s.seq.RestartEmployeeNumbers(ctx, tenantID, len(staff))
	if err != nil {
		return 0, fmt.Errorf("employees: restart staff numbers: %w", err)
	}
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return 0, fmt.Errorf("employees: renumber: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	changed := map[uuid.UUID]moved{}
	for i, e := range staff {
		if numberOf(e) == numbers[i] {
			continue
		}
		if err := tx.Employee.UpdateOneID(e.ID).SetEmployeeNumber(numbers[i]).Exec(ctx); err != nil {
			return 0, fmt.Errorf("employees: renumber: %w", err)
		}
		changed[e.ID] = moved{numberOf(e), numbers[i]}
	}
	if err := moveMemberNumbers(ctx, tx.Client(), tenantID, changed); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("employees: renumber: %w", err)
	}
	return len(changed), nil
}

// moveMemberNumbers lets a welfare or SACCO number that was the staff number follow it. A member number
// of its own stays.
func moveMemberNumbers(ctx context.Context, orm *ent.Client, tenantID uuid.UUID, changed map[uuid.UUID]moved) error {
	if len(changed) == 0 {
		return nil
	}
	ids := make([]uuid.UUID, 0, len(changed))
	for id := range changed {
		ids = append(ids, id)
	}
	rows, err := orm.EmployeeBenefit.Query().Where(employeebenefit.TenantID(tenantID), employeebenefit.EmployeeIDIn(ids...),
		func(sel *entsql.Selector) {
			sel.Where(sqljson.HasKey(sel.C(employeebenefit.FieldMetadata), sqljson.Path(metaMemberNumber)))
		}).All(ctx)
	if err != nil {
		return fmt.Errorf("employees: member numbers: %w", err)
	}
	for _, r := range rows {
		c := changed[r.EmployeeID]
		if member, _ := r.Metadata[metaMemberNumber].(string); c.from == "" || member != c.from {
			continue
		}
		if err := r.Update().SetMetadata(withMeta(r.Metadata, metaMemberNumber, c.to)).Exec(ctx); err != nil {
			return fmt.Errorf("employees: member number: %w", err)
		}
	}
	return nil
}
