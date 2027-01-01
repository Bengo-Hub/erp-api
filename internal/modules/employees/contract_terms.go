package employees

import (
	"context"
	"fmt"
	"html"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/contract"
	"github.com/Bengo-Hub/erp-api/internal/modules/docs"
)

// This file implements tenant-scoped, editable employment-contract content:
//   1. a DEFAULT employment-terms HTML body generated from tenant + employee + employment type
//      (director/shareholder remuneration + exit follow the Companies Act 2015; permanent staff
//      follow the Employment Act 2007), and
//   2. the branded PDF of such a body, printed by docs.LetterPDF.

// Employment types (drive the remuneration + termination/exit clauses).
const (
	EmploymentDirector            = "director"
	EmploymentShareholder         = "shareholder"
	EmploymentDirectorShareholder = "director_shareholder"
	EmploymentPermanent           = "permanent"
	EmploymentContractor          = "contractor"
	EmploymentCasual              = "casual"
	EmploymentInternship          = "internship"
)

// NormalizeEmploymentType resolves an employment type from the query param, falling back to the
// employee's governance flags, then to "permanent".
func NormalizeEmploymentType(t string, isDirector, isShareholder bool) string {
	switch strings.ToLower(strings.TrimSpace(t)) {
	case EmploymentDirector:
		return EmploymentDirector
	case EmploymentShareholder:
		return EmploymentShareholder
	case EmploymentDirectorShareholder:
		return EmploymentDirectorShareholder
	case EmploymentPermanent:
		return EmploymentPermanent
	case EmploymentContractor:
		return EmploymentContractor
	case EmploymentCasual:
		return EmploymentCasual
	case EmploymentInternship:
		return EmploymentInternship
	}
	switch {
	case isDirector && isShareholder:
		return EmploymentDirectorShareholder
	case isDirector:
		return EmploymentDirector
	case isShareholder:
		return EmploymentShareholder
	default:
		return EmploymentPermanent
	}
}

// ContractTermsInput carries everything the default-terms builder + PDF renderer need. The
// tenant fields come from auth-api branding (BrandingClient.GetBySlug); the employee fields
// from the Employee row.
type ContractTermsInput struct {
	// Tenant / company (branding)
	CompanyName    string
	CompanyAddress string
	CompanyKraPin  string
	PrimaryColor   string // hex e.g. "#6366f1"; empty → default indigo
	LogoURL        string

	// Employee
	EmployeeName  string
	JobTitle      string
	IsDirector    bool
	IsShareholder bool

	// EmploymentType — one of the Employment* constants.
	EmploymentType string

	// Pay is the company's effective officer pay policy (platform default overlaid by the
	// company's override). It only shapes the director, shareholder and director_shareholder
	// remuneration clause. A zero value means the platform default.
	Pay OfficerPay

	// Salary is the officer's agreed salary as display text (for example "KES 150,000"), taken
	// from the contract when set. Blank refers the reader to the payroll record.
	Salary string

	// Title heads the PDF and the shared page. Blank means "EMPLOYMENT TERMS & CONTRACT".
	Title string

	// Date fills {{date}}. Zero means today.
	Date time.Time

	// StartDate, LastDay and PlaceOfWork fill a leaver's certificate of service.
	StartDate   *time.Time
	LastDay     *time.Time
	PlaceOfWork string

	// StaffNumber fills {{staff_number}}, CompanyContact {{company_contact}} and the letterhead.
	StaffNumber    string
	CompanyContact string

	// Subtitle is a small line under the title.
	Subtitle string

	// CompanySignsOnly leaves the employee's signature line out (a certificate, not an agreement).
	CompanySignsOnly bool

	// Signatory signs for the company. Blank parts print as lines to fill in by hand.
	Signatory Signatory
}

// Signatory is the person who signs a document for the company.
type Signatory struct {
	Name, Position string
	Signature      []byte // PNG
}

// Officer pay policy values.
const (
	DividendTimingYearEnd         = "financial_year_end"
	DividendTimingInterimAndFinal = "interim_and_final"
	BonusRuleBoardDiscretion      = "board_discretion"
)

