package grievances

import (
	"context"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/modules/inherited"
)

// KeySettings is the app setting that holds the kinds of grievance and the answer time. The
// platform's row is the default for every company.
const KeySettings = "hrm.grievance_settings"

// Settings is how a company handles grievances.
type Settings struct {
	Categories []string `json:"categories"`
	// AnswerDays is how many calendar days HR gives itself to answer a new grievance.
	AnswerDays int `json:"answer_days"`
}

// DefaultSettings is the platform's starting point.
func DefaultSettings() Settings {
	return Settings{
		Categories: []string{"Pay and benefits", "Workload and hours", "Harassment or bullying", "Discrimination",
			"Health and safety", "Management decision", "Conflict with a colleague", "Other"},
		AnswerDays: 14,
	}
}

func (st Settings) validate() error {
	if st.AnswerDays < 1 || st.AnswerDays > 180 {
		return fmt.Errorf("the answer time must be between 1 and 180 days")
	}
	if len(st.Categories) == 0 || len(st.Categories) > 40 {
		return fmt.Errorf("keep between 1 and 40 kinds of grievance")
	}
	seen := map[string]bool{}
	for _, c := range st.Categories {
		name := strings.ToLower(strings.TrimSpace(c))
		if name == "" || len(name) > 80 {
			return fmt.Errorf("each kind of grievance needs a name of at most 80 characters")
		}
		if seen[name] {
			return fmt.Errorf("%q is in the list twice", c)
		}
		seen[name] = true
	}
	return nil
}

var settingsSpec = inherited.Spec[Settings]{Key: KeySettings, Default: DefaultSettings, Validate: Settings.validate}

// SystemTenant is the tenant that holds the platform's own values.
func (s *Service) SystemTenant() uuid.UUID { return s.system }

// Settings returns the settings that apply to a company.
func (s *Service) Settings(ctx context.Context, tenantID uuid.UUID) (inherited.Record[Settings], error) {
	return settingsSpec.Effective(ctx, s.orm, s.system, tenantID)
}

// SaveSettings applies a partial change.
func (s *Service) SaveSettings(ctx context.Context, tenantID uuid.UUID, patch []byte) (inherited.Record[Settings], error) {
	return settingsSpec.Save(ctx, s.orm, s.system, tenantID, patch)
}

// ResetSettings goes back to the platform's values.
func (s *Service) ResetSettings(ctx context.Context, tenantID uuid.UUID) (inherited.Record[Settings], error) {
	return settingsSpec.Reset(ctx, s.orm, s.system, tenantID)
}
