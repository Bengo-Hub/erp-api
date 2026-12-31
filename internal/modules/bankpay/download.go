package bankpay

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/idempotencykey"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// downloadScope marks the payments that were in a downloaded file.
const downloadScope = "payroll.bank_file"

// auditAction is the entry in the history of a payslip.
const auditAction = "Bank file"

// File is a payment file ready to send.
type File struct {
	Name string
	Mime string
	Body []byte
}

// Download writes the file. It refuses when the payments are not the ones the user saw: seen is the
// total of the preview. Who downloaded what is recorded first, so no file leaves without a trace.
// Nothing is marked as paid: only the bank knows whether the money went out.
func (s *Service) Download(ctx context.Context, tenantID, userID uuid.UUID, req Request, seen decimal.Decimal) (File, error) {
	p, err := s.Plan(ctx, tenantID, req)
	if err != nil {
		return File{}, err
	}
	switch {
	case len(p.NoPayer) > 0:
		return File{}, refuse.Because("Fill in the paying account first: %s.", strings.Join(p.NoPayer, ", "))
	case len(p.Batch.Payments) == 0:
		return File{}, refuse.Because("There is nobody to pay in this file.")
	case !p.Total.Equal(seen):
		return File{}, refuse.Because("The payments changed since you looked at them. Check the new list, then download.")
	}
	body, mime, err := p.Template.Value.Render(p.Batch)
	if err != nil {
		return File{}, fmt.Errorf("bank file: write: %w", err)
	}
	f := File{Name: fileName(p, req), Mime: mime, Body: body}
	if err := s.record(ctx, tenantID, userID, req, p); err != nil {
		return File{}, err
	}
	s.log.Info("audit: bank payment file downloaded", zap.String("tenant_id", tenantID.String()), zap.String("user_id", userID.String()),
		zap.String("source", req.Source), zap.String("month", req.Month.Format("2006-01")), zap.String("template", req.Template),
		zap.Int("payments", len(p.Batch.Payments)), zap.String("total", p.Total.StringFixed(2)), zap.Bool("again", req.Again))
	if err := s.rememberPayer(ctx, tenantID, req); err != nil {
		s.log.Warn("remember the paying account", zap.Error(err)) // the file is recorded, so it must go out
	}
	return f, nil
}

// record notes the payments of a file, and the download in the history of each payslip.
func (s *Service) record(ctx context.Context, tenantID, userID uuid.UUID, req Request, p *Plan) error {
	tx, err := s.orm.Tx(ctx)
	if err != nil {
		return fmt.Errorf("bank file: record: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	for ids := range slices.Chunk(p.paid, 500) {
		marks := make([]*ent.IdempotencyKeyCreate, len(ids))
		for i, id := range ids {
			marks[i] = tx.IdempotencyKey.Create().SetTenantID(tenantID).SetScope(downloadScope).SetKey(downloadKey(id)).SetStatus("processed")
		}
		// A payment that was in an earlier file keeps the date of the first one.
		if err := tx.IdempotencyKey.CreateBulk(marks...).OnConflictColumns(idempotencykey.FieldKey).Ignore().Exec(ctx); err != nil {
			return fmt.Errorf("bank file: record: %w", err)
		}
		if req.Source != SourcePayroll {
			continue
		}
		note := fmt.Sprintf("In the file %s of %d payments", p.Template.Value.Name, len(p.Batch.Payments))
		history := make([]*ent.PayslipAuditCreate, len(ids))
		for i, id := range ids {
			history[i] = tx.PayslipAudit.Create().SetTenantID(tenantID).SetPayslipID(id).SetAction(auditAction).SetRemarks(note)
			if userID != uuid.Nil {
				history[i].SetActionBy(userID)
			}
		}
		if err := tx.PayslipAudit.CreateBulk(history...).Exec(ctx); err != nil {
			return fmt.Errorf("bank file: payslip history: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("bank file: record: %w", err)
	}
	return nil
}

func downloadKey(id uuid.UUID) string { return downloadScope + "|" + id.String() }

// downloaded finds the payments that were in an earlier file, with the time of the first one.
func (s *Service) downloaded(ctx context.Context, tenantID uuid.UUID, dues []Due) (map[uuid.UUID]time.Time, error) {
	out := map[uuid.UUID]time.Time{}
	for part := range slices.Chunk(dues, chunk) {
		ids := map[string]uuid.UUID{}
		keys := make([]string, len(part))
		for i, d := range part {
			keys[i] = downloadKey(d.ID)
			ids[keys[i]] = d.ID
		}
		rows, err := s.orm.IdempotencyKey.Query().Where(idempotencykey.TenantID(tenantID), idempotencykey.KeyIn(keys...)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("bank file: earlier files: %w", err)
		}
		for _, r := range rows {
			out[ids[r.Key]] = r.CreatedAt
		}
	}
	return out, nil
}

// rememberPayer keeps the paying account for the next file with this template. An account from
// Treasury is kept by its id only, so its number stays in one place.
func (s *Service) rememberPayer(ctx context.Context, tenantID uuid.UUID, req Request) error {
	saved, err := inherited.Load[Payer](ctx, s.orm, tenantID, payersKey)
	if err != nil {
		return err
	}
	keep := req.Payer
	if keep.AccountID != nil {
		keep = Payer{AccountID: keep.AccountID, SortCode: keep.SortCode}
	}
	saved[req.Template] = keep
	return inherited.Save(ctx, s.orm, tenantID, payersKey, saved)
}

// fileName is like kcb-salaries-casual-2026-12.txt.
func fileName(p *Plan, req Request) string {
	words := strings.FieldsFunc(strings.ToLower(p.Template.Value.Name), func(r rune) bool {
		return r > unicode.MaxASCII || (!unicode.IsLetter(r) && !unicode.IsDigit(r))
	})
	words = append(words, req.Source, req.Month.Format("2006-01"))
	return strings.Join(words, "-") + "." + p.Template.Value.Extension
}
