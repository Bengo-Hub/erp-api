# ERP API Backlog

**Last updated:** 2026-12-31. Built by checking `docs/build-history.md` and `docs/integrations.md` against the code on `main`. Each item names the doc it came from. The budgets, planning, project costing and BI plan (`.claude/plans/budgets-planning-projects-bi-2026-09-27.md`) is complete for ERP; its items are listed under Done. UI gaps live in `erp/erp-ui/docs/backlog.md`.

## Find, Flip, Fix

Before planning or building any item here, research the products people already pay for in this area: how they sell, what they charge and what their customers complain about. Change the angle for our market and turn the top complaints into requirements a test can prove. Record the findings, with sources and dates, in the plan or sprint file. Research that names a client stays in the private docs repo. Persuasive copy and flows need a true fact behind every claim.

## Open

- Calculation preview (`POST /hrm/payroll/calculation-preview`) still runs inside the request. Since the run inputs are batched it costs a few grouped reads plus pure computation, so it fits the 20s write timeout for normal payrolls; move it to the background job too if a tenant with several thousand employees hits the limit. Source: 2026-10-16 review.
- Per-employee writes in a persisted run (payslip upsert, payslip lines, recovery lines, attendance applied) are still one small batch per employee; acceptable now the run is a background job. Source: 2026-10-16 review.

- A consultant gets no P9. Their certificate of the withholding tax comes from iTax; the ERP does not file or fetch it. Source: 2027-01-01, [tax-cards.md](tax-cards.md).
- The P10 lists consultants on sheet B2. Withholding tax does not belong in a PAYE return. Source: 2026-12-31 review.
- `POST /hrm/payroll/email-payslips` and `POST /hrm/payroll/consultant-vouchers/email` stay until the redesigned page is live, then they go. Source: 2026-12-31, [pay-emails.md](pay-emails.md).
- Money, rate, day and hour columns made before 30 December 2026 have no default in the database, only in the Ent schema. A new column of that kind needs `addedMoneyField` or `addedRateField`; give the old ones a default in one calm schema change, and drop the unused table `shift_rotations` with it. Source: 2026-12-30 release.
- Statutory reports leave out a casual worker's or consultant's payslip that carries no statutory line. Decide per report whether it should name them with zero. Source: 2026-12-31 review.
- An attendance deduction that still waits for its review is not named on the payroll preview. Source: 2026-12-31 review.
- There is no step to record that payslips, casual payments, consultant vouchers or advances were paid outside the system. Nothing sets a casual payment to `paid`, and an advance has no paid out state. A bank file therefore only remembers which payments were in an earlier file. Source: 2026-12-31, [bank-payment-files.md](bank-payment-files.md).
- A person without a staff record can only be paid by M-Pesa from a bank file. A bank account needs fields for it on the casual payment. Source: 2026-12-31, [bank-payment-files.md](bank-payment-files.md).
- Bank file layouts for NCBA, Equity, Co-operative, Absa, Standard Chartered, Stanbic, DTB, I&M and Family Bank. None is published. Build one in when a customer brings the layout from the bank. Source: 2026-12-31, [bank-payment-files.md](bank-payment-files.md).

## Data clean-up (needs the database owner)

- Do NOT drop the `public` schema of the production database `bengo_erp`. An earlier note here asked for that, but checked on 2026-12-15: the database has no `erp` schema, the runtime connection sets no `search_path` (pgbouncer), and the live ERP tables are the ones in `public`. I compared all 115 of them with the Ent schema the same day: no retired legacy table remains, so nothing is left to drop.

## Done (2026-10-15 and 2026-10-16)

- Payroll run inputs are loaded once per run (`loadRunInputs`, IN chunks of 1000) instead of seven or more queries per employee; the newest active salary row wins deterministically. Commit `1be3792`.

- Attendance penalties reach payslips after review. `AttendanceDeduction` rows per employee, month and kind are computed from attendance records, the most specific active late, absenteeism and work-hours rules (department, then branch, then tenant-wide) and approved leave: late `fixed` per arrival, `percent_daily` of the daily rate, `per_minute` at the minute rate, `warning` nothing; unexcused absence at the daily rate unless the absenteeism action is not a deduction. The day rate follows the pay by attendance setting since 2026-12-31 ([time-attendance.md](time-attendance.md), section 4). Minutes late are measured in the shift outlet's time zone (else the company's, else Africa/Nairobi). HR approves, waives or reopens rows (`/hrm/payroll/attendance-deductions`, `/compute`, `/review`); the run takes approved amounts off gross before statutory deductions and PAYE, writes negative earning lines and marks the rows applied. Commit `f80e34f`. Source: build history, attendance.
- Payroll runs in the background with live progress. `process-with-formulas` answers 202 with a `PayrollRunJob`; one active run per tenant across pods (unique `(tenant_id, active_lock)`, 409 `run_in_progress`); progress at most once a second plus a 15s heartbeat; `GET /hrm/payroll/runs`, `/runs/{id}`, `/runs/{id}/events` (Server-Sent Events in 15s windows inside the router and write timeouts); `task_status?task_id=` reports the real run. Runs stop with the server and are recorded as interrupted, and a sweeper on every pod marks stale runs. Commit `0a6350d`. This replaces the planned WebSocket. Source: erp-ui backlog.