// OfficerPay is how a company treats its directors and shareholders: how they are paid, as
// independent components, and which staff rules they follow (see OfficerPaySpec).
type OfficerPay struct {
	SalaryEnabled    bool   `json:"salary_enabled"`
	DividendsEnabled bool   `json:"dividends_enabled"`
	BonusesEnabled   bool   `json:"bonuses_enabled"`
	DividendTiming   string `json:"dividend_timing"`
	ReserveMonths    int    `json:"reserve_months"`
	BonusRule        string `json:"bonus_rule"`
	// SalaryNote has no omitempty: a setting only keeps fields its default writes out.
	SalaryNote string `json:"salary_note"`
	// FollowAttendance puts directors and shareholders on rosters, clock-in stations and the month
	// sheet, and lets them be marked absent.
	FollowAttendance bool `json:"follow_attendance"`
	// FollowLeave gives them yearly leave days like staff.
	FollowLeave bool `json:"follow_leave"`
}

// DefaultOfficerPay is the platform default every company works from until it customises:
// salary, dividends and bonuses all available, dividends at financial year end after a reserve
// of three months of fixed costs, bonuses at the Board's discretion, no staff rules.
func DefaultOfficerPay() OfficerPay {
	return OfficerPay{
		SalaryEnabled: true, DividendsEnabled: true, BonusesEnabled: true,
		DividendTiming: DividendTimingYearEnd, ReserveMonths: 3, BonusRule: BonusRuleBoardDiscretion,
	}
}

// Validate checks a policy before it is saved.
func (p OfficerPay) Validate() error {
	if !p.SalaryEnabled && !p.DividendsEnabled && !p.BonusesEnabled {
		return fmt.Errorf("at least one of salary, dividends or bonuses must be enabled")
	}
	if p.DividendTiming != DividendTimingYearEnd && p.DividendTiming != DividendTimingInterimAndFinal {
		return fmt.Errorf("dividend_timing must be %q or %q", DividendTimingYearEnd, DividendTimingInterimAndFinal)
	}
	if p.ReserveMonths < 0 || p.ReserveMonths > 36 {
		return fmt.Errorf("reserve_months must be between 0 and 36")
	}
	if p.BonusRule != BonusRuleBoardDiscretion {
		return fmt.Errorf("bonus_rule must be %q", BonusRuleBoardDiscretion)
	}
	if len(p.SalaryNote) > 1000 {
		return fmt.Errorf("salary_note must be at most 1000 characters")
	}
	return nil
}

// pay returns the policy to render with: the platform default when none was resolved.
func (in ContractTermsInput) pay() OfficerPay {
	if !in.Pay.SalaryEnabled && !in.Pay.DividendsEnabled && !in.Pay.BonusesEnabled {
		return DefaultOfficerPay()
	}
	p := in.Pay
	if p.DividendTiming == "" {
		p.DividendTiming = DividendTimingYearEnd
	}
	return p
}

// isGovernanceType reports whether the type is an office-holder or owner (director and/or
// shareholder), which gets the governance, conflicts and dispute-resolution clauses.
func isGovernanceType(t string) bool {
	return t == EmploymentDirector || t == EmploymentShareholder || t == EmploymentDirectorShareholder
}

// officerRole is a generic senior-officer mandate matched from the job title.
type officerRole struct {
	intro     string
	duties    []string
	reportsTo string
}

