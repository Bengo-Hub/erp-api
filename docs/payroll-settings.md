# Payroll settings: platform defaults, tenant choices

Payroll configuration is defined once at platform level and every organisation inherits it. An
organisation changes only what it needs, and that change stays its own. Nothing is copied per
tenant except the one item a tenant chooses to customise.

The platform rows belong to the synthetic system tenant `PAYROLL_SYSTEM_TENANT_ID` (default
`00000000-0000-0000-0000-0000000005ff`). All resolution goes through `internal/modules/payrollsettings`;
the settings screens, the payroll engine config, payslip lines and statutory reports use the same
resolver, so what an organisation sees is what its payroll computes.

## What is inherited and how a tenant changes it

| Setting | Platform rows | Tenant change | Stored as |
|---|---|---|---|
| Statutory formulas (PAYE primary and secondary, NSSF, SHIF, NHIF, Housing Levy, NITA) | `payroll_formulas` + bands + split under the system tenant | **Customise** copies that one formula (row, bands, split) to the tenant; **Revert** deletes the tenant's versions | Tenant formula rows for that `(type, category)` |
| KRA reliefs (personal, insurance, affordable housing, disability, pension, mortgage interest) | `payroll_reliefs` under the system tenant | Switch on or off, or set own amounts; **Revert** removes the tenant row | A tenant relief row with the same title. A row with zero limit and zero percentage is an on/off choice only and keeps the platform amounts |
| Earnings, deductions, benefits | `payroll_components` catalogue under the system tenant, code in `wb_code` | Switch on or off, or set own title, amount and rates; **Revert** drops the choice | One JSON record per tenant in `app_settings` key `payroll.components`, keyed by component code |
| Statutory on/off (PAYE, NSSF, SHIF, Housing Levy, NITA) | On for everyone | Tax & Statutory tab or the switch on the statutory component | `general_hr_settings` toggles (tenant row only, never inherited) |

A tenant may still create its own components and formulas; they show as **Own**. A tenant component
with the same code or title as a platform component replaces it in the tenant's list.

## Resolution rules

**Formulas.** For a payroll month the resolver picks, in order: the tenant's version in force that
month, the platform version in force that month, the tenant's current version, the platform's
current version. A version is in force from its `effective_from`; a superseded version only covers
its closed window (`effective_from` to `effective_to`), so re-running an earlier month uses the rates
of that month. Saving a new current version closes the previous one the day before its start. A
missing required formula still fails the run (no silent zero).

**Components.** Statutory components are on by default and follow the tenant's statutory toggles.
Module-managed components (basic pay, overtime, holiday work, piece work, expense claims, loans,
advances, losses and damages, staff purchases) are on: their amounts and lines come from their own
approved records. Every other component is opt-in. A benefit assigned to a component the tenant has
switched off is not paid. A platform component the platform owner switched off is off for everyone.

**Per-employee earnings and deductions.** A component the organisation has switched on (not
statutory and not driven by its own module) can be given to individual employees on the employee
page, tab **Earnings and deductions**. Each assignment is an `employee_benefits` row (the table the
legacy system used for per-employee benefits) with `component_id`, `amount`, `effective_date` and
`end_date` (first day of the start and end months), `is_active`, and `metadata` holding
`percentage`, `percent_of` (`basic` or `gross`) and `reference` (the scheme, membership or policy
number). HELB, SACCO, union dues, pension, provident fund, insurance premium and court orders need a
reference (`reference_label` on the component says which number). A payroll run applies them as follows:

- Only assignments whose months cover the period, on components still switched on. Switching a
  component off stops it for every employee it was assigned to; the assignment is kept and shows as
  switched off.
- Amount: the assignment's own percentage or amount, else the component's default amount, else its
  default rate. A percentage applies to basic pay, or to gross pay (basic plus the fixed and
  basic-based earnings assigned) when `percent_of` is `gross`.
- Earnings: a taxable component is a taxable allowance (gross, NSSF, SHIF, Housing Levy and PAYE); a
  non-taxable one (per diem) adds to gross and net pay only.
- Deductions come off after the statutory deductions, PAYE and the recoverables (loans, advances,
  losses, staff purchases), in the deduction order's phase and then component priority. They are
  listed and totalled with the non-statutory deductions. Pension and provident fund count towards
  the pension relief and an insurance premium towards the insurance relief; when the salary tab
  records the same contribution the larger figure counts, not the sum. Relief follows the assigned
  amount even when net pay could not cover all of it. Only these codes change PAYE.
- Rule for a deduction larger than net pay: it is capped at the net pay left and the remainder is
  reported (`DeductionShortfall` on the run result, `deduction_shortfall` in the preview, and
  a `deduction_shortfall` payslip line that no total counts); it is not carried forward.
- Loans, advances, losses and staff purchases stay within the limits of the Employment Act, section 19:
  all deductions together at most two thirds of the pay, and loans at most half of the pay left after
  the other deductions. What does not fit stays on the balance for the next month.
