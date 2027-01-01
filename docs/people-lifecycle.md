# Leaving staff, grievances, staffing plan and succession

Written 2026-12-28 for backlog item C16. Code: `internal/modules/exits`, `finalpay`, `checklists`,
`grievances`, `workforce`, and the payroll part in `payroll/exit_pay.go`. Screens: erp-ui under
Employees, HR Settings, Payroll Settings and My Dashboard.

## 1. Who may see what

The default `staff` role opens nobody's records. A signed-in person reads their own records without any
permission: `handlers/own_records.go` decides it for every list (`recordsOf`) and every single record
(`mayOpenRecordOf`). Somebody else's record answers 404.

| Permission | Opens |
|---|---|
| `hrm.employee.view` | the staff list and the working details of each person |
| `hrm.employee.view_private` | bank accounts, next of kin, education, earlier jobs, discipline, documents, contracts. `hrm.employee.manage` opens them too |
| `hrm.payroll.view` | everybody's payslips and pay |
| `hrm.exit.view`, `hrm.exit.manage` | exits |
| `hrm.grievance.view`, `hrm.grievance.manage` | grievances |
| `hrm.headcount.view`, `hrm.headcount.manage` | the staffing plan |
| `hrm.succession.view`, `hrm.succession.manage` | successors of key jobs |

Staff see their own payslips once the month is approved, never a draft, and their own P9 card once the year
is complete ([tax-cards.md](tax-cards.md)). Everybody may look
up a colleague to pick them in a form (`GET /hrm/employees/lookup`): without `hrm.employee.view` the answer
holds the name only.

## 2. Exits

An exit goes `requested` (a resignation HR has not answered), `open`, then `closed` or `cancelled`. A person
has at most one running exit. erp-ui has no "mark as exited" button any more: an exit is the way out, so the
last month is paid. The `terminated` field of `PUT /hrm/employees/{id}` stays for imports and corrections.

1. HR opens the exit, or the person resigns under My Dashboard and HR accepts it with the last working day.
2. The clearance list is copied from the company's exit checklist. Each point has a responsible person, who
   signs it off from their own dashboard. A charge for something not returned becomes a normal loss and
   damage record (needs `hrm.payroll.manage`). It is approved by the person who raises it, so payroll takes
   it off the next pay. A charge on one's own exit waits for somebody else's approval.
3. HR checks and confirms the final pay (section 3).
4. The person stays on staff until the last working day has passed. An hourly job then marks them as left and
   closes the exit. Other services learn it from `erp.employee.upserted` with `terminated` and
   `exit_changed`: POS closes staff credit and the till PIN, logistics suspends a staff rider, and auth-api
   ends the person's membership of the company and signs them out. A login that belongs to no other company
   is closed (`auth.user.deactivated`), which every service that keeps logins follows. The last active
   administrator of a company keeps the login, and HR has to name another one first.
5. The certificate of service prints from the document template `letter:certificate_of_service`. It carries
   only what section 51 of the Employment Act lists and says nothing on conduct or on why the person left.
   The Act asks for the employer's name and address, the nature of the work, the place of work and both
   dates, so the certificate is refused with a clear message while the start date, the job title or the
   company's address is missing. It is signed by the staff member who prints it, else by whoever opened the
   exit, with the job title and the signature from their account; with neither, the lines stay blank to be
   signed by hand.
6. Closing the exit schedules an e-mail with the certificate and the final payslip to the address HR keeps for
   the person. When a fact for the certificate is missing the e-mail fails with that message, and HR sends it
   again once the fact is there. See [pay-emails.md](pay-emails.md).

Reinstating a person clears the exit, brings back the contract that the exit ended and opens the login again.
The till PIN is set anew in POS.

The exit page lists the company assets still in the person's name, read live from inventory's asset register
(`GET /hrm/employees/{id}/assets`, own things under `/hrm/employees/me/assets`). HR sees them, the person sees
their own, and whoever has an open clearance point sees those of that leaver. What an asset is worth shows
only with `hrm.exit.manage`, as the start of a charge. An asset comes back through a transfer in Inventory.