// matchOfficerRole returns the generic mandate for a recognised senior-officer title (CEO, COO,
// CTO, CFO, Chairperson), matched case-insensitively. ok is false for any other title.
func matchOfficerRole(jobTitle string) (officerRole, bool) {
	// Normalise to space-separated lowercase words, so short abbreviations match whole words
	// only ("cto" must not match inside "director").
	words := strings.FieldsFunc(strings.ToLower(jobTitle), func(r rune) bool {
		return !(r >= 'a' && r <= 'z')
	})
	t := " " + strings.Join(words, " ") + " "
	has := func(terms ...string) bool {
		for _, w := range terms {
			if strings.Contains(t, " "+w) {
				return true
			}
		}
		return false
	}
	switch {
	case has("chairperson ", "chairman ", "chairwoman ", "chair "):
		return officerRole{
			intro: "As Chairperson, the appointee leads the Board and safeguards the quality of its decisions.",
			duties: []string{
				"Convene and chair meetings of the Board and of the shareholders, and set their agendas",
				"Ensure that Board decisions are properly made, minuted and recorded in the resolutions register",
				"Ensure directors receive accurate, timely and clear information before each meeting",
				"Lead the periodic review of the performance of the Board and of each senior officer",
				"Facilitate the resolution of disagreements between directors or shareholders in good faith",
				"Ensure the Company meets its statutory filing and governance obligations",
			},
			reportsTo: "the shareholders in general meeting",
		}, true
	case has("chief executive ", "ceo ", "managing director "):
		return officerRole{
			intro: "As the most senior executive officer, the appointee is responsible for the overall leadership and performance of the Company.",
			duties: []string{
				"Develop and, once approved by the Board, implement the Company's strategy, annual plan and budget",
				"Lead business development, sales, key client relationships, partnerships and tenders",
				"Negotiate and sign contracts on behalf of the Company within the authority delegated by the Board",
				"Act as the Company's principal representative to regulators, tax authorities, investors and the public",
				"Coordinate the work of the other senior officers and hold them accountable for agreed targets",
				"Report to the Board at least monthly on performance, finances, pipeline and material risks",
				"Ensure the Company complies with applicable laws, regulations and its own policies",
			},
			reportsTo: "the Board of Directors",
		}, true
	case has("chief operating ", "chief operations ", "coo ", "operations director "):
		return officerRole{
			intro: "As the senior officer responsible for operations, the appointee runs the day-to-day business of the Company.",
			duties: []string{
				"Manage daily operations, premises, service delivery and operational performance",
				"Supervise operational staff, allocate work, and run regular operational meetings",
				"Recruit, onboard and manage staff within the headcount and budget approved by the Board",
				"Track sales activity, collections and client service levels, and report them weekly",
				"Implement operational policies, procedures and controls, and propose improvements",
				"Manage operational expenditure within approved limits and keep proper records",
				"Report to the Chief Executive Officer and the Board on operational performance and risks",
			},
			reportsTo: "the Chief Executive Officer and the Board of Directors",
		}, true
	case has("chief technology ", "chief technical ", "cto ", "technical director "):
		return officerRole{
			intro: "As the senior officer responsible for technology, the appointee leads the Company's technology strategy and delivery.",
			duties: []string{
				"Set the technology strategy, architecture and standards in line with the business strategy",
				"Oversee infrastructure, hosting, information security, backups and business continuity",
				"Ensure technology compliance, including data protection and any tax or regulatory system integration",
				"Provide technical scoping, estimates and quality assurance for client projects and products",
				"Evaluate, select and manage technology vendors, tools and licences",
				"Lead and mentor technical staff, and set quality and delivery standards",
				"Report to the Chief Executive Officer and the Board on technology performance, risks and investment needs",
			},
			reportsTo: "the Chief Executive Officer and the Board of Directors",
		}, true
	case has("chief financ", "cfo ", "finance director "):
		return officerRole{
			intro: "As the senior officer responsible for finance, the appointee safeguards the Company's financial health and records.",
			duties: []string{
				"Prepare the annual budget and monthly management accounts for the Board",
				"Maintain proper books of account and financial records as required by law",
				"Manage cash flow, banking, collections and payments within approved limits",
				"Ensure timely tax compliance, filings and statutory deductions",
				"Operate internal financial controls, including approval limits and dual authorisation",
				"Coordinate the external audit where one is required",
			},
			reportsTo: "the Chief Executive Officer and the Board of Directors",
		}, true
	}
	return officerRole{}, false
}

func (in ContractTermsInput) companyName() string {
	return firstNonBlank(in.CompanyName, "The Company")
}

func (in ContractTermsInput) employeeName() string {
	return firstNonBlank(in.EmployeeName, "The Employee")
}

func (in ContractTermsInput) roleTitle() string {
	if in.JobTitle != "" {
		return in.JobTitle
	}
	switch in.EmploymentType {
	case EmploymentDirector, EmploymentDirectorShareholder:
		return "Director"
	case EmploymentShareholder:
		return "Shareholder"
	case EmploymentInternship:
		return "Intern"
	case EmploymentContractor:
		return "Independent Contractor"
	case EmploymentCasual:
		return "Casual Worker"
	default:
		return "Employee"
	}
}

// Template placeholders rendered server-side (see RenderTemplate). Text values are HTML-escaped;
// clause values are generated HTML built from escaped input.
const (
	PhCompanyName        = "company_name"
	PhCompanyAddress     = "company_address"
	PhEmployeeName       = "employee_name"
	PhRoleTitle          = "role_title"
	PhRoleDuties         = "role_duties"
	PhRemunerationClause = "remuneration_clause"
	PhGovernanceClauses  = "governance_clauses"
	PhDate               = "date"
	PhStartDate          = "start_date"
	PhLastDay            = "last_day"
	PhPlaceOfWork        = "place_of_work"
	PhStaffNumber        = "staff_number"
	PhCompanyContact     = "company_contact"
)