- Payslip lines carry the component title the organisation sees and its `component_id`.

**What a person owes.** The run takes these for every pay type (staff, casual workers, consultants):

- Loans that are switched on, from the month of their start date to the month of their end date.
- Approved advances and losses issued by the end of the month: the installment of the repayment plan,
  or the whole amount when there is no plan. One that nobody approved comes off no pay, because
  section 19 of the Employment Act allows a loss to be deducted only when the employee is at fault.
  Whoever records an advance or a loss may approve it, so saving it approves it. A record about the
  person who saves it waits for somebody else: nobody approves or declines their own, and a change a
  person makes to their own approved record sends it back to waiting.
- Staff purchases from their payroll month on, in installments or in full.

**Expense claims.** An approved claim is booked in treasury, so it can no longer be changed or deleted, and
nobody approves a claim of their own. On an edit, an empty project, cost centre or description is taken off
and a field that is not sent stays. `days` and `daily_rate` of a per diem are kept on the claim: the days
decide how much of it is free of tax.

**Deleting a run.** `POST /hrm/payroll/payroll` with `{"command": "delete_run"}` removes every payslip of a month
and what the run recorded, so it can be run fresh. Only a platform owner may do it, and a run that is posted,
paid or in a bank file stays (`can_delete` in the run status). Loans, advances and staff purchases get back
what the run had taken.

**Who is missing from a payroll.** A run can be for a part of the staff, so a month can have payslips for some
people only. `GET /hrm/payroll/run-coverage?payment_period=YYYY-MM&outlet_id=` works the month out for everybody
with the same code as the run, stores nothing, and compares the result with the payslips: `missing` (pay and no
payslip), `changed` (an open payslip with another amount than a run gives now), `extra` (an open payslip of
somebody a run does not pay any more), `left_out` (no payslip until HR fills in what the message names) and, while
the payroll is open, `attendance` (days that are paid although they are empty, flagged or without a clock-out). Every
page that shows payslips of a month uses this one answer. It is empty for a month nobody has run yet, and for a
month that is posted in full once the month after it is over. The approver reads the number of missing people in
the request ("Payroll Dec 2026, 7 payslips, 10 people without one"); sending the run is still allowed.

**The list of payrolls.** `GET /hrm/payroll/months` adds the payslips up per month in the database: number, gross
pay, net pay, and how many are draft, pending, approved, rejected, posted and paid. It takes the search
and the people filters of the payslip list.

The lists of advances and losses filter by the date they show (the issue date, or the day the record was
made when it has none).

**Nothing is left out without a word.** The preview lists, per person, an advance or
loss that waits for approval (`waiting_approval`), a loan whose end date passed or that has no
installment (`loan_not_deducted`), a component given to the person but switched off (`component_off`) or
without a value (`component_no_value`), and what the limits left for later (`deduction_limited`). The pay
summary on the employee page shows the same notes. Each preview row carries `items`: every line of the
payslip with its section, code, label, amount and `column`, the name shared by the same kind of item.

**The same lines everywhere.** A run writes one payslip line per item, and the preview, the payslip
(screen, PDF, CSV, Excel), and the muster roll all read those lines through `payroll.LinesOf` and
`payroll.LineAmount`. A new component shows up in all of them without further work.

| Line section | On the payslip | In net pay |
|---|---|---|
| `earning_cash`, `reimbursement` | Earnings | added |
| `deduction_before_tax`, `tax`, `deduction_after_tax` | Deductions | taken off |
| `relief` | Tax relief, in the P.A.Y.E. above | already in the P.A.Y.E. line |
| `employer_contribution` | Paid by the employer on top | no |
| `benefit_noncash` | Benefits not paid in cash | no, taxed only |
| `deduction_shortfall` | Not deducted this month | no, still owed or let go |

- Section 20 of the Employment Act asks for an itemised statement of every deduction and its purpose, so
  a line keeps its own title (what a loss was, what a staff purchase was) and nothing is added together.
- A list longer than a page carries on under the same heading on the next page. A usual payslip fits one.
- The bank account is printed only when the salary of that month was paid by bank transfer.
- The muster roll has one column per kind of item (`payroll.ItemColumn`): every staff purchase of a month
  is one column, named after the kind and not after the pizza. When it is wider than the page the PDF prints
  it in parts and repeats the staff number and the name. CSV and Excel keep one wide table.

**Fringe benefit tax** is charged only on loans marked for it. It is off by default on loan types and
loans.

Endpoints: `GET|POST /employees/{employeeId}/components`, `PUT|DELETE
/employees/{employeeId}/components/{id}` (view needs `hrm.payroll.view`, changes `hrm.payroll.manage`).
Each component in `GET /payroll-components` carries `assignable` and `reference_label`.

