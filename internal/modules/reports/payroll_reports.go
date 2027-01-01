package reports

import (
	"context"
	"slices"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
)

// Report is the common envelope every report returns: a typed name, the period, column
// headers (for generic table rendering/export), rows, and a totals map.
type Report struct {
	Report  string           `json:"report"`
	Period  PeriodMeta       `json:"period"`
	Columns []string         `json:"columns"`
	Rows    []map[string]any `json:"rows"`
	Totals  map[string]any   `json:"totals"`
	// ColumnDefs (optional) drives a backend-defined dynamic table: header label + type per key.
	// When present the frontend renders these columns (with horizontal scroll + Edit-Columns)
	// instead of its static config; empty = the report uses the static config columns.
	ColumnDefs []ColumnDef `json:"column_defs,omitempty"`
	// Sheets (optional) drives a MULTI-SHEET export (one worksheet per entry) for KRA statutory
	// returns that span several schedules (P9A 12-month grid, P10 Sheet B1/B2/M, NSSF SF24). When
	// present, xlsx renders one sheet per entry; Columns/Rows above remain the flat CSV/JSON view.
	Sheets []ReportSheet `json:"sheets,omitempty"`
}

// Headers names the columns: the header where the report defines one, else the key itself, which is
// what the statutory upload files are read by.
func (r *Report) Headers() []string {
	named := make(map[string]string, len(r.ColumnDefs))
	for _, d := range r.ColumnDefs {
		named[d.Key] = d.Header
	}
	out := slices.Clone(r.Columns)
	for i, key := range out {
		if named[key] != "" {
			out[i] = named[key]
		}
	}
	return out
}

// ReportSheet is one worksheet of a multi-sheet statutory workbook.
type ReportSheet struct {
	Name    string           `json:"name"`
	Columns []string         `json:"columns"`
	Rows    []map[string]any `json:"rows"`
	Totals  map[string]any   `json:"totals,omitempty"`
}

// ColumnDef describes one backend-driven report column.
type ColumnDef struct {
	Key     string `json:"key"`
	Header  string `json:"header"`
	Money   bool   `json:"money,omitempty"`
	Numeric bool   `json:"numeric,omitempty"`
	Sticky  bool   `json:"sticky,omitempty"` // pin to the left (staff no / name)
}

// PeriodMeta echoes the resolved window back to the caller.
type PeriodMeta struct {
	Start string `json:"start"`
	End   string `json:"end"`
	Label string `json:"label,omitempty"` // how a printed report names a month or a year
}

func periodMeta(f Filter) PeriodMeta {
	p := PeriodMeta{Start: f.Start.Format("2006-01-02"), End: f.End.Format("2006-01-02")}
	switch {
	case f.End.Equal(f.Start.AddDate(0, 1, 0)):
		p.Label = f.Start.Format("January 2006")
	case f.End.Equal(f.Start.AddDate(1, 0, 0)):
		p.Label = f.Start.Format("2006")
	}
	return p
}

func money(d decimal.Decimal) string { return d.StringFixed(2) }

// p10aAcc accumulates an employer-return row per employee across the period.
type p10aAcc struct {
	e                            *ent.Employee
	gross, paye, nssf, shif, ahl decimal.Decimal
}

// P10A is the employer PAYE return: ONE row per employee with year-to-date gross, PAYE, NSSF and
// SHIF/NHIF. Column keys match the erp-ui report-runner contract (total_gross_pay/total_paye/…).
func (s *Service) P10A(ctx context.Context, tenantID uuid.UUID, f Filter) (*Report, error) {
	slips, err := s.fetchPayslips(ctx, tenantID, f)
	if err != nil {
		return nil, err
	}
	emps, err := s.employeeMap(ctx, tenantID, slips)
	if err != nil {
		return nil, err
	}
	facts, err := payroll.TaxFacts(ctx, s.orm, tenantID, slips)
	if err != nil {
		return nil, err
	}
	byEmp := map[uuid.UUID]*p10aAcc{}
	order := []uuid.UUID{}
	for _, p := range slips {
		a := byEmp[p.EmployeeID]
		if a == nil {
			a = &p10aAcc{e: emps[p.EmployeeID]}
			byEmp[p.EmployeeID] = a
			order = append(order, p.EmployeeID)
		}
		// The year's total pay and tax, lump sums of final pay included.
		a.gross = a.gross.Add(facts[p.ID].Cash).Add(facts[p.ID].LumpSum)
		a.paye = a.paye.Add(p.Paye)
		a.nssf = a.nssf.Add(p.NssfEmployeeTier1).Add(p.NssfEmployeeTier2)
		a.shif = a.shif.Add(p.ShifOrNhifContribution)
		a.ahl = a.ahl.Add(p.HousingLevy)
	}
	rep := &Report{
		Report:  "P10A",
		Period:  periodMeta(f),
		Columns: []string{"employee_name", "employee_pin", "total_gross_pay", "total_paye", "total_nssf", "total_shif", "total_housing_levy"},
		Rows:    []map[string]any{},
	}
	totGross, totPaye := d(), d()
	for _, id := range order {
		a := byEmp[id]
		rep.Rows = append(rep.Rows, map[string]any{
			"employee_name":      empName(a.e),
			"employee_pin":       pin(a.e),
			"total_gross_pay":    money(a.gross),
			"total_paye":         money(a.paye),
			"total_nssf":         money(a.nssf),
			"total_shif":         money(a.shif),
			"total_housing_levy": money(a.ahl),
		})
		totGross = totGross.Add(a.gross)
		totPaye = totPaye.Add(a.paye)
	}
	rep.Totals = map[string]any{"count": len(order), "total_gross_pay": money(totGross), "total_paye": money(totPaye)}
	return rep, nil
}

