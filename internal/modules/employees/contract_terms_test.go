package employees

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestMatchOfficerRole(t *testing.T) {
	cases := []struct {
		title     string
		ok        bool
		reportsTo string
	}{
		{"Chief Executive Officer", true, "the Board of Directors"},
		{"Director & CEO", true, "the Board of Directors"},
		{"Managing Director", true, "the Board of Directors"},
		{"COO", true, "the Chief Executive Officer and the Board of Directors"},
		{"Chief Operations Officer", true, "the Chief Executive Officer and the Board of Directors"},
		{"Director & Chief Technology Officer", true, "the Chief Executive Officer and the Board of Directors"},
		{"cfo", true, "the Chief Executive Officer and the Board of Directors"},
		{"Chairperson", true, "the shareholders in general meeting"},
		// "cto" must not match inside "director"; plain director titles get no officer mandate.
		{"Director", false, ""},
		{"System Administrator", false, ""},
		{"Cooperative Liaison", false, ""},
		{"", false, ""},
	}
	for _, c := range cases {
		r, ok := matchOfficerRole(c.title)
		if ok != c.ok {
			t.Errorf("matchOfficerRole(%q) ok = %v, want %v", c.title, ok, c.ok)
			continue
		}
		if ok && r.reportsTo != c.reportsTo {
			t.Errorf("matchOfficerRole(%q) reportsTo = %q, want %q", c.title, r.reportsTo, c.reportsTo)
		}
		if ok && (len(r.duties) < 6 || len(r.duties) > 8) {
			t.Errorf("matchOfficerRole(%q) has %d duties, want 6-8", c.title, len(r.duties))
		}
	}
}

var headingRe = regexp.MustCompile(`<h3>(\d+)\. ([^<]+)</h3>`)

func headings(t *testing.T, html string) []string {
	t.Helper()
	var titles []string
	for i, m := range headingRe.FindAllStringSubmatch(html, -1) {
		n, _ := strconv.Atoi(m[1])
		if n != i+1 {
			t.Fatalf("heading %q numbered %d, want %d (numbering must be sequential)", m[2], n, i+1)
		}
		titles = append(titles, m[2])
	}
	return titles
}

func TestBuildDefaultTermsHTML_GovernanceClausesOnlyForOfficeHolders(t *testing.T) {
	types := []string{
		EmploymentDirector, EmploymentShareholder, EmploymentDirectorShareholder,
		EmploymentPermanent, EmploymentContractor, EmploymentCasual, EmploymentInternship,
	}
	for _, typ := range types {
		html := BuildDefaultTermsHTML(ContractTermsInput{CompanyName: "Acme Ltd", EmployeeName: "Jane Doe", EmploymentType: typ})
		titles := strings.Join(headings(t, html), "|")
		gov := isGovernanceType(typ)
		for _, want := range []string{"Governance and Delegated Authority", "Conflicts of Interest and Outside Engagements", "Dispute Resolution and Governing Law"} {
			if strings.Contains(titles, want) != gov {
				t.Errorf("%s: heading %q present = %v, want %v", typ, want, !gov, gov)
			}
		}
		if gov == strings.Contains(titles, "|Governing Law") {
			t.Errorf("%s: plain Governing Law heading present = %v, want %v", typ, !gov, !gov)
		}
		if gov && !strings.Contains(html, "Arbitration Act, 1995") {
			t.Errorf("%s: dispute clause missing the Arbitration Act reference", typ)
		}
	}
}

// payCombos is every valid combination of the three pay components.
func payCombos() []OfficerPay {
	var out []OfficerPay
	for mask := 1; mask < 8; mask++ {
		p := DefaultOfficerPay()
		p.SalaryEnabled, p.DividendsEnabled, p.BonusesEnabled = mask&1 != 0, mask&2 != 0, mask&4 != 0
		out = append(out, p)
	}
	return out
}