// Placeholders lists every placeholder a template may use, in display order.
func Placeholders() []string {
	return []string{PhCompanyName, PhCompanyAddress, PhEmployeeName, PhRoleTitle, PhRoleDuties,
		PhRemunerationClause, PhGovernanceClauses, PhDate, PhStartDate, PhLastDay, PhPlaceOfWork, PhStaffNumber, PhCompanyContact}
}

var placeholderRe = regexp.MustCompile(`\{\{\s*([a-z_]+)\s*\}\}`)

// RenderTemplate fills the placeholders of a template body for one employee. Unknown
// placeholders are left as written so the author notices them.
func RenderTemplate(body string, in ContractTermsInput) string {
	vals := map[string]string{
		PhCompanyName:        esc(in.companyName()),
		PhCompanyAddress:     esc(firstNonBlank(in.CompanyAddress, "the address notified by the Company")),
		PhEmployeeName:       esc(in.employeeName()),
		PhRoleTitle:          esc(in.roleTitle()),
		PhRoleDuties:         roleDutiesHTML(in),
		PhRemunerationClause: remunerationClause(in),
		PhGovernanceClauses:  governanceClausesHTML(in.EmploymentType),
		PhDate:               esc(in.date().Format("2 January 2006")),
		PhStartDate:          longDate(in.StartDate),
		PhLastDay:            longDate(in.LastDay),
		PhPlaceOfWork:        esc(firstNonBlank(in.PlaceOfWork, firstNonBlank(in.CompanyAddress, in.companyName()))),
		PhStaffNumber:        esc(in.StaffNumber),
		PhCompanyContact:     esc(in.CompanyContact),
	}
	filled := placeholderRe.ReplaceAllStringFunc(body, func(m string) string {
		name := placeholderRe.FindStringSubmatch(m)[1]
		if v, ok := vals[name]; ok {
			return v
		}
		return m
	})
	return emptyFactRe.ReplaceAllString(filled, "")
}

// emptyFactRe is a row of a fact table whose value is not known: it is left out.
var emptyFactRe = regexp.MustCompile(`<tr>\s*<td>[^<]*</td>\s*<td>\s*(?:<b>\s*</b>)?\s*</td>\s*</tr>`)

// longDate writes a date out; a blank line stands for one that is not known, to fill in by hand.
func longDate(t *time.Time) string {
	if t == nil || t.IsZero() {
		return "____________________"
	}
	return t.Format("2 January 2006")
}

func (in ContractTermsInput) date() time.Time {
	if in.Date.IsZero() {
		return time.Now()
	}
	return in.Date
}

// DocumentTitle is the heading of the rendered document.
func (in ContractTermsInput) DocumentTitle() string {
	return firstNonBlank(in.Title, "EMPLOYMENT TERMS & CONTRACT")
}

// BuildDefaultTermsHTML builds the default employment-terms HTML body for the given tenant +
// employee + employment type: the built-in template rendered for this employee. Output is clean
// semantic HTML (h3/p/b/ul/li).
func BuildDefaultTermsHTML(in ContractTermsInput) string {
	return RenderTemplate(BuiltInTemplate(in.EmploymentType), in)
}