// P10 is the employer annual PAYE return as the MULTI-SHEET iTax workbook:
//   - Sheet B1: employees liable to PAYE (paye > 0)
//   - Sheet B2: employees not liable (below the threshold)
//   - Sheet D:  lump sums of final pay and the PAYE on them (only when there are any)
//   - Sheet M:  Affordable Housing Levy per employee (employee 1.5% + employer 1.5%)
//
// The flat Columns/Rows carry a per-employee summary for CSV/JSON.
func (s *Service) P10(ctx context.Context, tenantID uuid.UUID, f Filter) (*Report, error) {
	slips, err := s.fetchPayslips(ctx, tenantID, f)
	if err != nil {
		return nil, err
	}
	emps, err := s.employeeMap(ctx, tenantID, slips)
	if err != nil {
		return nil, err
	}
	type acc struct {
		e                                           *ent.Employee
		gross, full, taxable, nssf, shif, ahl, paye decimal.Decimal // gross is the taxable gross
		ahlBase, ahlEmployer                        decimal.Decimal
		lump, lumpTax                               decimal.Decimal // not in gross, taxable and paye
	}
	facts, err := payroll.TaxFacts(ctx, s.orm, tenantID, slips)
	if err != nil {
		return nil, err
	}
	levies, err := s.levyLines(ctx, tenantID, slips)
	if err != nil {
		return nil, err
	}
	byEmp := map[uuid.UUID]*acc{}
	order := []uuid.UUID{}
	for _, p := range slips {
		a := byEmp[p.EmployeeID]
		if a == nil {
			a = &acc{e: emps[p.EmployeeID]}
			byEmp[p.EmployeeID] = a
			order = append(order, p.EmployeeID)
		}
		a.gross = a.gross.Add(facts[p.ID].Cash)
		a.full = a.full.Add(p.GrossPay)
		a.taxable = a.taxable.Add(p.TaxablePay)
		a.nssf = a.nssf.Add(p.NssfEmployeeTier1).Add(p.NssfEmployeeTier2)
		a.shif = a.shif.Add(p.ShifOrNhifContribution)
		a.ahl = a.ahl.Add(p.HousingLevy)
		a.ahlBase = a.ahlBase.Add(base(levies[p.ID].ahlBase, p.GrossPay))
		a.ahlEmployer = a.ahlEmployer.Add(levies[p.ID].ahlEmployerOf(p))
		l := facts[p.ID]
		a.paye = a.paye.Add(p.Paye.Sub(l.LumpSumTax))
		a.lump, a.lumpTax = a.lump.Add(l.LumpSum), a.lumpTax.Add(l.LumpSumTax)
	}
	b1 := ReportSheet{Name: "B1 - PAYE", Columns: []string{"employee_name", "employee_pin", "gross_pay", "nssf", "shif", "chargeable_pay", "paye"}, Rows: []map[string]any{}}
	b2 := ReportSheet{Name: "B2 - Below Threshold", Columns: []string{"employee_name", "employee_pin", "gross_pay", "reason"}, Rows: []map[string]any{}}
	m := ReportSheet{Name: "Sheet M - AHL", Columns: []string{"employee_name", "employee_pin", "national_id", "gross_salary", "employee_ahl", "employer_ahl", "total_ahl"}, Rows: []map[string]any{}}
	rep := &Report{
		Report:  "P10",
		Period:  periodMeta(f),
		Columns: []string{"employee_name", "employee_pin", "gross_pay", "chargeable_pay", "paye", "paye_liable"},
		Rows:    []map[string]any{},
	}
	lumpSheet := ReportSheet{Name: "D - Lump Sums", Columns: []string{"employee_name", "employee_pin", "lump_sum", "paye"}, Rows: []map[string]any{}}
	totGross, totPaye, totAHL, totAHLR, totLump, totLumpTax := d(), d(), d(), d(), d(), d()
	for _, id := range order {
		a := byEmp[id]
		if a.lump.IsPositive() {
			lumpSheet.Rows = append(lumpSheet.Rows, map[string]any{
				"employee_name": empName(a.e), "employee_pin": pin(a.e), "lump_sum": money(a.lump), "paye": money(a.lumpTax),
			})
			totLump, totLumpTax = totLump.Add(a.lump), totLumpTax.Add(a.lumpTax)
		}
		if a.paye.IsPositive() {
			b1.Rows = append(b1.Rows, map[string]any{
				"employee_name": empName(a.e), "employee_pin": pin(a.e), "gross_pay": money(a.gross),
				"nssf": money(a.nssf), "shif": money(a.shif), "chargeable_pay": money(a.taxable), "paye": money(a.paye),
			})
		} else {
			b2.Rows = append(b2.Rows, map[string]any{
				"employee_name": empName(a.e), "employee_pin": pin(a.e), "gross_pay": money(a.gross), "reason": "Below PAYE threshold",
			})
		}
		m.Rows = append(m.Rows, map[string]any{
			"employee_name": empName(a.e), "employee_pin": pin(a.e), "national_id": natID(a.e), "gross_salary": money(a.ahlBase),
			"employee_ahl": money(a.ahl), "employer_ahl": money(a.ahlEmployer), "total_ahl": money(a.ahl.Add(a.ahlEmployer)),
		})
		totAHLR = totAHLR.Add(a.ahlEmployer)
		rep.Rows = append(rep.Rows, map[string]any{
			"employee_name": empName(a.e), "employee_pin": pin(a.e), "gross_pay": money(a.gross),
			"chargeable_pay": money(a.taxable), "paye": money(a.paye), "paye_liable": a.paye.IsPositive(),
		})
		totGross, totPaye, totAHL = totGross.Add(a.gross), totPaye.Add(a.paye), totAHL.Add(a.ahl)
	}
	b1.Totals = map[string]any{"employee_name": "TOTAL", "gross_pay": money(totGross), "paye": money(totPaye)}
	m.Totals = map[string]any{"employee_name": "TOTAL", "employee_ahl": money(totAHL), "employer_ahl": money(totAHLR), "total_ahl": money(totAHL.Add(totAHLR))}
	rep.Sheets = []ReportSheet{b1, b2, m}
	rep.Totals = map[string]any{"count": len(order), "gross_pay": money(totGross), "paye": money(totPaye)}
	if len(lumpSheet.Rows) > 0 {
		lumpSheet.Totals = map[string]any{"employee_name": "TOTAL", "lump_sum": money(totLump), "paye": money(totLumpTax)}
		rep.Sheets = []ReportSheet{b1, b2, lumpSheet, m}
		rep.Totals["lump_sum"], rep.Totals["lump_sum_paye"] = money(totLump), money(totLumpTax)
	}
	return rep, nil
}

