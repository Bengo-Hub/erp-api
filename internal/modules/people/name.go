package people

import (
	"strings"

	"github.com/Bengo-Hub/erp-api/internal/ent"
)

// MetaMiddleName is where an employee's metadata keeps the middle name; the table has a first and a
// last name only.
const MetaMiddleName = "middle_name"

// FullName is all the names HR keeps of a person. A query that selects its columns has to select the
// metadata too, else the middle name is missing.
func FullName(e *ent.Employee) string {
	if e == nil {
		return ""
	}
	middle, _ := e.Metadata[MetaMiddleName].(string)
	return strings.Join(strings.Fields(e.FirstName+" "+middle+" "+e.LastName), " ")
}