func TestOfficerRemunerationClause_EveryComponentCombination(t *testing.T) {
	for _, typ := range []string{EmploymentDirector, EmploymentShareholder, EmploymentDirectorShareholder} {
		for _, pay := range payCombos() {
			html := remunerationClause(ContractTermsInput{EmploymentType: typ, Pay: pay})
			label := fmt.Sprintf("%s salary=%v dividends=%v bonuses=%v", typ, pay.SalaryEnabled, pay.DividendsEnabled, pay.BonusesEnabled)
			check := func(present bool, want string) {
				if strings.Contains(html, want) != present {
					t.Errorf("%s: %q present = %v, want %v", label, want, !present, present)
				}
			}
			check(pay.SalaryEnabled, "<b>Salary:</b>")
			check(pay.SalaryEnabled, "subject to PAYE")
			check(!pay.SalaryEnabled, "No salary, wage or directors' fee is payable")
			check(pay.DividendsEnabled, "<b>Dividends:</b>")
			check(pay.DividendsEnabled, "after all operating expenses")
			check(pay.DividendsEnabled, "three (3) months of fixed costs")
			check(pay.BonusesEnabled, "sole discretion")
			check(pay.BonusesEnabled, "creates no entitlement")
			check(pay.BonusesEnabled, "shall not vote")
			check(typ != EmploymentDirector, "earns no sales commission")
			check(pay.SalaryEnabled && typ == EmploymentShareholder, "only where the Shareholder also holds an executive role")
			check(pay.DividendsEnabled && typ == EmploymentDirector, "where the Director is also a shareholder")
		}
	}
}

func TestOfficerRemunerationClause_Parameters(t *testing.T) {
	pay := DefaultOfficerPay()
	pay.ReserveMonths, pay.DividendTiming, pay.SalaryNote = 6, DividendTimingInterimAndFinal, "Reviewed <yearly>"
	html := remunerationClause(ContractTermsInput{EmploymentType: EmploymentDirectorShareholder, Pay: pay, Salary: "KES 150,000"})
	for _, want := range []string{"six (6) months of fixed costs", "interim dividend at the half year", "a salary of <b>KES 150,000</b> per month", "Reviewed &lt;yearly&gt;"} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in %s", want, html)
		}
	}
	pay.ReserveMonths = 0
	if html := remunerationClause(ContractTermsInput{EmploymentType: EmploymentShareholder, Pay: pay}); strings.Contains(html, "reserve") {
		t.Error("a zero reserve must not be mentioned")
	}
	// No salary on the contract: the payroll record is referred to.
	if html := remunerationClause(ContractTermsInput{EmploymentType: EmploymentDirector}); !strings.Contains(html, "payroll record or Board resolution") {
		t.Error("blank salary must refer to the payroll record")
	}
}

func TestOfficerPay_ZeroValueIsPlatformDefault(t *testing.T) {
	a := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: EmploymentDirector})
	b := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: EmploymentDirector, Pay: DefaultOfficerPay()})
	if a != b {
		t.Error("an unresolved policy must render as the platform default")
	}
}

func TestOfficerPay_Validate(t *testing.T) {
	if err := DefaultOfficerPay().Validate(); err != nil {
		t.Fatalf("default: %v", err)
	}
	bad := []func(*OfficerPay){
		func(p *OfficerPay) { p.SalaryEnabled, p.DividendsEnabled, p.BonusesEnabled = false, false, false },
		func(p *OfficerPay) { p.ReserveMonths = -1 },
		func(p *OfficerPay) { p.ReserveMonths = 37 },
		func(p *OfficerPay) { p.DividendTiming = "monthly" },
		func(p *OfficerPay) { p.BonusRule = "automatic" },
	}
	for i, mut := range bad {
		p := DefaultOfficerPay()
		mut(&p)
		if p.Validate() == nil {
			t.Errorf("case %d: expected a validation error", i)
		}
	}
}

