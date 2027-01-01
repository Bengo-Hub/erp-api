package reports

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/schema"
	"github.com/Bengo-Hub/erp-api/internal/ent/taxcard"
	"github.com/Bengo-Hub/erp-api/internal/modules/payrollsettings"
	"github.com/Bengo-Hub/erp-api/internal/modules/taxcards"
)

// card is one person's tax deduction card within the period of a report.
type card struct {
	e *ent.Employee
	*taxcards.Figures
}

// cards are the tax deduction cards of the people in the report, by name. The months HR entered for the
// time before the payroll was here count too. A report of one outlet, department or region covers the
// people who have a payslip there.
func (s *Service) cards(ctx context.Context, tenantID uuid.UUID, f Filter) ([]card, error) {
	slips, err := s.fetchPayslips(ctx, tenantID, f)
	if err != nil {
		return nil, err
	}
	year := f.Start.Year()
	q := s.orm.TaxCard.Query().Where(taxcard.TenantID(tenantID), taxcard.Year(year))
	if f.EmployeeID != nil {
		q = q.Where(taxcard.EmployeeID(*f.EmployeeID))
	}
	rows, err := q.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("reports: load tax cards: %w", err)
	}
	narrowed := f.OutletID != nil || f.DepartmentID != nil || f.RegionID != nil
	paid := slipEmployeeIDs(slips)
	entered := map[uuid.UUID]map[int]schema.TaxCardMonth{}
	for _, r := range rows {
		if narrowed && !slices.Contains(paid, r.EmployeeID) {
			continue
		}
		for month, m := range r.Earlier {
			if at := time.Date(year, time.Month(month), 1, 0, 0, 0, 0, time.UTC); at.Before(f.Start) || !at.Before(f.End) {
				continue
			}
			if entered[r.EmployeeID] == nil {
				entered[r.EmployeeID] = map[int]schema.TaxCardMonth{}
			}
			entered[r.EmployeeID][month] = m
		}
	}
	figures, err := taxcards.Build(ctx, s.orm, payrollsettings.NewService(s.orm, s.systemTenant), tenantID, year, slips, entered)
	if err != nil {
		return nil, err
	}
	emps, err := s.employeesByID(ctx, tenantID, slices.Collect(maps.Keys(figures)))
	if err != nil {
		return nil, err
	}
	out := make([]card, 0, len(figures))
	for id, fig := range figures {
		out = append(out, card{e: emps[id], Figures: fig})
	}
	slices.SortFunc(out, func(a, b card) int {
		return cmp.Or(strings.Compare(empName(a.e), empName(b.e)), strings.Compare(pin(a.e), pin(b.e)))
	})
	return out, nil
}

var p9Columns = []ColumnDef{
	{Key: "employee_name", Header: "Employee", Sticky: true},
	{Key: "employee_pin", Header: "KRA PIN"},
	{Key: "national_id", Header: "National ID"},
	{Key: "total_gross_pay", Header: "Gross pay", Money: true},
	{Key: "pension", Header: "NSSF and pension", Money: true},
	{Key: "housing_levy", Header: "Housing levy", Money: true},
	{Key: "shif", Header: "SHIF", Money: true},
	{Key: "medical_fund", Header: "Retirement medical fund", Money: true},
	{Key: "mortgage_interest", Header: "Home loan interest", Money: true},
	{Key: "disability_exemption", Header: "Disability exemption", Money: true},
	{Key: "chargeable_pay", Header: "Chargeable pay", Money: true},
	{Key: "tax_charged", Header: "Tax charged", Money: true},
	{Key: "personal_relief", Header: "Personal relief", Money: true},
	{Key: "insurance_relief", Header: "Insurance relief", Money: true},
	{Key: "total_tax", Header: "PAYE", Money: true},
	{Key: "net_pay", Header: "Net pay on payslips", Money: true},
}