## Done (plan budgets-planning-projects-bi-2026-09-27)

### Analytics and reports

- `GET /reports/hrm-analytics`, all grouped in SQL: headcount by department, gender and employment type; new hires; exits and turnover (from `Employee.terminated_at`, set on terminate and cleared on reinstate); contracts expiring in 30, 60 and 90 days; 12-month payroll trend; payroll by department; overtime (attendance and timesheets reported apart); leave liability. Commits `f24a522`, `b8fedb5`.
- `HeadcountSummary` grouped in SQL; statutory reports load only the employees on the month's payslips (chunked IN) instead of every employee ever. Commits `f24a522`, `a7f0c80`.
- `GET /hrm/attendance/timesheets/project-hours`: approved and submitted timesheet hours per project, grouped, read by projects-api for utilisation. Commit `786ef39`.
- `GET /hrm/payroll/labour-cost?month=YYYY-MM`: a payroll month's gross pay by project, split with the same allocation rules (`costAllocations`) the payroll event posts to treasury, so the figures match project costs there. Commit `bb49507`.

### Payroll and cost dimensions

- `erp.payroll.processed` carries the real cost centre and `allocations[]` per employee from `EmployeeProjectAllocation` (fixed first, then percent, capped; the rest on the department cost centre). Commit `0f794f2`.
- `Department.cost_center_id`, editable through the API and the erp-ui department form. Commit `0f794f2`.
- `erp.expense_claim.created|updated|deleted` (one claim payload for every claim event) so treasury tracks claim commitments. Commit `da7c1f0`.
- Claim approval runs treasury's `POST /s2s/{tenant}/budgets/claim-check`. A stop answers 409 `over_budget`; holders of `approvals.decide` can approve with the override. Commit `b8fedb5`.

### Platform

- Projects lookup client sends `X-Tenant-ID`; the fallback is a bounded `SELECT DISTINCT ... LIMIT`. Commit `0f794f2`.

## HR and workforce (December 2026)

Source: [cash control and commerce backlog](https://github.com/Bengo-Hub/codevertex-private-docs/blob/main/shared-docs-internal/backlog/2026-12-cash-control-commerce-backlog.md) (private), raised from a client proposal in December 2026. Item numbers (C1, C2 ...) match that doc.

- [x] E-mails about pay (2026-12-31): payslips, final payslips, vouchers, payment advices and a leaver's documents go out after the approval or by hand, with a history, wording per employment type and settings per company. A payslip keeps its number. See [pay-emails.md](pay-emails.md).
- [x] Bank payment files (2026-12-31): one file per bank for salaries, casual work, consultant vouchers and advances, with templates a company can change. KCB and the M-PESA portal are built in. The bank and branch code of an employee's account are saved now. See [bank-payment-files.md](bank-payment-files.md).
- [x] C16 (2026-12-29): exits with clearance list, final pay on the last payslip and certificate of service; grievances; staffing plan; succession; checklists a company can change. The default staff role no longer opens other people's payslips and private records. See [people-lifecycle.md](people-lifecycle.md).
- [x] C16 (2026-12-29): the yearly cost of the staffing plan is shown against the salary budget in treasury (C15). The figure appears once treasury-api `de6bed5d` is deployed; until then the tile says it cannot be read.
- [x] C16 (2026-12-29): assets a person holds (inventory-api owns them) on the employee page, the exit page, for whoever signs off a clearance point and on My Dashboard.
- [x] C16 (2026-12-29): a staff rider in logistics is suspended when the employee has left and comes back with them; a leaver's till PIN in POS stops working.
- [x] Approver signatures (2026-12-14): every approval keeps a fixed private copy of the approver's auth-api signature (key and version in the record's metadata) and payslip and consultant voucher PDFs print it on the "Approved By" line. See architecture.md section 5b.
- [x] C35: `internal/modules/seatreport` reports each tenant's active employee count (not terminated, not deleted; 0 once everyone has left) to subscriptions-api `POST /api/v1/s2s/usage/seats` every 6 hours on one replica (`ClaimPeriod`). Subscriptions bills the employees above the plan's `max_employees` at `overage_employee_price_per_month` and never refuses. ERP owns the count.