// BuiltInTemplate is the code-defined contract template of an employment type, written with
// placeholders. It is what a company sees, and copies when it customises, until the platform
// saves its own template for the type.
func BuiltInTemplate(empType string) string {
	empType = NormalizeEmploymentType(empType, false, false)
	party := appointee(empType)
	governance := isGovernanceType(empType)

	var b strings.Builder
	p := func(s string) { b.WriteString("<p>" + s + "</p>") }
	// Headings are numbered by a counter so optional clauses never leave gaps in the numbering.
	n := 0
	h := func(s string) {
		n++
		b.WriteString(fmt.Sprintf("<h3>%d. %s</h3>", n, s))
	}

	p(fmt.Sprintf("These Terms of Engagement are entered into between <b>{{%s}}</b> (\"the Company\") and <b>{{%s}}</b> (\"the %s\"), and set out the terms on which the %s is engaged.",
		PhCompanyName, PhEmployeeName, party, strings.ToLower(party)))

	h("Position and Duties")
	p(fmt.Sprintf("The %s is engaged in the position of <b>{{%s}}</b>. The %s shall discharge the duties, responsibilities and functions reasonably associated with the position and such other lawful duties as may be assigned from time to time, and shall act in good faith and in the best interests of the Company.",
		party, PhRoleTitle, party))
	b.WriteString("{{" + PhRoleDuties + "}}")

	h("Commencement")
	p("This engagement commences on the date of signature of these terms (or such other date as the parties agree in writing) and, unless stated otherwise below, continues until terminated in accordance with these terms.")

	h("Place of Engagement")
	p(fmt.Sprintf("The principal place of engagement is the Company's registered office or place of business at {{%s}}. The %s may be required to work at or travel to such other places as the business reasonably requires.",
		PhCompanyAddress, party))

	// Remuneration + termination/exit vary by type.
	h("Remuneration")
	b.WriteString("{{" + PhRemunerationClause + "}}")

	if governance {
		writeGovernanceClauses(party, h, p)
	}

	h("Confidentiality")
	p(fmt.Sprintf("The %s shall keep confidential all trade secrets, financial information, customer and supplier data, and other proprietary or confidential information of the Company, both during the engagement and after it ends, and shall not use or disclose such information except as required to perform the role or as required by law.",
		party))

	h("Intellectual Property")
	p(fmt.Sprintf("All intellectual property, works, inventions and materials created by the %s in the course of the engagement, or using the Company's resources, are the sole property of the Company. The %s hereby assigns to the Company all such rights and shall execute any documents reasonably required to give effect to this assignment.",
		party, party))

	h("Data Protection")
	p(fmt.Sprintf("The Company processes personal data of the %s in accordance with the <b>Data Protection Act, 2019</b>, solely for legitimate engagement, payroll, statutory and administrative purposes, and applies appropriate safeguards. The %s consents to such processing for those purposes.",
		party, party))

	h("Termination and Exit")
	b.WriteString(terminationClause(empType))

	if governance {
		h("Dispute Resolution and Governing Law")
		p("Any dispute arising out of or in connection with these terms shall be resolved as follows: (a) the party raising the dispute shall give the other written notice describing it; (b) the parties shall negotiate in good faith for fourteen (14) days from that notice; (c) failing settlement, the dispute shall be referred to mediation, which shall begin within thirty (30) days; and (d) if mediation does not resolve the dispute, it shall be finally settled by binding arbitration before a sole arbitrator under the <b>Arbitration Act, 1995</b>, administered under the rules of the <b>Nairobi Centre for International Arbitration</b>. Nothing in this clause prevents either party from seeking urgent interim relief from the courts of Kenya.")
		p("These terms are governed by and construed in accordance with the laws of the <b>Republic of Kenya</b>.")
	} else {
		h("Governing Law")
		p("These terms are governed by and construed in accordance with the laws of the <b>Republic of Kenya</b>, and the parties submit to the jurisdiction of the Kenyan courts.")
	}

	p("<b>IN WITNESS WHEREOF</b> the parties have executed these terms on the dates set out below.")

	return b.String()
}

// writeGovernanceClauses writes the governance and conflicts sections for an office-holder.
func writeGovernanceClauses(party string, h, p func(string)) {
	h("Governance and Delegated Authority")
	p(fmt.Sprintf("The %s shall act only within the authority delegated by the Board of Directors, the Company's articles of association, any shareholders' agreement in force and the decision matrix approved by the Board from time to time. Any matter outside that authority shall be referred to the Board or, where required, to the shareholders.", party))
	p(fmt.Sprintf("The performance of the %s against agreed objectives and targets shall be reviewed by the Board at least once every quarter, and the outcome shall be minuted.", party))

	h("Conflicts of Interest and Outside Engagements")
	p(fmt.Sprintf("The %s shall declare in writing to the Board any direct or indirect interest in a proposed transaction or arrangement with the Company, and any outside employment, directorship or business interest, both at signature and whenever it arises. The %s shall not take part in any decision in which they have a conflict of interest, and where the %s is a director, shall observe the general duties of directors under the <b>Companies Act, 2015</b>.", party, party, party))
}

// governanceClausesHTML is the {{governance_clauses}} value: the governance and conflicts
// sections with unnumbered headings, for office-holders only.
func governanceClausesHTML(empType string) string {
	if !isGovernanceType(empType) {
		return ""
	}
	var b strings.Builder
	writeGovernanceClauses(appointee(empType),
		func(s string) { b.WriteString("<h3>" + s + "</h3>") },
		func(s string) { b.WriteString("<p>" + s + "</p>") })
	return b.String()
}

