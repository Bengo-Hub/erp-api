package payroll

import (
	"testing"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/platform/testdb"
)

// testClient is a throwaway database for one test; skipped without ERP_TEST_DATABASE_URL.
func testClient(t *testing.T) *ent.Client { return testdb.Client(t) }
