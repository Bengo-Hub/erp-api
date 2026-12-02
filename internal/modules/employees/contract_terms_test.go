package employees

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"testing"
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

func TestBuildDefaultTermsHTML_RemunerationPolicy(t *testing.T) {
	for _, typ := range []string{EmploymentDirector, EmploymentShareholder, EmploymentDirectorShareholder} {
		div := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: typ, RemunerationPolicy: RemunerationDividendsAndBonus})
		for _, want := range []string{"No salary, wage or directors' fee is payable", "end of each financial year", "after all operating expenses", "sole discretion", "creates no entitlement"} {
			if !strings.Contains(div, want) {
				t.Errorf("%s dividends_and_bonus: missing %q", typ, want)
			}
		}
		flex := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: typ, RemunerationPolicy: RemunerationFlexible})
		if strings.Contains(flex, "No salary, wage or directors' fee is payable") {
			t.Errorf("%s flexible: must keep the flexible clause", typ)
		}
		if def := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: typ}); def != flex {
			t.Errorf("%s: empty policy must behave as flexible", typ)
		}
	}
	// Staff types ignore the officer policy.
	perm := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: EmploymentPermanent, RemunerationPolicy: RemunerationDividendsAndBonus})
	if !strings.Contains(perm, "monthly salary") || strings.Contains(perm, "Performance bonus") {
		t.Error("permanent: officer policy must not change staff remuneration")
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
		for _, pol := range []string{RemunerationFlexible, RemunerationDividendsAndBonus} {
			for _, title := range []string{"", "CEO", "COO", "CTO", "CFO", "Chairperson"} {
				html := BuildDefaultTermsHTML(ContractTermsInput{EmploymentType: typ, RemunerationPolicy: pol, JobTitle: title})
				for _, bad := range []string{"—", "–", "§"} {
					if strings.Contains(html, bad) {
						t.Errorf("%s/%s/%s: generated text contains %s", typ, pol, title, fmt.Sprintf("%U", []rune(bad)[0]))
					}
				}
			}
		}
	}
}