// roleDutiesHTML is the {{role_duties}} value: the generic mandate of a recognised senior-officer
// title, or nothing for any other title.
func roleDutiesHTML(in ContractTermsInput) string {
	r, ok := matchOfficerRole(in.JobTitle)
	if !ok {
		return ""
	}
	party := appointee(in.EmploymentType)
	var b strings.Builder
	b.WriteString("<p>" + r.intro + " In particular, the " + party + " shall:</p><ul>")
	for _, d := range r.duties {
		b.WriteString("<li>" + d + ";</li>")
	}
	b.WriteString("</ul>")
	b.WriteString(fmt.Sprintf("<p>The %s reports to %s.</p>", party, r.reportsTo))
	return b.String()
}

// appointee returns the party noun used throughout the clauses for the given type.
func appointee(t string) string {
	switch t {
	case EmploymentDirector, EmploymentDirectorShareholder:
		return "Director"
	case EmploymentShareholder:
		return "Shareholder"
	case EmploymentContractor:
		return "Contractor"
	case EmploymentInternship:
		return "Intern"
	default:
		return "Employee"
	}
}

// remunerationClause returns the type-specific remuneration paragraph(s).
func remunerationClause(in ContractTermsInput) string {
	if isGovernanceType(in.EmploymentType) {
		return officerRemunerationClause(in)
	}
	switch in.EmploymentType {
	case EmploymentContractor:
		return "<p>The Contractor shall be paid the agreed contract fee for services rendered, against invoice and subject to any applicable withholding tax. The Contractor is engaged as an independent contractor, is responsible for their own statutory obligations, and is not entitled to employee benefits.</p>"
	case EmploymentCasual:
		return "<p>The Casual Worker shall be paid at the agreed daily rate for each day actually worked, payable in accordance with the <b>Employment Act, 2007</b>. No work, no pay applies, and engagement is on a day-to-day basis.</p>"
	case EmploymentInternship:
		return "<p>The Intern shall be paid the agreed monthly stipend for the duration of the internship. The internship is primarily for training and experience and does not constitute an offer of permanent employment.</p>"
	default: // permanent
		return "<p>The Employee shall be paid a monthly salary, payable monthly in arrears by the last day of each month, subject to lawful statutory deductions (PAYE, SHIF, NSSF and any others required by law). The salary shall be reviewed from time to time at the Company's discretion.</p>"
	}
}

// officerRemunerationClause composes the director and shareholder remuneration clause from the
// enabled components of the company's officer pay policy (salary, dividends, bonuses).
func officerRemunerationClause(in ContractTermsInput) string {
	pay := in.pay()
	party := appointee(in.EmploymentType)
	shareholder := in.EmploymentType == EmploymentShareholder || in.EmploymentType == EmploymentDirectorShareholder

	var items []string
	if pay.SalaryEnabled {
		amount := "a salary as set out in the " + party + "'s payroll record or Board resolution"
		if s := strings.TrimSpace(in.Salary); s != "" {
			amount = "a salary of <b>" + esc(s) + "</b> per month"
		}
		lead := "<b>Salary:</b> "
		if in.EmploymentType == EmploymentShareholder {
			lead += "only where the Shareholder also holds an executive role in the Company, "
		}
		item := lead + amount + ", payable monthly in arrears and subject to PAYE and the other statutory deductions required by law"
		if note := strings.TrimSpace(pay.SalaryNote); note != "" {
			item += ". " + esc(note)
		}
		items = append(items, item)
	}
	if pay.DividendsEnabled {
		lead := "<b>Dividends:</b> "
		if in.EmploymentType == EmploymentDirector {
			lead += "where the Director is also a shareholder, "
		}
		reserve := ""
		if pay.ReserveMonths > 0 {
			reserve = " and a reserve equal to " + monthsText(pay.ReserveMonths) + " of fixed costs has been set aside"
		}
		items = append(items, lead+"declared "+dividendTimingText(pay.DividendTiming)+", only out of distributable profits remaining after all operating expenses, liabilities and taxes (including <b>Corporate Income Tax</b>) have been accounted for"+reserve+
			", and paid in proportion to shareholding in accordance with the <b>Companies Act, 2015</b> and the Company's articles of association")
	}
	if pay.BonusesEnabled {
		items = append(items, "<b>Performance bonus:</b> the Board may, at its sole discretion and by a documented resolution, award a performance bonus where the Company's finances allow. The "+
			party+" shall not vote on any resolution about their own bonus, and a bonus awarded in one financial year creates no entitlement to a bonus in any other year")
	}

	var b strings.Builder
	if !pay.SalaryEnabled {
		b.WriteString("<p>No salary, wage or directors' fee is payable to the " + party + " unless the Board resolves otherwise by a documented resolution.</p>")
	}
	if len(items) > 0 {
		b.WriteString("<p>The " + party + "'s remuneration comprises the following:</p><ul>")
		for i, it := range items {
			sep := ";"
			if i == len(items)-1 {
				sep = "."
			}
			b.WriteString("<li>" + it + sep + "</li>")
		}
		b.WriteString("</ul>")
	}
	tail := "Any reimbursement of expenses properly incurred on the Company's business is subject to the Company's expenditure policy and is not remuneration."
	if shareholder {
		tail = "The " + party + " earns no sales commission. " + tail
	}
	b.WriteString("<p>" + tail + "</p>")
	return b.String()
}