// P9 lists the year's totals of everybody's tax deduction card, one row per employee.
func (s *Service) P9(ctx context.Context, tenantID uuid.UUID, f Filter) (*Report, error) {
	cards, err := s.cards(ctx, tenantID, f)
	if err != nil {
		return nil, err
	}
	rep := &Report{Report: "P9", Period: periodMeta(f), ColumnDefs: p9Columns, Rows: []map[string]any{}}
	for _, c := range p9Columns {
		rep.Columns = append(rep.Columns, c.Key)
	}
	chargeable, paye, net := d(), d(), d()
	for _, c := range cards {
		t := c.Total
		rep.Rows = append(rep.Rows, map[string]any{
			"employee_name": empName(c.e), "employee_pin": pin(c.e), "national_id": natID(c.e),
			"total_gross_pay": money(t.Gross), "pension": money(t.PensionDeducted()), "housing_levy": money(t.HousingLevy),
			"shif": money(t.SHIF), "medical_fund": money(t.Medical), "mortgage_interest": money(t.Interest),
			"disability_exemption": money(t.Exempt), "chargeable_pay": money(t.Chargeable), "tax_charged": money(t.Tax),
			"personal_relief": money(t.PersonalRelief), "insurance_relief": money(t.InsuranceRelief),
			"total_tax": money(t.PAYE), "net_pay": money(t.Net),
		})
		chargeable, paye, net = chargeable.Add(t.Chargeable), paye.Add(t.PAYE), net.Add(t.Net)
	}
	rep.Totals = map[string]any{"count": len(cards), "chargeable_pay": money(chargeable), "total_tax": money(paye), "net_pay": money(net)}
	return rep, nil
}

// p9aColumns are KRA's columns A to O for one month, and the disability exemption, which KRA's form leaves out.
var p9aColumns = []string{
	"month", "basic_salary", "benefits_non_cash", "value_of_quarters", "total_gross_pay", "e1_30_percent", "e2_actual", "e3_fixed",
	"housing_levy", "shif", "prmf", "owner_occupied_interest", "total_deductions", "disability_exemption", "chargeable_pay",
	"tax_charged", "personal_relief", "insurance_relief", "paye_tax",
}

func p9aRow(month string, a taxcards.Amounts) map[string]any {
	return map[string]any{
		"month": month, "basic_salary": money(a.Basic), "benefits_non_cash": money(a.Benefits), "value_of_quarters": money(a.Quarters),
		"total_gross_pay": money(a.Gross), "e1_30_percent": money(a.PensionShare), "e2_actual": money(a.Pension),
		"e3_fixed": money(a.PensionLimit), "housing_levy": money(a.HousingLevy), "shif": money(a.SHIF), "prmf": money(a.Medical),
		"owner_occupied_interest": money(a.Interest), "total_deductions": money(a.Deductions), "disability_exemption": money(a.Exempt),
		"chargeable_pay": money(a.Chargeable), "tax_charged": money(a.Tax), "personal_relief": money(a.PersonalRelief),
		"insurance_relief": money(a.InsuranceRelief), "paye_tax": money(a.PAYE),
	}
}

// P9A is the workbook with one sheet per employee, month by month. The flat rows carry each person's
// year for the screen and for CSV.
func (s *Service) P9A(ctx context.Context, tenantID uuid.UUID, f Filter) (*Report, error) {
	cards, err := s.cards(ctx, tenantID, f)
	if err != nil {
		return nil, err
	}
	rep := &Report{
		Report:  "P9A",
		Period:  periodMeta(f),
		Columns: []string{"employee_name", "employee_pin", "national_id", "total_gross_pay", "total_chargeable", "total_paye", "total_net"},
		Rows:    []map[string]any{},
	}
	for i, c := range cards {
		sheet := ReportSheet{Name: p9aSheetName(c.e, i), Columns: p9aColumns, Rows: []map[string]any{}, Totals: p9aRow("TOTAL", c.Total)}
		for _, m := range c.Months {
			at := time.Date(f.Start.Year(), time.Month(m.Month), 1, 0, 0, 0, 0, time.UTC)
			if !at.Before(f.Start) && at.Before(f.End) {
				sheet.Rows = append(sheet.Rows, p9aRow(at.Format("Jan 2006"), m.Amounts))
			}
		}
		rep.Sheets = append(rep.Sheets, sheet)
		rep.Rows = append(rep.Rows, map[string]any{
			"employee_name": empName(c.e), "employee_pin": pin(c.e), "national_id": natID(c.e), "total_gross_pay": money(c.Total.Gross),
			"total_chargeable": money(c.Total.Chargeable), "total_paye": money(c.Total.PAYE), "total_net": money(c.Total.Net),
		})
	}
	return rep, nil
}

// p9aSheetName builds a unique, xlsx-safe worksheet name (at most 31 characters, no []:*?/\) for an employee.
func p9aSheetName(e *ent.Employee, idx int) string {
	name := []rune(cmp.Or(empName(e), "Employee"))
	prefix := fmt.Sprintf("%d ", idx+1) // guarantees uniqueness even for duplicate names
	if len(name) > 31-len(prefix) {
		name = name[:31-len(prefix)]
	}
	return prefix + strings.NewReplacer("[", "(", "]", ")", ":", "-", "*", "-", "?", "-", "/", "-", "\\", "-").Replace(string(name))
}
