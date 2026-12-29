package doctemplates

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// Template sources, from most to least specific.
const (
	SourceEmployee = "employee" // the employee's own saved contract terms
	SourceTenant   = "tenant"   // the company's customised template
	SourcePlatform = "platform" // the platform tenant's template
	SourceBuiltIn  = "built_in" // the code-defined template
)

// Template keys.
const (
	ContractKeyPrefix        = "contract:"
	KeyShareholdersAgreement = "governance:shareholders_agreement"
	KeyCertificateOfService  = "letter:certificate_of_service"
)

// maxTemplateBytes bounds a stored template body.
const maxTemplateBytes = 256 << 10

// Template is one stored template (an entry of the "document_templates" AppSetting map).
type Template struct {
	Title     string    `json:"title"`
	BodyHTML  string    `json:"body_html"`
	UpdatedBy string    `json:"updated_by,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TemplateView is a template as a company sees it.
type TemplateView struct {
	Key      string `json:"key"`
	Title    string `json:"title"`
	BodyHTML string `json:"body_html"`
	// Source is tenant (customised), platform or built_in (both shown as the platform default).
	Source     string     `json:"source"`
	Customised bool       `json:"customised"`
	UpdatedBy  string     `json:"updated_by,omitempty"`
	UpdatedAt  *time.Time `json:"updated_at,omitempty"`
	// EmploymentType is set for contract templates.
	EmploymentType string `json:"employment_type,omitempty"`
}

var contractTypes = []string{
	employees.EmploymentDirector, employees.EmploymentShareholder, employees.EmploymentDirectorShareholder,
	employees.EmploymentPermanent, employees.EmploymentContractor, employees.EmploymentCasual, employees.EmploymentInternship,
}

// TemplateKeys lists every template a company can customise.
func TemplateKeys() []string {
	keys := make([]string, 0, len(contractTypes)+2)
	for _, t := range contractTypes {
		keys = append(keys, ContractKeyPrefix+t)
	}
	return append(keys, KeyCertificateOfService, KeyShareholdersAgreement)
}

// ValidKey reports whether key is a known template key.
func ValidKey(key string) bool {
	for _, k := range TemplateKeys() {
		if k == key {
			return true
		}
	}
	return false
}

// ContractKey is the template key of an employment type.
func ContractKey(empType string) string { return ContractKeyPrefix + empType }

// EmploymentTypeOf returns the employment type of a contract key, or "" for other keys.
func EmploymentTypeOf(key string) string {
	if t, ok := strings.CutPrefix(key, ContractKeyPrefix); ok {
		return t
	}
	return ""
}

var typeTitles = map[string]string{
	employees.EmploymentDirector:            "Director terms of engagement",
	employees.EmploymentShareholder:         "Shareholder terms",
	employees.EmploymentDirectorShareholder: "Director and shareholder terms of engagement",
	employees.EmploymentPermanent:           "Permanent employment contract",
	employees.EmploymentContractor:          "Independent contractor agreement",
	employees.EmploymentCasual:              "Casual engagement terms",
	employees.EmploymentInternship:          "Internship agreement",
}

// builtIn is the code-defined template of a key.
func builtIn(key string) Template {
	switch key {
	case KeyShareholdersAgreement:
		return Template{Title: "Shareholders' agreement", BodyHTML: shareholdersAgreementHTML}
	case KeyCertificateOfService:
		return Template{Title: "Certificate of service", BodyHTML: certificateOfServiceHTML}
	}
	t := EmploymentTypeOf(key)
	return Template{Title: typeTitles[t], BodyHTML: employees.BuiltInTemplate(t)}
}

func (s *Service) loadTemplates(ctx context.Context, tenantID uuid.UUID) (platform, own map[string]Template, err error) {
	if s.system != uuid.Nil {
		if platform, err = inherited.Load[Template](ctx, s.orm, s.system, KeyTemplates); err != nil {
			return nil, nil, err
		}
	}
	if tenantID != s.system {
		if own, err = inherited.Load[Template](ctx, s.orm, tenantID, KeyTemplates); err != nil {
			return nil, nil, err
		}
	}
	return platform, own, nil
}

func resolveTemplate(key string, platform, own map[string]Template) TemplateView {
	v := TemplateView{Key: key, EmploymentType: EmploymentTypeOf(key)}
	pick := func(t Template, src string) {
		v.Title, v.BodyHTML, v.Source, v.UpdatedBy = t.Title, t.BodyHTML, src, t.UpdatedBy
		if !t.UpdatedAt.IsZero() {
			at := t.UpdatedAt
			v.UpdatedAt = &at
		}
	}
	switch {
	case own != nil && strings.TrimSpace(own[key].BodyHTML) != "":
		pick(own[key], SourceTenant)
		v.Customised = true
	case platform != nil && strings.TrimSpace(platform[key].BodyHTML) != "":
		pick(platform[key], SourcePlatform)
	default:
		pick(builtIn(key), SourceBuiltIn)
	}
	if v.Title == "" {
		v.Title = builtIn(key).Title
	}
	return v
}

// ListTemplates returns every template as the company sees it. For the platform tenant, tenant
// rows are its own platform rows, so Customised marks a saved platform template.
func (s *Service) ListTemplates(ctx context.Context, tenantID uuid.UUID) ([]TemplateView, error) {
	platform, own, err := s.loadTemplates(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	if tenantID == s.system {
		platform, own = nil, platform
	}
	out := make([]TemplateView, 0, len(TemplateKeys()))
	for _, k := range TemplateKeys() {
		out = append(out, resolveTemplate(k, platform, own))
	}
	return out, nil
}

// EffectiveTemplate returns one template as the company sees it.
func (s *Service) EffectiveTemplate(ctx context.Context, tenantID uuid.UUID, key string) (TemplateView, error) {
	if !ValidKey(key) {
		return TemplateView{}, fmt.Errorf("%w: unknown template %q", ErrInvalid, key)
	}
	platform, own, err := s.loadTemplates(ctx, tenantID)
	if err != nil {
		return TemplateView{}, err
	}
	if tenantID == s.system {
		platform, own = nil, platform
	}
	return resolveTemplate(key, platform, own), nil
}

// SaveTemplate stores a company's customised template (copy-on-write), or the platform's when
// tenantID is the system tenant.
func (s *Service) SaveTemplate(ctx context.Context, tenantID uuid.UUID, key, title, body, by string) (TemplateView, error) {
	if !ValidKey(key) {
		return TemplateView{}, fmt.Errorf("%w: unknown template %q", ErrInvalid, key)
	}
	if strings.TrimSpace(body) == "" {
		return TemplateView{}, fmt.Errorf("%w: body_html is required", ErrInvalid)
	}
	if len(body) > maxTemplateBytes {
		return TemplateView{}, fmt.Errorf("%w: body_html is larger than %d KB", ErrInvalid, maxTemplateBytes>>10)
	}
	if strings.Contains(strings.ToLower(body), "<script") {
		return TemplateView{}, fmt.Errorf("%w: scripts are not allowed in templates", ErrInvalid)
	}
	m, err := inherited.Load[Template](ctx, s.orm, tenantID, KeyTemplates)
	if err != nil {
		return TemplateView{}, err
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = builtIn(key).Title
	}
	m[key] = Template{Title: title, BodyHTML: body, UpdatedBy: by, UpdatedAt: time.Now().UTC()}
	if err := inherited.Save(ctx, s.orm, tenantID, KeyTemplates, m); err != nil {
		return TemplateView{}, err
	}
	return s.EffectiveTemplate(ctx, tenantID, key)
}

// ResetTemplate deletes the company's entry for key so it inherits the platform template again.
func (s *Service) ResetTemplate(ctx context.Context, tenantID uuid.UUID, key string) (TemplateView, error) {
	if !ValidKey(key) {
		return TemplateView{}, fmt.Errorf("%w: unknown template %q", ErrInvalid, key)
	}
	m, err := inherited.Load[Template](ctx, s.orm, tenantID, KeyTemplates)
	if err != nil {
		return TemplateView{}, err
	}
	if _, ok := m[key]; ok {
		delete(m, key)
		if len(m) == 0 {
			err = inherited.Delete(ctx, s.orm, tenantID, KeyTemplates)
		} else {
			err = inherited.Save(ctx, s.orm, tenantID, KeyTemplates, m)
		}
		if err != nil {
			return TemplateView{}, err
		}
	}
	return s.EffectiveTemplate(ctx, tenantID, key)
}

// ContractBody resolves the body of an employee's contract: the employee's saved terms, else
// the company template of the type, else the platform template, else the built-in one. The
// result still carries placeholders; render it with employees.RenderTemplate.
func (s *Service) ContractBody(ctx context.Context, tenantID uuid.UUID, storedTerms, empType string) (body, source string, err error) {
	if strings.TrimSpace(storedTerms) != "" {
		return storedTerms, SourceEmployee, nil
	}
	if s == nil {
		return employees.BuiltInTemplate(empType), SourceBuiltIn, nil
	}
	v, err := s.EffectiveTemplate(ctx, tenantID, ContractKey(empType))
	if err != nil {
		return employees.BuiltInTemplate(empType), SourceBuiltIn, err
	}
	return v.BodyHTML, v.Source, nil
}