func dividendTimingText(t string) string {
	if t == DividendTimingInterimAndFinal {
		return "as an interim dividend at the half year and a final dividend at the end of each financial year"
	}
	return "at the end of each financial year"
}

var smallNumbers = []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten", "eleven", "twelve"}

// monthsText spells a month count the way the clauses do: "three (3) months".
func monthsText(n int) string {
	unit := "months"
	if n == 1 {
		unit = "month"
	}
	if n < len(smallNumbers) {
		return fmt.Sprintf("%s (%d) %s", smallNumbers[n], n, unit)
	}
	return strconv.Itoa(n) + " " + unit
}

// terminationClause returns the type-specific termination/exit paragraph(s).
func terminationClause(empType string) string {
	switch empType {
	case EmploymentDirector:
		return "<p>The Director's office may be vacated in accordance with the <b>Companies Act, 2015</b>, including removal by <b>ordinary resolution of the shareholders under section 139</b>, resignation, or as otherwise provided in the Company's constitution. This is an office of the company and is not governed by employment notice provisions, save in respect of any separate executive/management role.</p>"
	case EmploymentShareholder:
		return "<p>The Shareholder's relationship with the Company ends only through <b>transfer or disposal of shares</b> in accordance with the <b>Companies Act, 2015</b>, the Company's constitution and any shareholders' agreement (including any pre-emption rights). Shareholding is not terminated by employment notice.</p>"
	case EmploymentDirectorShareholder:
		return "<p>Exit is governed by the <b>Companies Act, 2015</b>: the office of Director may be vacated by removal by <b>ordinary resolution under section 139</b>, resignation or per the Company's constitution; and the shareholding ends only through <b>transfer or disposal of shares</b> subject to the constitution and any shareholders' agreement. Employment notice provisions do not apply, save in respect of any separate executive/management role.</p>"
	case EmploymentContractor:
		return "<p>Either party may terminate this engagement by giving the notice period agreed in the contract (or, if none, thirty (30) days' written notice). The Company may terminate immediately for material breach. On termination the Contractor shall be paid for services properly rendered up to the termination date.</p>"
	case EmploymentCasual:
		return "<p>Engagement is on a day-to-day basis and either party may end it at the close of any working day, subject to the <b>Employment Act, 2007</b>. Continuous casual engagement may convert to a term contract where required by law.</p>"
	case EmploymentInternship:
		return "<p>The internship ends automatically on expiry of the agreed internship period. Either party may end it earlier on two (2) weeks' written notice.</p>"
	default: // permanent
		return "<p>Either party may terminate this employment by giving the notice required under the <b>Employment Act, 2007</b> (or the longer period agreed in writing). The Company may summarily dismiss for gross misconduct in accordance with the Act. On termination the Employee is entitled to all accrued statutory dues.</p>"
	}
}

// TenantSlug exposes the tenant slug (branding key) for callers that render tenant-branded
// contracts. Blank on lookup failure.
func (s *Service) TenantSlug(ctx context.Context, tenantID uuid.UUID) string {
	t, err := s.orm.AuthTenant.Get(ctx, tenantID)
	if err != nil {
		return ""
	}
	return t.Slug
}

