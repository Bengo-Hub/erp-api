package handlers

import (
	"cmp"
	"context"
	"fmt"
	"html"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/casualpayment"
	"github.com/Bengo-Hub/erp-api/internal/ent/payslip"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs/builders"
	"github.com/Bengo-Hub/erp-api/internal/modules/doctemplates"
	"github.com/Bengo-Hub/erp-api/internal/modules/payemails"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
	"github.com/Bengo-Hub/erp-api/internal/modules/taxcards"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// PayEmailFiles makes the attachments of the e-mails about pay, with the same makers as the downloads.
type PayEmailFiles struct {
	docs  *DocumentsHandler
	exits *ExitsHandler
	cards *taxcards.Service
}

func NewPayEmailFiles(d *DocumentsHandler, e *ExitsHandler, cards *taxcards.Service) PayEmailFiles {
	return PayEmailFiles{docs: d, exits: e, cards: cards}
}

const pdfMime = "application/pdf"

// Files implements payemails.Files.
func (f PayEmailFiles) Files(ctx context.Context, tenantID uuid.UUID, it payemails.Item) ([]payemails.File, error) {
	switch it.Kind {
	case payemails.KindPayslip, payemails.KindFinal:
		p, err := f.docs.payroll.GetPayslip(ctx, tenantID, it.ID)
		if err != nil {
			return nil, err
		}
		file, err := f.payslip(ctx, tenantID, p, it)
		return []payemails.File{file}, err
	case payemails.KindVoucher:
		v, err := f.docs.payroll.GetConsultantVoucher(ctx, tenantID, it.ID)
		if err != nil {
			return nil, err
		}
		body, mime, err := f.docs.docs.Generate(f.docs.voucherDocument(ctx, tenantID, v), docs.FormatPDF)
		return []payemails.File{{Name: safeFilename("payment voucher "+cmp.Or(v.DocNumber, it.Name), "pdf"), Mime: mime,
			Title: "Payment voucher " + v.DocNumber, Body: body}}, err
	case payemails.KindCasual:
		body, err := f.advice(ctx, tenantID, it)
		return []payemails.File{{Name: safeFilename("payment advice "+it.Name, "pdf"), Mime: pdfMime, Title: "Payment advice", Body: body}}, err
	case payemails.KindExit:
		return f.leaver(ctx, tenantID, it)
	case payemails.KindTaxCard, payemails.KindTaxReminder:
		cards, err := f.cards.ByID(ctx, tenantID, it.ID)
		if err != nil {
			return nil, err
		}
		if len(cards) == 0 {
			return nil, refuse.Because("there is no pay on record for %d", it.Month.Year())
		}
		file, err := f.docs.taxCardFile(ctx, tenantID, cards[0])
		return []payemails.File{file}, err
	}
	return nil, refuse.Because("there is no file for this kind of email")
}

func (f PayEmailFiles) payslip(ctx context.Context, tenantID uuid.UUID, p *ent.Payslip, it payemails.Item) (payemails.File, error) {
	emp, err := f.docs.payroll.GetEmployee(ctx, tenantID, p.EmployeeID)
	if err != nil && !ent.IsNotFound(err) {
		return payemails.File{}, err
	}
	body, _, mime, err := f.docs.payslipPDFBytes(ctx, tenantID, p, emp)
	if err != nil {
		return payemails.File{}, err
	}
	title := "Payslip"
	if it.Kind != payemails.KindPayslip {
		title = "Final payslip"
	}
	if p.PaymentPeriod != nil {
		title += " for " + p.PaymentPeriod.UTC().Format("January 2006")
	}
	return payemails.File{Name: safeFilename(title+" "+it.Name, "pdf"), Mime: mime, Title: title, Body: body}, nil
}

// leaver is the certificate of service and, once the final pay is approved, the final payslip and the tax
// card of the year. The certificate is the person's by law, so it waits for nothing but its own facts.
func (f PayEmailFiles) leaver(ctx context.Context, tenantID uuid.UUID, it payemails.Item) ([]payemails.File, error) {
	c, err := f.exits.svc.Certificate(ctx, tenantID, it.ID)
	if err != nil {
		return nil, err
	}
	by := f.exits.who.signatory(ctx, tenantID, f.exits.doc.emp, c.HandledBy)
	body, in, err := f.exits.doc.certificate(ctx, tenantID, c, by)
	if err != nil {
		return nil, err
	}
	pdf, mime, err := exportDocument(doctemplates.FormatPDF, in, body)
	if err != nil {
		return nil, err
	}
	out := []payemails.File{{Name: safeFilename(in.DocumentTitle()+" "+in.EmployeeName, "pdf"), Mime: mime, Title: in.DocumentTitle(), Body: pdf}}

	x, err := f.docs.orm.EmployeeExit.Get(ctx, it.ID)
	if err != nil {
		return nil, err
	}
	if x.FinalPayslipID == nil {
		return out, nil
	}
	p, err := f.docs.orm.Payslip.Query().Where(payslip.TenantID(tenantID), payslip.ID(*x.FinalPayslipID), payslip.DeleteStatus(false)).Only(ctx)
	if ent.IsNotFound(err) || err == nil && !payroll.IsReleased(p) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	slip, err := f.payslip(ctx, tenantID, p, it)
	if err != nil {
		return nil, err
	}
	out = append(out, slip)
	cards, err := f.cards.Of(ctx, tenantID, x.LastWorkingDay.Year(), x.EmployeeID)
	if err != nil {
		return nil, err
	}
	if len(cards) == 0 || !cards[0].Ready {
		return out, nil
	}
	card, err := f.docs.taxCardFile(ctx, tenantID, cards[0])
	return append(out, card), err
}

// wageUnits is how a payment advice counts the work.
var wageUnits = map[casualpayment.WageType]string{
	casualpayment.WageTypeDailyWages: "days", casualpayment.WageTypeHourlyWages: "hours",
	casualpayment.WageTypeOvertime15x: "hours of overtime", casualpayment.WageTypeOvertime2x: "hours of overtime",
}

var paymentWays = map[string]string{
	"bank_transfer": "Bank transfer", "equity_bank": "Bank transfer", "mobile_money": "Mobile money", "cash": "Cash", "cheque": "Cheque",
}

// advice tells somebody who did a piece of work what they are paid for it.
func (f PayEmailFiles) advice(ctx context.Context, tenantID uuid.UUID, it payemails.Item) ([]byte, error) {
	c, err := f.docs.payroll.GetCasualPayment(ctx, tenantID, it.ID)
	if err != nil {
		return nil, err
	}
	ti := f.docs.tenantInfo(ctx, tenantID)
	var b strings.Builder
	row := func(label, value string) {
		if value != "" {
			fmt.Fprintf(&b, "<tr><td>%s</td><td>%s</td></tr>", html.EscapeString(label), html.EscapeString(value))
		}
	}
	day := func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.Format("2 January 2006")
	}
	b.WriteString("<table>")
	row("Paid to", it.Name)
	row("Work", it.Work)
	row("Date of the work", day(c.WorkDate))
	if unit := wageUnits[c.WageType]; unit != "" {
		row("Calculation", fmt.Sprintf("%s %s at KES %s", c.Quantity.String(), unit, builders.Grouped(c.Rate.StringFixed(2))))
	}
	row("Amount", "KES "+builders.Grouped(c.Amount.StringFixed(2)))
	row("Way of paying", paymentWays[c.PaymentOption])
	row("Payment date", day(c.PaymentDate))
	b.WriteString("</table>")
	if c.SettlementMode == casualpayment.SettlementModeReimburseEngager && strings.TrimSpace(c.WorkerName) != "" {
		fmt.Fprintf(&b, "<p>This pays you back for what you paid %s.</p>", html.EscapeString(strings.TrimSpace(c.WorkerName)))
	}
	signer := docs.LetterSigner{For: "Approved for " + ti.Name}
	if c.ApproverID != nil {
		signer.Name = f.docs.signers().name(ctx, tenantID, *c.ApproverID)
	}
	if c.ApprovedAt != nil {
		signer.Date = c.ApprovedAt.Format("2 January 2006")
	}
	return docs.LetterPDF(docs.Letter{Company: ti.Name, Address: ti.Address, TaxPIN: ti.TaxPIN, LogoURL: ti.LogoURL, PrimaryColor: ti.PrimaryColor,
		Title: "Payment advice", Signers: []docs.LetterSigner{signer}}, b.String())
}
