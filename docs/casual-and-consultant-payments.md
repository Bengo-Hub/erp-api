# Casual payments and consultant vouchers

Payments outside the monthly payroll run. Casual workers and consultants with a monthly amount are on the run like
everybody else; this is for one piece of work, and for people without a staff record.

## 1. Casual payments

`GET` and `POST /hrm/payroll/casual-payments`, `PUT` and `DELETE /hrm/payroll/casual-payments/{id}`,
`POST /hrm/payroll/casual-payments/{id}/approve`.

| Step | What happens |
|---|---|
| Entered | status `pending`. Everything can be changed, or the payment deleted |
| Approved | status `approved`. Treasury books the cost, so the person, the work and the amount stay. The payment date, the phone number and the way of paying can still change |
| Paid out | with a bank file, which takes approved payments only ([bank-payment-files.md](bank-payment-files.md)) |

The list takes `search` (name or staff number, and the name, phone number or work of somebody without a staff
record), `payroll_month`, `wage_type`, `project_id`, `settlement_mode`, `status`, `repeat=monthly`, the people filters
of every staff list, `page` and `limit`. `total_issued` adds up everything the filter picks. Somebody without a staff
record belongs to no outlet, so their payments show under every outlet.

### Payments that come back every month

`POST` and `PUT` take `repeat` (`monthly` or blank) and `repeat_until` (`YYYY-MM`, or blank for until somebody stops
it). It is for people without a staff record: employees are paid every month by the payroll itself.

- At the start of a month of the company's time zone an hourly job copies the payment into that month. The copy is
  `pending`, without a payment date, and the people who manage payroll get one e-mail naming what waits for them.
- A copy is changed before it is approved when the amount is different that month.
- For a lasting change the copy itself is set to repeat. It takes over, and the earlier payment stops.
- `repeat` blank stops it, also on a payment that is approved or paid. Copies already made stay.
- A copy that was deleted does not come back. A missed month is not made up for later: only the current month is made.
- The list answers `repeat`, `repeat_until`, `repeat_next` (the month of the next copy) and `repeated_from`.

The fields are kept in `casual_payments.metadata`. The id of a copy follows from the first payment and the month, so
two requests at once cannot make two.

## 2. Consultant vouchers

`GET` and `POST /hrm/payroll/consultant-vouchers`, `GET` and `DELETE /hrm/payroll/consultant-vouchers/{id}`,
`POST .../{id}/approve`, `GET .../{id}/pdf`. The list takes `search` (name, staff number, voucher number or title),
`period`, `project_id`, `status` and the people filters. An approved voucher is in the books and cannot be deleted.

Papers about both are e-mailed from **Payroll, Email Pay Slips** ([pay-emails.md](pay-emails.md)).

## 3. Sources

- [QuickBooks, recurring transactions](https://quickbooks.intuit.com/learn-support/en-uk/help-article/recurring-transactions/create-recurring-transactions-quickbooks-online/L3WoKX2R8_GB_en_GB):
  a "reminder" template is for a payment that comes back and is looked at before it counts, which is what a pending
  copy does. Read on 1 January 2027.
- [Zoho Books, recurring bills](https://www.zoho.com/books/api/v3/recurring-bills): no bills are made for dates that
  have passed. Read on 1 January 2027.
