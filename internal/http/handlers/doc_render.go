package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs"
	"github.com/Bengo-Hub/erp-api/internal/modules/doctemplates"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/exits"
	"github.com/Bengo-Hub/erp-api/internal/modules/people"
	platformauth "github.com/Bengo-Hub/erp-api/internal/platform/auth"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// docRenderer renders contracts and document templates for the authenticated routes and the
// public share links alike: tenant branding, the effective officer pay policy and the template
// resolution (employee terms, company template, platform template, built-in).
type docRenderer struct {
	emp      *employees.Service
	tpl      *doctemplates.Service
	branding *platformauth.BrandingClient
}

// baseInput is the company part of a render input: letterhead and pay policy.
func (d docRenderer) baseInput(ctx context.Context, tenantID uuid.UUID) employees.ContractTermsInput {
	in := employees.ContractTermsInput{Pay: d.tpl.EffectiveOfficerPay(ctx, tenantID)}
	if d.branding != nil {
		if slug := d.emp.TenantSlug(ctx, tenantID); slug != "" {
			if b, err := d.branding.GetBySlug(ctx, slug); err == nil && b != nil {
				in.CompanyName = b.Name
				in.CompanyAddress = b.Address
				in.CompanyContact = b.Contact()
				in.CompanyKraPin = b.KraPin
				in.PrimaryColor = b.PrimaryColor
				in.LogoURL = b.LogoURL
			}
		}
	}
	return in
}

// employeeInput adds an employee to a render input.
func (d docRenderer) employeeInput(ctx context.Context, tenantID uuid.UUID, emp *ent.Employee, empType, jobTitle string) employees.ContractTermsInput {
	in := d.baseInput(ctx, tenantID)
	in.EmployeeName = people.FullName(emp)
	in.JobTitle = jobTitle
	in.IsDirector = emp.IsDirector
	in.IsShareholder = emp.IsShareholder
	in.EmploymentType = empType
	in.Salary = d.emp.ContractSalary(ctx, tenantID, emp.ID)
	if emp.EmployeeNumber != nil {
		in.StaffNumber = *emp.EmployeeNumber
	}
	return in
}

// contract renders an employee's contract terms: the stored terms when saved, else the company,
// platform or built-in template of the type. source says which.
func (d docRenderer) contract(ctx context.Context, tenantID uuid.UUID, emp *ent.Employee, typeParam, jobTitle string) (body string, in employees.ContractTermsInput, source string, err error) {
	empType := employees.NormalizeEmploymentType(typeParam, emp.IsDirector, emp.IsShareholder)
	stored, err := d.emp.StoredContractTerms(ctx, tenantID, emp.ID)
	if err != nil {
		return "", in, "", err
	}
	tplBody, source, err := d.tpl.ContractBody(ctx, tenantID, stored, empType)
	if err != nil {
		return "", in, "", err
	}
	in = d.employeeInput(ctx, tenantID, emp, empType, jobTitle)
	return employees.RenderTemplate(tplBody, in), in, source, nil
}

// template renders a document template for the company, for one employee when employeeID is set.
func (d docRenderer) template(ctx context.Context, tenantID uuid.UUID, key string, employeeID *uuid.UUID, jobTitle string) (string, employees.ContractTermsInput, error) {
	v, err := d.tpl.EffectiveTemplate(ctx, tenantID, key)
	if err != nil {
		return "", employees.ContractTermsInput{}, err
	}
	empType := doctemplates.EmploymentTypeOf(key)
	if empType == "" {
		empType = employees.EmploymentShareholder
	}
	var in employees.ContractTermsInput
	if employeeID != nil {
		emp, err := d.emp.Get(ctx, tenantID, *employeeID)
		if err != nil {
			return "", in, err
		}
		in = d.employeeInput(ctx, tenantID, emp, empType, jobTitle)
	} else {
		in = d.baseInput(ctx, tenantID)
		in.EmploymentType = empType
		in.JobTitle = jobTitle
	}
	in.Title = v.Title
	in.CompanySignsOnly = key == doctemplates.KeyCertificateOfService
	return employees.RenderTemplate(v.BodyHTML, in), in, nil
}

// certificate renders a leaver's certificate of service from the company's template, signed by whoever
// issues it. A certificate that lacks one of the facts the law asks for is refused with what is missing.
func (d docRenderer) certificate(ctx context.Context, tenantID uuid.UUID, c *exits.Certificate, by employees.Signatory) (string, employees.ContractTermsInput, error) {
	v, err := d.tpl.EffectiveTemplate(ctx, tenantID, doctemplates.KeyCertificateOfService)
	if err != nil {
		return "", employees.ContractTermsInput{}, err
	}
	in := d.employeeInput(ctx, tenantID, c.Employee, employees.EmploymentPermanent, c.JobTitle)
	in.Title, in.CompanySignsOnly, in.Signatory = v.Title, true, by
	in.StartDate, in.LastDay, in.PlaceOfWork = c.StartDate, &c.LastDay, c.PlaceOfWork
	if missing := c.Missing(in.CompanyAddress); len(missing) > 0 {
		return "", in, refuse.Because("the certificate still lacks %s. Fill it in and try again", strings.Join(missing, ", "))
	}
	return employees.RenderTemplate(v.BodyHTML, in), in, nil
}

