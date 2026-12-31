package bankpay

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/contactdetails"
	"github.com/Bengo-Hub/erp-api/internal/ent/employee"
	"github.com/Bengo-Hub/erp-api/internal/ent/employeebankaccount"
	"github.com/Bengo-Hub/erp-api/internal/ent/salarydetails"
	"github.com/Bengo-Hub/erp-api/internal/modules/bankfile"
	"github.com/Bengo-Hub/erp-api/internal/modules/employees"
)

// chunk bounds the ids of one query.
const chunk = 1000

// person is what the file needs to know about somebody on the staff.
type person struct {
	*ent.Employee
	salary  *ent.SalaryDetails // nil when none is in force
	account *ent.EmployeeBankAccount
	// unclear is true when there are several accounts and none is marked as the main one.
	unclear bool
	phone   string
}

// named is somebody without a staff record. All that is known of them is on the payment.
func named(d Due) *person {
	return &person{Employee: &ent.Employee{FirstName: d.Name, NationalID: d.IDNumber}, phone: d.Phone}
}

func (p person) onStaff() bool { return p.ID != uuid.Nil }

func (p person) name() string { return strings.TrimSpace(p.FirstName + " " + p.LastName) }

func (p person) number() string {
	if p.EmployeeNumber == nil {
		return ""
	}
	return *p.EmployeeNumber
}

// people loads everybody who gets one of the payments, with the salary in force at a moment.
func (s *Service) people(ctx context.Context, tenantID uuid.UUID, dues []Due, at time.Time) (map[uuid.UUID]*person, error) {
	out := map[uuid.UUID]*person{}
	var ids []uuid.UUID
	for _, d := range dues {
		if _, ok := out[d.EmployeeID]; !ok && d.EmployeeID != uuid.Nil {
			out[d.EmployeeID] = nil
			ids = append(ids, d.EmployeeID)
		}
	}
	for part := range slices.Chunk(ids, chunk) {
		staff, err := s.orm.Employee.Query().Where(employee.TenantID(tenantID), employee.IDIn(part...)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("bank file: staff: %w", err)
		}
		salaries, err := s.orm.SalaryDetails.Query().Where(salarydetails.TenantID(tenantID), salarydetails.EmployeeIDIn(part...), salarydetails.IsActive(true)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("bank file: salaries: %w", err)
		}
		accounts, err := s.orm.EmployeeBankAccount.Query().Where(employeebankaccount.TenantID(tenantID), employeebankaccount.EmployeeIDIn(part...)).
			Order(ent.Desc(employeebankaccount.FieldIsPrimary), ent.Desc(employeebankaccount.FieldCreatedAt)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("bank file: bank accounts: %w", err)
		}
		contacts, err := s.orm.ContactDetails.Query().Where(contactdetails.TenantID(tenantID), contactdetails.EmployeeIDIn(part...)).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("bank file: contacts: %w", err)
		}
		rows := map[uuid.UUID][]*ent.SalaryDetails{}
		for _, r := range salaries {
			rows[r.EmployeeID] = append(rows[r.EmployeeID], r)
		}
		for _, e := range staff {
			p := &person{Employee: e, salary: employees.SalaryInForce(rows[e.ID], at)}
			if p.salary != nil {
				p.phone = strings.TrimSpace(p.salary.PayoutPhone)
			}
			out[e.ID] = p
		}
		for _, a := range accounts {
			p := out[a.EmployeeID]
			if p == nil || (a.Status != "" && !strings.EqualFold(a.Status, "active")) {
				continue
			}
			switch {
			case p.account == nil:
				p.account = a
			case !p.account.IsPrimary:
				p.unclear = true
			}
		}
		for _, c := range contacts {
			if p := out[c.EmployeeID]; p != nil && p.phone == "" && c.Phone != nil {
				p.phone = strings.TrimSpace(*c.Phone)
			}
		}
	}
	return out, s.fillBankCodes(ctx, tenantID, out)
}