**SHIF minimum.** SHIF is 2.75% of gross with a KES 300 monthly minimum. A band cannot express a
floor, so the minimum is `metadata.minimum_contribution` on the platform SHIF formula and the engine
charges it whenever there is pay (`FormulaRates.MinimumContribution`). It is inherited like the rest:
a tenant that customises SHIF gets the minimum on its copy, a tenant version that records none (an
older copy) uses the platform's, and a platform change reaches every tenant that records none. `cmd/seed-payroll` sets 300 on platform SHIF versions that record no
minimum and leaves a recorded value alone (zero included). The formula editor shows it as **Minimum
Monthly Contribution**; `minimum_contribution` on the formula endpoints (omitted on update keeps it).

**Reliefs.** Personal and insurance relief are statutory and on by default. Switching Personal
Relief off removes it from PAYE for that tenant only.

## Bank payment files

The templates of the files a company uploads to its bank are inherited the same way: built in, then
changed by the platform owner, then by the company. A company keeps only the fields it changed, in
`app_settings` key `payroll.bank_templates`. See [bank-payment-files.md](bank-payment-files.md).

## Who can change what

- Tenant payroll managers: switch components and reliefs on or off, customise and revert.
- Platform owner: only a request with `?scope=platform` reads and writes the platform rows, and it
  reaches every tenant that has not customised that item. Without it the platform owner edits the
  values of the company on screen, like that company's own payroll manager. A current platform
  formula and statutory platform components cannot be deleted.

## Endpoints (under `/api/v1/hrm/payroll-settings`)

- `GET /payroll-components?category=Earnings|Deductions|Benefits[&active=true]`: resolved list with
  `source` (`platform` or `tenant`), `is_platform`, `customised`, `opt_in`, `statutory`, `managed_by`.
- `PUT /payroll-components/{id}`: on a platform component this saves the tenant's own values.
- `POST /payroll-components/{id}/activation` `{"is_active": true}` and `POST /payroll-components/{id}/revert`.
- `GET /formulas`: tenant rows plus every platform formula the tenant has not customised, each with
  `source` and, on tenant rows, `overrides_id`.
- `POST /formulas/{id}/customise`, `POST /formulas/{id}/revert`, `DELETE /formulas/{id}` (own rows).
- `GET /formulas/reliefs`, `GET /formulas/relief-status?relief_type=personal_relief`,
  `POST /formula-management` with `update_relief` or `revert_relief`.
- `GET`, `PUT`, `DELETE /final-pay`: the inherited rates of a leaver's final pay (AppSetting
  `payroll.final_pay`), with the source of each field. See [people-lifecycle.md](people-lifecycle.md).
- `GET`, `PUT`, `DELETE /attendance-pay`: whether the monthly pay follows the month sheet (AppSetting
  `payroll.attendance_pay`). See [time-attendance.md](time-attendance.md), section 4.
- `GET`, `PUT`, `DELETE /pay-emails`: when payslips and the other papers about pay are e-mailed by themselves and
  what the e-mails say (AppSetting `payroll.pay_emails`). See [pay-emails.md](pay-emails.md).
- `GET`, `PUT`, `DELETE /tax-cards`: when the yearly P9 cards go out, KRA's filing deadline and the reminders
  (AppSetting `payroll.tax_cards`). See [tax-cards.md](tax-cards.md).
- `PUT /general-hr-settings/{id}` with `partial_months`: how the month somebody joins or leaves in is paid
  (`prorate_calendar`, the default, `prorate_working_days` or `no_proration`). Payroll applies it.
- `POST /platform/treasury-rate-sync`: platform owner, applies treasury's approved rates now.

## Seeding

`cmd/seed-payroll` (every deploy, idempotent) seeds the platform formulas from
`payrollengine.KRADefaults()`, the reliefs, the component catalogue (`payrollsettings.PlatformCatalogue`)
and then runs the treasury rate sync. `cmd/seed-defaults` no longer copies reliefs per tenant and
removes tenant relief rows that repeat the platform relief exactly.

## Treasury rate sync

treasury-api owns the platform-wide Kenya statutory rate reference (`statutory_rates`). A rate enters
it when the platform owner creates it or approves a tax advisor proposal, and
`GET /api/v1/s2s/{tenant}/statutory-rates` lists the rates in force. erp-api reads that list on every
deploy and on demand, maps PAYE bands and personal relief, NSSF tiers, SHIF and the Housing Levy onto
the platform formulas, and applies a change only when treasury's set is newer (later effective date)
and different. The change becomes a new current platform version from treasury's date; tenant
versions are never touched. Treasury does not publish SHIF's minimum contribution, so a synced SHIF
version keeps the minimum of the version it replaces (see "SHIF minimum" below).

Treasury publishes no event when a rate is approved, so the sync pulls. The proposed event contract
for treasury is `treasury.statutory_rate.approved` with `{category, code, rate, rate_type,
threshold_min, threshold_max, effective_from, effective_to, proposal_id, verified_at}`; erp-api would
consume it through the shared-events outbox like `treasury.claim.settled` and run the same sync.