// ContractSalary returns the salary recorded on the employee's contract (metadata "salary") as
// display text, or "" when none is set.
func (s *Service) ContractSalary(ctx context.Context, tenantID, employeeID uuid.UUID) string {
	c, err := s.EmployeeContract(ctx, tenantID, employeeID)
	if err != nil || c == nil || c.Metadata == nil {
		return ""
	}
	switch v := c.Metadata["salary"].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		if v > 0 {
			return strconv.FormatFloat(v, 'f', -1, 64)
		}
	}
	return ""
}

// ---- Contract terms persistence (tenant-scoped, reuses the Contract ent repo) ----

// EmployeeContract returns the employee's most recent contract row (ent.IsNotFound when none).
func (s *Service) EmployeeContract(ctx context.Context, tenantID, employeeID uuid.UUID) (*ent.Contract, error) {
	return s.orm.Contract.Query().
		Where(contract.TenantID(tenantID), contract.EmployeeID(employeeID)).
		Order(ent.Desc(contract.FieldCreatedAt)).
		First(ctx)
}

// StoredContractTerms returns the saved terms_html for the employee's contract, or "" if there is
// no contract or no stored terms.
func (s *Service) StoredContractTerms(ctx context.Context, tenantID, employeeID uuid.UUID) (string, error) {
	c, err := s.EmployeeContract(ctx, tenantID, employeeID)
	if ent.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return c.TermsHTML, nil
}

// SaveContractTerms upserts the edited HTML onto the employee's contract, creating the Contract
// row if the employee has none. Returns the affected contract.
func (s *Service) SaveContractTerms(ctx context.Context, tenantID, employeeID uuid.UUID, termsHTML string) (*ent.Contract, error) {
	if err := s.ownsEmployee(ctx, tenantID, employeeID); err != nil {
		return nil, err
	}
	c, err := s.EmployeeContract(ctx, tenantID, employeeID)
	if ent.IsNotFound(err) {
		return s.orm.Contract.Create().
			SetTenantID(tenantID).
			SetEmployeeID(employeeID).
			SetTermsHTML(termsHTML).
			Save(ctx)
	}
	if err != nil {
		return nil, err
	}
	return c.Update().SetTermsHTML(termsHTML).Save(ctx)
}

// ---- PDF ----

// RenderContractPDF prints a rendered body on the company's letterhead with the signature blocks: the
// employer and the person, or the employer alone for a certificate.
func RenderContractPDF(in ContractTermsInput, termsHTML string) ([]byte, error) {
	employer := docs.LetterSigner{For: "For and on behalf of " + in.companyName(), Name: in.Signatory.Name, Position: in.Signatory.Position, Signature: in.Signatory.Signature}
	letter := docs.Letter{Company: in.companyName(), Address: in.CompanyAddress, Contact: in.CompanyContact, TaxPIN: in.CompanyKraPin,
		LogoURL: in.LogoURL, PrimaryColor: in.PrimaryColor, Title: in.DocumentTitle(), Subtitle: in.Subtitle}
	if in.CompanySignsOnly {
		if employer.Name != "" {
			employer.Date = in.date().Format("2 January 2006")
		}
		letter.Signers = []docs.LetterSigner{employer}
	} else {
		letter.Signers = []docs.LetterSigner{employer, {For: "The " + appointee(in.EmploymentType), Name: in.employeeName()}}
	}
	return docs.LetterPDF(letter, termsHTML)
}

// SignatureHTML is the signature block of a version that cannot be printed by RenderContractPDF, such
// as the Word file.
func (in ContractTermsInput) SignatureHTML() string {
	block := func(who, name, position string) string {
		line := "______________________________"
		return "<p><br></p><p><b>" + esc(who) + "</b></p><p>Signature: " + line + "</p><p>Name: " + esc(firstNonBlank(name, line)) +
			"</p>" + position + "<p>Date: " + line + "</p>"
	}
	position := ""
	if in.Signatory.Position != "" {
		position = "<p>Position: " + esc(in.Signatory.Position) + "</p>"
	}
	out := block("For and on behalf of "+in.companyName(), in.Signatory.Name, position)
	if !in.CompanySignsOnly {
		out += block("The "+appointee(in.EmploymentType), in.employeeName(), "")
	}
	return out
}

// ---- small helpers (self-contained; no new dependencies) ----

func firstNonBlank(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// esc HTML-escapes dynamic text before embedding it into the generated terms HTML.
func esc(s string) string { return html.EscapeString(s) }