// fillBankCodes gives an account that was saved without a bank code the code of the bank with
// exactly that name. Treasury owns the list of banks. Without it the account is reported as
// incomplete, so a failure here is not an error.
func (s *Service) fillBankCodes(ctx context.Context, tenantID uuid.UUID, everybody map[uuid.UUID]*person) error {
	var open []*ent.EmployeeBankAccount
	for _, p := range everybody {
		if p != nil && p.account != nil && p.account.BankCode == "" && p.account.BankName != "" {
			open = append(open, p.account)
		}
	}
	if len(open) == 0 || !s.treasury.Enabled() {
		return nil
	}
	raw, err := s.treasury.ListBanks(ctx, tenantID, "kenya")
	if err != nil {
		s.log.Warn("bank list for the bank file", zap.Error(err))
		return nil
	}
	type bank struct{ Code, Name string }
	var list struct{ Banks, Data []bank }
	if err := json.Unmarshal(raw, &list); err != nil {
		s.log.Warn("read the bank list for the bank file", zap.Error(err))
		return nil
	}
	codes := map[string]string{}
	for _, b := range append(list.Banks, list.Data...) {
		codes[strings.ToLower(strings.TrimSpace(b.Name))] = b.Code
	}
	for _, a := range open {
		a.BankCode = codes[strings.ToLower(strings.TrimSpace(a.BankName))]
	}
	return nil
}

// payment turns a payment due into a line of the file, or says why it cannot be one.
func (p *person) payment(d Due) (bankfile.Payment, Reason) {
	out := bankfile.Payment{Name: p.name(), StaffNumber: p.number(), IDNumber: p.NationalID, Email: p.Email,
		Amount: d.Amount, Currency: d.Currency, Reference: cmp.Or(d.Reference, p.number()), Narration: d.Narration}
	method := d.Method
	if method == "" && p.salary != nil {
		method = p.salary.PreferredPayoutMethod
	}
	if method == "" && !p.onStaff() {
		method = "mobile_money"
	}
	switch method {
	case "":
		out.Mobile = p.account == nil
	case "bank_transfer", "equity_bank":
		if !p.onStaff() {
			return out, Reason{"no_record", "To be paid to a bank account, which only works for somebody with a staff record. Pay by M-Pesa, or add them to the staff"}
		}
	case "mpesa_b2c", "paystack_mobile", "mobile_money":
		out.Mobile = true
	case "cash":
		return out, Reason{"cash", "Paid in cash"}
	case "cheque":
		return out, Reason{"cash", "Paid by cheque"}
	case "airtel":
		return out, Reason{"other_way", "Paid by Airtel Money"}
	default:
		return out, Reason{"other_way", "Paid another way: " + strings.ReplaceAll(method, "_", " ")}
	}
	if out.Mobile {
		out.Account = p.phone
		switch {
		case p.phone == "" && method == "":
			return out, Reason{"no_account", "No bank account and no phone number"}
		case p.phone == "":
			return out, Reason{"no_phone", "No M-Pesa number"}
		case bankfile.Phone(p.phone, "") == "":
			return out, Reason{"no_phone", "The M-Pesa number is not a Kenyan mobile number"}
		}
		return out, Reason{}
	}
	switch {
	case p.account == nil:
		return out, Reason{"no_account", "No bank account"}
	case p.unclear:
		return out, Reason{"no_account", "Several bank accounts and none is marked as primary"}
	}
	a := p.account
	out.Account, out.AccountName = strings.TrimSpace(a.AccountNumber), a.AccountName
	out.BankName, out.BankCode, out.BranchName, out.BranchCode = a.BankName, a.BankCode, a.BranchName, a.BranchCode
	return out, Reason{}
}

// incomplete explains a line the bank would refuse because required columns are blank.
func incomplete(pay bankfile.Payment, columns []string) Reason {
	if !pay.Mobile && bankfile.SortCode(pay.BankCode, pay.BranchCode) == "" {
		switch {
		case strings.TrimSpace(pay.BranchCode) == "":
			return Reason{"no_branch_code", "The bank account has no branch code"}
		case strings.TrimSpace(pay.BankCode) == "":
			return Reason{"no_branch_code", "The bank account has no bank code"}
		}
		return Reason{"no_branch_code", "The bank code and the branch code do not fit together"}
	}
	return Reason{"incomplete", "Missing for this file: " + strings.Join(columns, ", ")}
}