// Statutory is the combined statutory-deductions schedule (PAYE + SHIF/NHIF + NSSF + housing).
func (s *Service) Statutory(ctx context.Context, tenantID uuid.UUID, f Filter) (*Report, error) {
	slips, err := s.fetchPayslips(ctx, tenantID, f)
	if err != nil {
		return nil, err
	}
	emps, err := s.employeeMap(ctx, tenantID, slips)
	if err != nil {
		return nil, err
	}
	rep := &Report{
		Report:  "statutory",
		Period:  periodMeta(f),
		Columns: []string{"employee", "paye", "shif_nhif", "nssf_employee", "nssf_employer", "housing_levy"},
		Rows:    []map[string]any{},
	}
	totPaye, totShif, totNssfE, totNssfR, totHouse := d(), d(), d(), d(), d()
	for _, p := range slips {
		nssfE := p.NssfEmployeeTier1.Add(p.NssfEmployeeTier2)
		rep.Rows = append(rep.Rows, map[string]any{
			"employee":      empName(emps[p.EmployeeID]),
			"paye":          money(p.Paye),
			"shif_nhif":     money(p.ShifOrNhifContribution),
			"nssf_employee": money(nssfE),
			"nssf_employer": money(p.NssfEmployerContribution),
			"housing_levy":  money(p.HousingLevy),
		})
		totPaye = totPaye.Add(p.Paye)
		totShif = totShif.Add(p.ShifOrNhifContribution)
		totNssfE = totNssfE.Add(nssfE)
		totNssfR = totNssfR.Add(p.NssfEmployerContribution)
		totHouse = totHouse.Add(p.HousingLevy)
	}
	rep.Totals = map[string]any{
		"count": len(slips), "paye": money(totPaye), "shif_nhif": money(totShif),
		"nssf_employee": money(totNssfE), "nssf_employer": money(totNssfR), "housing_levy": money(totHouse),
	}
	return rep, nil
}

func pin(e *ent.Employee) string {
	if e == nil {
		return ""
	}
	return e.PinNo
}

func natID(e *ent.Employee) string {
	if e == nil {
		return ""
	}
	return e.NationalID
}
