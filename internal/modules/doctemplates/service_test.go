package doctemplates

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"github.com/google/uuid"
	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
)

func TestTemplateKeys(t *testing.T) {
	keys := TemplateKeys()
	if len(keys) != 8 || keys[len(keys)-1] != KeyShareholdersAgreement {
		t.Fatalf("keys: %v", keys)
	}
	for _, k := range keys {
		if !ValidKey(k) {
			t.Errorf("%s must be valid", k)
		}
		if b := builtIn(k); b.Title == "" || b.BodyHTML == "" {
			t.Errorf("%s: built-in template missing title or body", k)
		}
	}
	if ValidKey("contract:ceo") || ValidKey("") {
		t.Error("unknown keys must be rejected")
	}
}

func TestResolveTemplate_Precedence(t *testing.T) {
	key := ContractKey(employees.EmploymentDirector)
	if v := resolveTemplate(key, nil, nil); v.Source != SourceBuiltIn || v.Customised || !strings.Contains(v.BodyHTML, "{{remuneration_clause}}") {
		t.Fatalf("built-in: %+v", v.Source)
	}
	platform := map[string]Template{key: {Title: "P", BodyHTML: "<p>platform</p>"}}
	if v := resolveTemplate(key, platform, nil); v.Source != SourcePlatform || v.BodyHTML != "<p>platform</p>" || v.Customised {
		t.Fatalf("platform: %+v", v)
	}
	own := map[string]Template{key: {Title: "T", BodyHTML: "<p>tenant</p>"}}
	if v := resolveTemplate(key, platform, own); v.Source != SourceTenant || !v.Customised || v.Title != "T" {
		t.Fatalf("tenant: %+v", v)
	}
	// An empty body never shadows the inherited template.
	if v := resolveTemplate(key, platform, map[string]Template{key: {Title: "blank"}}); v.Source != SourcePlatform {
		t.Fatalf("blank tenant body: %+v", v)
	}
}

func TestShareTokenAndFormats(t *testing.T) {
	a, _ := newToken()
	b, _ := newToken()
	if len(a) != 43 || a == b {
		t.Fatalf("tokens must be 43 random base64url characters: %q %q", a, b)
	}
	if HashToken(a) == a || len(HashToken(a)) != 64 {
		t.Fatal("only a hex SHA-256 is stored")
	}
	if f, _ := validFormats(TargetContract, nil); len(f) != 3 {
		t.Fatalf("default formats: %v", f)
	}
	if f, _ := validFormats(TargetEmployeeDocument, []string{"docx"}); len(f) != 1 || f[0] != "file" {
		t.Fatalf("uploaded documents serve the original file only: %v", f)
	}
	if _, err := validFormats(TargetContract, []string{"exe"}); !errors.Is(err, ErrInvalid) {
		t.Fatal("unknown format must be rejected")
	}
	now := time.Now()
	past, future := now.Add(-time.Minute), now.Add(time.Hour)
	if !ShareLive(&ent.DocumentShare{}, now) || !ShareLive(&ent.DocumentShare{ExpiresAt: &future}, now) {
		t.Fatal("open and unexpired links are live")
	}
	if ShareLive(&ent.DocumentShare{ExpiresAt: &past}, now) || ShareLive(&ent.DocumentShare{RevokedAt: &past}, now) {
		t.Fatal("expired and revoked links are dead")
	}
}

