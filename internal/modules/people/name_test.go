package people

import (
	"testing"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

func TestFullName(t *testing.T) {
	for want, e := range map[string]*ent.Employee{
		"Jane Wanjiru Doe": {FirstName: "Jane", LastName: "Doe", Metadata: map[string]any{"middle_name": "Wanjiru"}},
		"Jane Doe":         {FirstName: " Jane", LastName: "Doe ", Metadata: map[string]any{"middle_name": 7}},
		"Doe":              {LastName: "Doe"},
		"":                 nil,
	} {
		if got := FullName(e); got != want {
			t.Errorf("FullName = %q, want %q", got, want)
		}
	}
}