func TestBuildDefaultTermsHTML_StaffIgnoreOfficerPay(t *testing.T) {
	pay := OfficerPay{DividendsEnabled: true, DividendTiming: DividendTimingYearEnd, BonusRule: BonusRuleBoardDiscretion}
	perm := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: EmploymentPermanent, Pay: pay})
	if !strings.Contains(perm, "monthly salary") || strings.Contains(perm, "Performance bonus") {
		t.Error("permanent: officer policy must not change staff remuneration")
	}
}

func TestRenderTemplate_Placeholders(t *testing.T) {
	in := ContractTermsInput{CompanyName: "Acme <Ltd>", EmployeeName: "Jane & Co", JobTitle: "CTO",
		EmploymentType: EmploymentDirector, Date: time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)}
	out := RenderTemplate("<p>{{company_name}} {{ employee_name }} {{role_title}} {{date}} {{company_address}} {{unknown_thing}}</p>{{role_duties}}{{governance_clauses}}", in)
	for _, want := range []string{"Acme &lt;Ltd&gt;", "Jane &amp; Co", "CTO", "2 December 2026", "the address notified by the Company", "{{unknown_thing}}", "technology strategy", "Governance and Delegated Authority"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	staff := RenderTemplate("{{governance_clauses}}{{role_duties}}", ContractTermsInput{EmploymentType: EmploymentPermanent})
	if staff != "" {
		t.Errorf("staff without an officer title: got %q, want empty", staff)
	}
}

func TestBuiltInTemplate_KeepsPlaceholders(t *testing.T) {
	for _, typ := range []string{EmploymentDirector, EmploymentPermanent} {
		tpl := BuiltInTemplate(typ)
		for _, ph := range []string{"{{company_name}}", "{{employee_name}}", "{{role_title}}", "{{role_duties}}", "{{remuneration_clause}}", "{{company_address}}"} {
			if !strings.Contains(tpl, ph) {
				t.Errorf("%s: built-in template lacks %s", typ, ph)
			}
		}
	}
}

func TestBuildDefaultTermsHTML_RoleDuties(t *testing.T) {
	html := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: EmploymentDirectorShareholder, JobTitle: "Director & Chief Technology Officer"})
	if !strings.Contains(html, "technology strategy") || !strings.Contains(html, "reports to the Chief Executive Officer and the Board of Directors") {
		t.Error("CTO title: expected technology duties and reporting line")
	}
	plain := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: EmploymentDirector, JobTitle: "Director"})
	if strings.Contains(plain, " reports to ") {
		t.Error("plain Director: no officer mandate expected")
	}
}

func TestBuildDefaultTermsHTML_NoDashOrSectionSigns(t *testing.T) {
	for _, typ := range []string{EmploymentDirector, EmploymentShareholder, EmploymentDirectorShareholder, EmploymentPermanent, EmploymentContractor, EmploymentCasual, EmploymentInternship} {
		for i, pol := range payCombos() {
			for _, title := range []string{"", "CEO", "COO", "CTO", "CFO", "Chairperson"} {
				html := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: typ, Pay: pol, JobTitle: title})
				for _, bad := range []string{"—", "–", "§", "{{"} {
					if strings.Contains(html, bad) {
						t.Errorf("%s/combo %d/%s: generated text contains %q", typ, i, title, bad)
					}
				}
			}
		}
	}
}

func TestRenderTemplate_LeavesOutUnknownFacts(t *testing.T) {
	body := "<table><tr><td>Staff number</td><td><b>{{staff_number}}</b></td></tr><tr><td>Employer</td><td><b>{{company_name}}</b></td></tr></table>"
	if out := RenderTemplate(body, ContractTermsInput{CompanyName: "Acme"}); out != "<table><tr><td>Employer</td><td><b>Acme</b></td></tr></table>" {
		t.Errorf("a row without a value stays: %s", out)
	}
	if out := RenderTemplate(body, ContractTermsInput{CompanyName: "Acme", StaffNumber: "ACME/2026/004"}); !strings.Contains(out, "<b>ACME/2026/004</b>") {
		t.Errorf("the staff number is lost: %s", out)
	}
}
