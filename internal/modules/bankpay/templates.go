// Package bankpay fills a bank's payment file with the people a company owes money: the approved
// payslips of a month, casual work, consultant vouchers or advances. The file itself is written by
// the bankfile package.
package bankpay

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/bankfile"
	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
	"github.com/Bengo-Hub/erp-api/internal/platform/refuse"
)

// app_settings keys.
const (
	templatesKey = "payroll.bank_templates" // what a company changed on a template, and its own templates
	payersKey    = "payroll.bank_payers"    // the paying account last used with each template
)

const maxTemplates = 50

// Template is a bank file template as one company sees it.
type Template = inherited.Item[bankfile.Template]

var templates = inherited.Keyed[bankfile.Template]{
	Key: templatesKey,
	Defaults: func() map[string]bankfile.Template {
		out := map[string]bankfile.Template{}
		for _, n := range bankfile.BuiltIn() {
			out[n.Key] = n.Template
		}
		return out
	},
	Validate: bankfile.Template.Validate,
}

// Service builds payment files for a company.
type Service struct {
	orm      *ent.Client
	system   uuid.UUID
	treasury Treasury
	log      *zap.Logger
}

// NewService builds the service. system is the platform tenant whose templates every company inherits.
func NewService(orm *ent.Client, system uuid.UUID, treasury Treasury, log *zap.Logger) *Service {
	return &Service{orm: orm, system: system, treasury: treasury, log: log.Named("bankpay")}
}

// SystemTenant is the owner of the platform's templates.
func (s *Service) SystemTenant() uuid.UUID { return s.system }

// Templates lists what a company can choose: the built-in ones first, then the others by name.
func (s *Service) Templates(ctx context.Context, tenantID uuid.UUID) ([]Template, error) {
	items, err := templates.List(ctx, s.orm, s.system, tenantID)
	if err != nil {
		return nil, err
	}
	place := map[string]int{}
	for i, n := range bankfile.BuiltIn() {
		place[n.Key] = i - len(bankfile.BuiltIn())
	}
	slices.SortStableFunc(items, func(a, b Template) int {
		return cmp.Or(cmp.Compare(place[a.Key], place[b.Key]), strings.Compare(strings.ToLower(a.Value.Name), strings.ToLower(b.Value.Name)))
	})
	return items, nil
}

// Template returns one template.
func (s *Service) Template(ctx context.Context, tenantID uuid.UUID, key string) (Template, error) {
	it, err := templates.Find(ctx, s.orm, s.system, tenantID, key)
	return it, known(err)
}

// SaveTemplate changes a template for a company only.
func (s *Service) SaveTemplate(ctx context.Context, tenantID uuid.UUID, key string, patch []byte) (inherited.Record[bankfile.Template], error) {
	rec, err := templates.Save(ctx, s.orm, s.system, tenantID, key, patch)
	return rec, known(err)
}

// ResetTemplate goes back to the platform's template, or deletes one the company added.
func (s *Service) ResetTemplate(ctx context.Context, tenantID uuid.UUID, key string) (inherited.Record[bankfile.Template], error) {
	return templates.Reset(ctx, s.orm, s.system, tenantID, key)
}

// AddTemplate starts a new template from a blank one, or from a copy of from.
func (s *Service) AddTemplate(ctx context.Context, tenantID uuid.UUID, from, name string) (Template, error) {
	items, err := s.Templates(ctx, tenantID)
	if err != nil {
		return Template{}, err
	}
	if len(items) >= maxTemplates {
		return Template{}, refuse.Because("You have %d templates, which is the most a company can have. Delete one you no longer use.", len(items))
	}
	tpl := bankfile.Blank()
	if from != "" {
		i := slices.IndexFunc(items, func(it Template) bool { return it.Key == from })
		if i < 0 {
			return Template{}, known(inherited.ErrUnknownKey)
		}
		tpl = items[i].Value
	}
	if name = strings.TrimSpace(name); name != "" {
		tpl.Name = name
	}
	return templates.Add(ctx, s.orm, s.system, tenantID, tpl)
}

func known(err error) error {
	if errors.Is(err, inherited.ErrUnknownKey) {
		return refuse.Because("That template no longer exists. Choose another one.")
	}
	return err
}
