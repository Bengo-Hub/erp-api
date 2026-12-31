package reports

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/modules/payroll"
)

// musterLayout is the order of the muster roll's columns after the names: the payslip sections, one
// column per item, and the totals between them. Read from the left, gross pay plus claims less the two
// totals is net pay; what follows net pay explains it and changes nothing.
var musterLayout = []struct {
	section string // the payslip_line section whose items stand here
	note    string // added to the header of items that would read as cash otherwise
	total   ColumnDef
}{
	{section: "earning_cash"},
	{total: ColumnDef{Key: "gross_pay", Header: "Gross Pay", Money: true}},
	{section: "reimbursement"},
	{section: "deduction_before_tax"},
	{section: "tax"},
	{total: ColumnDef{Key: "total_statutory", Header: "Total Statutory", Money: true}},
	{section: "deduction_after_tax"},
	{total: ColumnDef{Key: "total_other_ded", Header: "Total Other Ded.", Money: true}},
	{total: ColumnDef{Key: "net_pay", Header: "Net Pay", Money: true}},
	{section: "benefit_noncash", note: " (not in cash)"},
	{section: "relief"},
	{section: "employer_contribution"},
	{section: "deduction_shortfall", note: " (not deducted)"},
}

// musterItem is one kind of item found on the period's payslips.
type musterItem struct{ section, column string }

// slugify turns a component label into a stable column key (lowercase, alnum + underscore).
func slugify(s string) string {
	var b strings.Builder
	prevUS := false
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			prevUS = false
		default:
			if !prevUS && b.Len() > 0 {
				b.WriteByte('_')
				prevUS = true
			}
		}
	}
	return strings.Trim(b.String(), "_")
}

// musterColumns lays out the columns for the items found, in the order they were met inside each
// section, and returns the key of every item's column. Two items whose names differ only in
// punctuation still get a key each.
func musterColumns(found []musterItem) ([]ColumnDef, map[musterItem]string) {
	defs := []ColumnDef{
		{Key: "employee_number", Header: "Staff No.", Sticky: true},
		{Key: "employee_name", Header: "Employee Name", Sticky: true},
	}
	keys := make(map[musterItem]string, len(found))
	taken := map[string]bool{}
	for _, part := range musterLayout {
		if part.section == "" {
			defs = append(defs, part.total)
			continue
		}
		for _, it := range found {
			if it.section != part.section {
				continue
			}
			base := it.section + "_" + slugify(it.column)
			key := base
			for n := 2; taken[key]; n++ {
				key = base + "_" + strconv.Itoa(n)
			}
			taken[key], keys[it] = true, key
			header := it.column
			if !strings.Contains(header, "(") {
				header += part.note
			}
			defs = append(defs, ColumnDef{Key: key, Header: header, Money: true})
		}
	}
	return defs, keys
}

// MusterRoll is the payroll sign-off sheet of the period: one row per payslip and one column per item
// on any of them, so the columns follow what the company pays and deducts. The items are the payslip's
// own lines under the column names of the payroll preview; ColumnDefs tells the screen, the PDF and the
// files how to head them.
func (s *Service) MusterRoll(ctx context.Context, tenantID uuid.UUID, f Filter) (*Report, error) {
	slips, err := s.fetchPayslips(ctx, tenantID, f)
	if err != nil {
		return nil, err
	}
	emps, err := s.employeeMap(ctx, tenantID, slips)
	if err != nil {
		return nil, err
	}
	slices.SortStableFunc(slips, func(a, b *ent.Payslip) int {
		return cmp.Compare(strings.ToLower(empName(emps[a.EmployeeID])), strings.ToLower(empName(emps[b.EmployeeID])))
	})
	ids := make([]uuid.UUID, len(slips))
	for i, p := range slips {
		ids[i] = p.ID
	}
	lines, err := payroll.LinesOf(ctx, s.orm, tenantID, ids)
	if err != nil {
		return nil, err
	}

	var found []musterItem
	seen := map[musterItem]bool{}
	amounts := make([]map[musterItem]decimal.Decimal, len(slips))
	for i, p := range slips {
		amounts[i] = map[musterItem]decimal.Decimal{}
		for _, l := range lines[p.ID] {
			section, amount := payroll.LineAmount(l)
			if amount.IsZero() {
				continue
			}
			it := musterItem{section: section, column: payroll.ItemColumn(l.Code, l.Label)}
			if !seen[it] {
				seen[it] = true
				found = append(found, it)
			}
			amounts[i][it] = amounts[i][it].Add(amount)
		}
	}

	defs, keys := musterColumns(found)
	cols := make([]string, len(defs))
	for i, d := range defs {
		cols[i] = d.Key
	}
	rep := &Report{Report: "Muster Roll", Period: periodMeta(f), Columns: cols, ColumnDefs: defs, Rows: make([]map[string]any, 0, len(slips))}
	totals := map[string]decimal.Decimal{}
	for i, p := range slips {
		e := emps[p.EmployeeID]
		row := map[string]any{"employee_number": empNumber(e), "employee_name": empName(e)}
		put := func(key string, v decimal.Decimal) {
			row[key] = money(v)
			totals[key] = totals[key].Add(v)
		}
		bySection := map[string]decimal.Decimal{}
		for _, it := range found {
			amount := amounts[i][it]
			put(keys[it], amount)
			bySection[it.section] = bySection[it.section].Add(amount)
		}
		put("gross_pay", p.GrossPay)
		put("total_statutory", bySection["deduction_before_tax"].Add(bySection["tax"]))
		put("total_other_ded", bySection["deduction_after_tax"])
		put("net_pay", p.NetPay)
		rep.Rows = append(rep.Rows, row)
	}
	rep.Totals = map[string]any{"count": len(slips)}
	for k, v := range totals {
		rep.Totals[k] = money(v)
	}
	return rep, nil
}

// empNumber returns the employee's HR/payroll number (blank when unset).
func empNumber(e *ent.Employee) string {
	if e == nil || e.EmployeeNumber == nil {
		return ""
	}
	return *e.EmployeeNumber
}