| Method and path under `/hrm/exits` | Permission |
|---|---|
| `GET /`, `GET /summary`, `GET /{id}` | hrm.exit.view |
| `POST /`, `PUT /{id}`, `POST /{id}/accept`, `/cancel`, `/close`, `PUT /{id}/interview` | hrm.exit.manage |
| `POST /{id}/clearances`, `PUT` and `DELETE /clearances/{id}` | hrm.exit.manage |
| `POST /clearances/{id}/charge` | hrm.exit.manage and hrm.payroll.manage |
| `GET /{id}/final-pay`, `POST /{id}/final-pay/preview`, `/confirm`, `/reopen` | hrm.exit.manage and hrm.payroll.view |
| `GET /{id}/certificate` | hrm.exit.view |
| `GET`, `POST`, `DELETE /me` | own exit: read, resign, withdraw |
| `GET /my-clearances`, `PUT /my-clearances/{id}` | points the signed-in person has to sign off |

## 3. Final pay

`finalpay.Propose` works out the lines, HR changes, adds or removes them and confirms. The payroll run of the
last month pays them.

| Line | Rule |
|---|---|
| Salary of the last month | by the general HR setting `partial_months`: calendar days (default), working days or the full month. The same rule pays people who join during a month |
| Unused leave | days left at the last working day, of paid leave types that carry over, at monthly pay divided by 26 |
| Pay instead of notice | when the employer ends the job without the full notice |
| Notice owed by the person | proposed only on request, because an employer may waive it |
| Severance | redundancy only, 15 days for each completed year |
| Service pay | only for people outside the NSSF and any pension scheme |

- Terminal dues count for PAYE only. NSSF, SHIF and the housing levy stay on pay for work.
- PAYE on lump sums follows KRA's method (`payrollengine/lump_sum.go`): severance and service pay are spread
  back over the years worked, at most five, at the bands of those years. HR can override the tax with a reason.
- Once the final pay is confirmed, the last payslip recovers every open loan, advance, loss and staff purchase
  in full, inside the two thirds limit. The rest stays visible as a debt.
- An open exit stops pay after the last working day. Nobody is paid before the day they joined.
- The P10 file lists lump sums on their own sheet.

The rates (days for each year, working days in a month, notice days) are the inherited setting
`payroll.final_pay`, `GET`, `PUT`, `DELETE /hrm/payroll-settings/final-pay`.

## 4. Checklists

`GET`, `PUT`, `DELETE /hrm/checklists/onboarding` and `/hrm/checklists/exit`. The platform row is the default for
every company; a company gets a row of its own only when it changes something. Running onboardings and exits
keep the points they started with.

## 5. Grievances

- Any member of staff raises one under My Dashboard, with their name or anonymously. An anonymous grievance
  stores nobody's identity, neither in the record nor in its log, so its author cannot follow it.
- The person it is about never sees it, also not with the HR permissions. The raiser and the handler see
  their own. Everybody else needs `hrm.grievance.view`.
- The answer is due within the inherited setting (14 days). The list marks late ones.
- An appeal takes the case away from the first handler. HR can turn a case into a disciplinary record.
- Kinds and days: `GET`, `PUT`, `DELETE /hrm/grievances/settings`.

## 6. Staffing plan and succession

- A line of the plan says how many people a job may have in a year, by department, outlet and employment type,
  with a monthly cost and a start month. Who fills it is counted from the staff records at every read.
- A line is draft, approved or frozen. Changing an approved line makes it draft again. A frozen line hires
  nobody and costs only the people already in it.
- Jobs with people that no line covers are listed as unplanned.
- `GET /hrm/headcount/budget?year=` returns the salary budget of the year, which lives in treasury (approved
  operating budgets, on the accounts payroll is booked to). The page shows it next to the yearly cost of the plan.
  `0` means that no budget is approved. It is a request of its own, so the plan never waits for treasury.
- Succession keeps the key jobs, the risk that the holder leaves and the candidates with their readiness. It has
  its own permission, because candidates are not told.

## 7. Tables

`employee_exits`, `exit_clearances`, `grievances`, `headcount_positions`, `succession_plans`
(migration `20261228180000`). Staff assets have no table here: inventory-api owns them.
