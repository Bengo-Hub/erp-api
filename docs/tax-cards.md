# Yearly tax cards (P9)

Every employee needs a tax deduction card for the year to file their income tax return. The ERP builds it
from the payslips, lets HR add the months paid before the payroll was here, sends it, and reminds people
before KRA's deadline. Code: `internal/modules/taxcards` (the figures), `internal/modules/payemails/tax_cards.go`
and `tax_season.go` (sending), `internal/modules/docs/tax_card_pdf.go` (KRA's form), routes in
`internal/http/handlers/tax_cards.go`.

## 1. The figures

One card has twelve months with KRA's columns A to O. The payslip gives a month its figures once the payroll
is approved. Nothing is worked out a second time: the tax in column L is the PAYE plus the reliefs of the
payslip.

- **A** is pay in cash that is taxed. Per diem within the daily limit and other tax-free pay are left out, and
  so is the lump sum of a leaver's final pay, which has a tax rule of its own.
- **B** is what was taxed without being paid in cash.
- **E** has the pension and NSSF together: 30% of A, the amount paid in, and the limit of 30,000 a month
  (20,000 until November 2024). Column J takes the lowest. A month of 2026 or before in which NSSF and a scheme
  were deducted above the limit is pointed out in `checks`.
- **K** is after the exemption of a person with a disability. KRA's form has no column for it, so the PDF says
  it in a note.

A month without a payslip is one of these: before the start date or after the last day (not expected),
entered by HR, marked as not paid, waiting for the approval of its payroll, or missing. Without a start date
on the staff record all twelve months are expected.

A card is **ready** when no month is missing or waiting, the year is over and the company's own KRA PIN is
known. Somebody who left gets theirs as
soon as the final pay is approved, because the next employer asks for it. Consultants have no card: their tax is
withholding tax.

**The employer's PIN** belongs to auth-api (`tenants.tax_pin`). The public company lookup leaves it out since
9 November 2026, so erp-api reads it with its service key (`BrandingClient.TaxPIN`, `GET
/api/v1/s2s/{tenant}/tax-identity`) and keeps it for six hours; a change at auth-api (`auth.tenant.updated`)
clears it. Payslips, letters and contracts get it the same way (`BrandingClient.Company`). Without it a card
that is complete otherwise has the state `employer` and waits: iTax asks for the PIN of the employer in the
employment section of the return, and matches it with the employer's own PAYE return. An administrator of the
company sets it on the ERP dashboard, the P9 page or Process Payroll, which save it at auth-api.

## 2. Months paid before the payroll was here

`tax_cards.earlier` keeps them, by month: `{"1": {"basic": 50000, "pension": 3000, "housing_levy": 750, "shif":
1375, "paye": 5845.85}, "2": {"not_paid": true}}`. `null` removes a month. A month with a payslip cannot be
entered. Figures below zero, or deductions above the pay, are refused. PAYE that does not agree with KRA's
bands of that month is kept and named in `checks`, because the card has to show what was really deducted.

## 3. Sending and reminding

The job `RunTaxSeason` runs every hour and looks at last year, between 08:00 and 18:00 of the company's time:

1. From 15 January every card that is ready goes out once by e-mail. One that failed or came back waits for HR.
   Somebody without an address gets theirs when HR adds one.
2. 30, 7 and 1 day before the deadline whoever has not filed is reminded: by e-mail with the card, in the app and
   by WhatsApp where the company has credits (template `hrm_tax_return_reminder_v1_btn`). Not within three days
   after the card itself.
3. People with `hrm.payroll.manage` hear once at each stage which cards are not complete.
4. After the deadline nothing goes out.

The employee ends the reminders by marking the return as filed.

Settings: `/hrm/payroll-settings/tax-cards` (`send_from`, `filing_deadline`, `reminder_days`, `whatsapp`) with
platform defaults. Whether the two e-mails go by themselves, and their words, are in
`/hrm/payroll-settings/pay-emails` with the other papers ([pay-emails.md](pay-emails.md)).

## 4. Routes under `/api/v1/hrm/payroll/tax-cards`

| Route | Who | What it does |
| --- | --- | --- |
| `GET /?year=&state=&page=&limit=` and the people filters | `hrm.payroll.view` | the cards with their months, the last e-mail and reminder, `counts`, `send_from`, `filing_deadline`. `state`: ready, missing, waiting, employer, open |
| `GET /{employee_id}?year=`, `GET /{employee_id}/pdf?year=` | `hrm.payroll.view` | one card. The PDF of an incomplete one is marked as a draft |
| `PUT /earlier-months` `{year, people: [{employee_id, months}]}` | `hrm.payroll.manage` | keeps earlier months, up to 500 people at a time |
| `POST /send` `{year, employee_ids, kind?, subject?, message?, send_at?, again?}` | `hrm.payroll.manage` | sends the cards, or the reminder with `kind` `tax_reminder` |
| `GET /me?year=`, `GET /me/pdf?year=` | the employee | their own card. The PDF answers 409 until the card is complete |
| `POST /me/filed` `{year, filed}` | the employee | marks the return as filed, or takes that back |

`year` is last year when it is left out.

## 5. Sources

- [KRA, Finance Act 2026: what it means for you](https://www.kra.go.ke/popular-links/finance-act-2026-what-it-means-for-you):
  from 1 January 2027 individuals file by the last day of the fourth month after the year, 30 April.
- [KRA, P9 form template 2025](https://www.kra.go.ke/images/publications/P9-FORM-Template-2025.pdf): the form and its columns.
- [Income Tax Act, 2026 edition](https://www.kra.go.ke/images/publications/Income-Tax-Act-2026.pdf), s.22A(1) and (8):
  the pension limit and NSSF inside it.
- [KRA, PAYE brochure 2026](https://www.kra.go.ke/images/publications/PAYE-Brochure-2026.pdf): rates, reliefs, pay that is not taxed.
- KRA publishes no day by which an employer must hand out the P9. 15 January leaves time for the December payroll.