// export turns a rendered body into a PDF or Word file.
func exportDocument(format string, in employees.ContractTermsInput, body string) ([]byte, string, error) {
	switch format {
	case doctemplates.FormatPDF:
		b, err := employees.RenderContractPDF(in, body)
		return b, "application/pdf", err
	case doctemplates.FormatDOCX:
		b, err := docs.HTMLToDOCX(in.DocumentTitle(), in.CompanyName, body+in.SignatureHTML())
		return b, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", err
	}
	return nil, "", fmt.Errorf("unsupported format %q", format)
}

// safeFilename turns a title into a download name: lowercase letters, digits and hyphens.
func safeFilename(title, ext string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(title) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			dash = false
		} else if !dash && b.Len() > 0 {
			b.WriteByte('-')
			dash = true
		}
	}
	name := strings.TrimSuffix(b.String(), "-")
	if name == "" {
		name = "document"
	}
	if len(name) > 80 {
		name = name[:80]
	}
	return name + "." + ext
}

// sendDocument streams a document; inline lets a browser preview it instead of saving it.
func sendDocument(w http.ResponseWriter, body []byte, mime, filename string, inline bool) {
	disp := "attachment"
	if inline {
		disp = "inline"
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("Content-Disposition", fmt.Sprintf("%s; filename=%q", disp, filename))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(body)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// documentPage wraps a rendered body in a branded, standalone HTML page for the shared view.
// links maps a label to a URL offered as a download button.
func documentPage(in employees.ContractTermsInput, body string, links [][2]string) string {
	color := strings.TrimSpace(in.PrimaryColor)
	if !validHexColor(color) {
		color = "#6366f1"
	}
	company := html.EscapeString(firstNonEmpty(in.CompanyName, "Company document"))
	var b strings.Builder
	b.WriteString(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">`)
	b.WriteString(`<meta name="robots" content="noindex, nofollow"><title>` + html.EscapeString(in.DocumentTitle()) + ` | ` + company + `</title>`)
	b.WriteString(`<style>body{margin:0;background:#f4f4f5;color:#18181b;font:15px/1.6 system-ui,-apple-system,"Segoe UI",Roboto,sans-serif}` +
		`.page{max-width:820px;margin:24px auto;background:#fff;border-radius:12px;box-shadow:0 1px 3px rgba(0,0,0,.08);padding:40px 48px}` +
		`header{display:flex;align-items:center;gap:16px;border-bottom:3px solid ` + color + `;padding-bottom:16px;margin-bottom:24px}` +
		`header img{max-height:56px;max-width:160px}header .co{font-size:20px;font-weight:700;color:` + color + `}` +
		`header .addr{font-size:12px;color:#71717a}h1.title{text-align:center;font-size:18px;letter-spacing:.04em;margin:8px 0 24px}` +
		`h1,h2,h3,h4{color:` + color + `}table{border-collapse:collapse;width:100%}td,th{border:1px solid #d4d4d8;padding:6px 8px}` +
		`.actions{display:flex;gap:8px;justify-content:flex-end;margin-bottom:16px}.actions a{background:` + color + `;color:#fff;text-decoration:none;padding:8px 14px;border-radius:8px;font-size:13px}` +
		`@media (max-width:640px){.page{margin:0;border-radius:0;padding:20px 16px}}</style></head><body><div class="page">`)
	if len(links) > 0 {
		b.WriteString(`<div class="actions">`)
		for _, l := range links {
			b.WriteString(`<a href="` + html.EscapeString(l[1]) + `">` + html.EscapeString(l[0]) + `</a>`)
		}
		b.WriteString(`</div>`)
	}
	b.WriteString(`<header>`)
	if strings.HasPrefix(in.LogoURL, "https://") {
		b.WriteString(`<img src="` + html.EscapeString(in.LogoURL) + `" alt="">`)
	}
	b.WriteString(`<div><div class="co">` + company + `</div>`)
	if in.CompanyAddress != "" {
		b.WriteString(`<div class="addr">` + html.EscapeString(in.CompanyAddress) + `</div>`)
	}
	b.WriteString(`</div></header><h1 class="title">` + html.EscapeString(strings.ToUpper(in.DocumentTitle())) + `</h1>`)
	b.WriteString(`<main>` + body + `</main></div></body></html>`)
	return b.String()
}

// decodeJSONLimited decodes a JSON body of at most 512 KB, answering 400 on failure.
func decodeJSONLimited(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(io.LimitReader(r.Body, 512<<10)).Decode(v); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return false
	}
	return true
}

func validHexColor(s string) bool {
	if len(s) != 4 && len(s) != 7 || s[0] != '#' {
		return false
	}
	for _, r := range s[1:] {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}