func testClient(t *testing.T) *ent.Client {
	t.Helper()
	url := os.Getenv("ERP_TEST_DATABASE_URL")
	if url == "" {
		t.Skip("ERP_TEST_DATABASE_URL not set")
	}
	admin, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatal(err)
	}
	schema := "erp_doct_" + strings.ReplaceAll(uuid.NewString()[:8], "-", "")
	if _, err := admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec("DROP SCHEMA " + schema + " CASCADE"); _ = admin.Close() })
	sep := "?"
	if strings.Contains(url, "?") {
		sep = "&"
	}
	db, err := sql.Open("pgx", url+sep+"search_path="+schema)
	if err != nil {
		t.Fatal(err)
	}
	c := ent.NewClient(ent.Driver(entsql.OpenDB(dialect.Postgres, db)))
	t.Cleanup(func() { _ = c.Close() })
	if err := c.Schema.Create(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

// TestOfficerPay_InheritOverrideReset: code default, then a platform row, then a company
// override that stores only changed fields, then Reset.
func TestOfficerPay_InheritOverrideReset(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()
	system, tenant := uuid.New(), uuid.New()
	s := NewService(c, system)

	r, err := s.OfficerPay(ctx, tenant)
	if err != nil || r.Value != employees.DefaultOfficerPay() || r.Customised {
		t.Fatalf("day one: %+v %v", r, err)
	}
	if _, err := s.SaveOfficerPay(ctx, system, []byte(`{"reserve_months":4}`)); err != nil {
		t.Fatal(err)
	}
	if r, _ = s.OfficerPay(ctx, tenant); r.Value.ReserveMonths != 4 || r.Sources["reserve_months"] != "platform" {
		t.Fatalf("platform change must reach the company: %+v", r)
	}
	r, err = s.SaveOfficerPay(ctx, tenant, []byte(`{"salary_enabled":false,"reserve_months":4}`))
	if err != nil || r.Value.SalaryEnabled || !r.Customised || r.Sources["salary_enabled"] != "tenant" || r.Sources["reserve_months"] != "platform" {
		t.Fatalf("override: %+v %v", r, err)
	}
	// The stored row holds the changed field only, so a later platform change still flows down.
	if _, err := s.SaveOfficerPay(ctx, system, []byte(`{"reserve_months":5}`)); err != nil {
		t.Fatal(err)
	}
	if r, _ = s.OfficerPay(ctx, tenant); r.Value.ReserveMonths != 5 || r.Value.SalaryEnabled {
		t.Fatalf("overlay after platform change: %+v", r.Value)
	}
	if _, err := s.SaveOfficerPay(ctx, tenant, []byte(`{"salary_enabled":false,"dividends_enabled":false,"bonuses_enabled":false}`)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("all components off must be rejected: %v", err)
	}
	if r, err = s.ResetOfficerPay(ctx, tenant); err != nil || r.Customised || !r.Value.SalaryEnabled {
		t.Fatalf("reset: %+v %v", r, err)
	}
}

func TestTemplates_CustomiseAndReset(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()
	system, tenant := uuid.New(), uuid.New()
	s := NewService(c, system)
	key := ContractKey(employees.EmploymentShareholder)

	if _, src, _ := s.ContractBody(ctx, tenant, "", employees.EmploymentShareholder); src != SourceBuiltIn {
		t.Fatalf("day one source: %s", src)
	}
	if _, err := s.SaveTemplate(ctx, system, key, "", "<p>platform {{employee_name}}</p>", "owner"); err != nil {
		t.Fatal(err)
	}
	if body, src, _ := s.ContractBody(ctx, tenant, "", employees.EmploymentShareholder); src != SourcePlatform || !strings.Contains(body, "platform") {
		t.Fatalf("platform template: %s %s", src, body)
	}
	v, err := s.SaveTemplate(ctx, tenant, key, "Ours", "<p>ours</p>", "admin")
	if err != nil || !v.Customised || v.Source != SourceTenant {
		t.Fatalf("customise: %+v %v", v, err)
	}
	if body, src, _ := s.ContractBody(ctx, tenant, "<p>employee</p>", employees.EmploymentShareholder); src != SourceEmployee || body != "<p>employee</p>" {
		t.Fatal("the employee's own terms win")
	}
	list, _ := s.ListTemplates(ctx, uuid.New())
	for _, x := range list {
		if x.Key == key && x.Source != SourcePlatform {
			t.Fatalf("another company must still inherit: %+v", x)
		}
	}
	if _, err := s.SaveTemplate(ctx, tenant, key, "", "<script>x</script>", "admin"); !errors.Is(err, ErrInvalid) {
		t.Fatal("scripts must be rejected")
	}
	if v, err = s.ResetTemplate(ctx, tenant, key); err != nil || v.Source != SourcePlatform {
		t.Fatalf("reset: %+v %v", v, err)
	}
}

func TestShares_CreateResolveRevoke(t *testing.T) {
	c := testClient(t)
	ctx := context.Background()
	tenant := uuid.New()
	s := NewService(c, uuid.Nil)
	cs, err := s.CreateShare(ctx, tenant, ShareInput{TargetType: TargetContract, TargetID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	if cs.Share.ExpiresAt == nil || cs.Share.ExpiresAt.Before(time.Now().Add(29*24*time.Hour)) {
		t.Fatalf("default expiry must be 30 days: %v", cs.Share.ExpiresAt)
	}
	if cs.Share.TokenHash == cs.Token {
		t.Fatal("raw token must not be stored")
	}
	if _, err := s.ResolveShare(ctx, cs.Token); err != nil {
		t.Fatalf("resolve: %v", err)
	}
	if _, err := s.ResolveShare(ctx, cs.Token+"x"); !errors.Is(err, ErrShareNotFound) {
		t.Fatal("a wrong token must 404")
	}
	if err := s.RecordAccess(ctx, cs.Share.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RevokeShare(ctx, tenant, cs.Share.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveShare(ctx, cs.Token); !errors.Is(err, ErrShareNotFound) {
		t.Fatal("a revoked link must 404")
	}
	if _, err := s.RevokeShare(ctx, uuid.New(), cs.Share.ID); err == nil {
		t.Fatal("another company cannot revoke the link")
	}
}
