# E-mails about pay

Payslips, final payslips, consultant vouchers, advices of casual payments and the documents of somebody
who left go to the person by e-mail. Every e-mail is a row in `pay_emails` that waits for its time and
keeps what became of it. Code: `internal/modules/payemails`, routes in `internal/http/handlers/pay_emails.go`,
attachments in `pay_email_files.go`.

## 1. What is sent, and when

| Kind | Attachment | Ready when |
| --- | --- | --- |
| `payslip` | payslip | the payroll is approved |
| `final_payslip` | the payslip that carries a leaver's final pay | the same |
| `consultant_voucher` | payment voucher | the voucher is approved |
| `casual_payment` | payment advice: work, calculation, amount, way of paying | the payment is approved |
| `exit_documents` | certificate of service and, once the final pay is approved, the final payslip and the P9 of the year | the exit is closed |
| `tax_card` | the P9 of a year | the card is complete, see [tax-cards.md](tax-cards.md) |
| `tax_reminder` | the P9 again | the same, until the person has filed |

The two tax e-mails belong to a year: their `payment_period` is `2026`, a month's list and `send-now` leave them
out, and they are sent from the P9 page (`/hrm/payroll/tax-cards/send`).

An approval schedules the e-mails by itself, two hours later by default. Three things make them go sooner
or not at all:

- Finance approves the payout in treasury (`treasury.approval.decided`, `object_ref` `PAYROLL-<batch>`):
  the waiting payslips of that payroll go at once.
- Somebody presses send or "send now".
- The payroll is taken back, the payslip is deleted or the exit is reopened before the time has come: the
  e-mail is cancelled with the reason.

One person gets one payslip e-mail per month. A payslip that is made again for the same month does not go
out a second time by itself; somebody can send it again on purpose. The company's advisory lock keeps two
people who press send at the same time from sending twice.

Without an address the row says `skipped` with the reason, so HR sees who still needs one. The address is
the one on the staff record, else the private one on the contact page, else the login's. Somebody without
a staff record has it on the casual payment (`metadata.worker_email`).

## 2. What becomes of an e-mail

`scheduled` → `sending` (handed to notifications-api) → `sent`, `failed`, `skipped` or `bounced`, as reported on
`notifications.delivery.status`. `cancelled` and `handed_over` are set by a person: handed over means the paper
was given another way, so it does not go out by itself any more.

The sender runs on every pod once a minute and right after a click. A row is taken with `FOR UPDATE SKIP
LOCKED` and a ten minute lease. A file that cannot be made is tried five times with growing pauses. A
missing fact, such as the start date for a certificate, fails at once with the text HR needs. An e-mail
nobody reported on within 24 hours is shown as failed and never sent again by itself, because it may
have arrived. Files over 650 KB are refused: the event has to fit into NATS.

## 3. Settings: `/hrm/payroll-settings/pay-emails`

AppSetting `payroll.pay_emails`, inherited like the other pay rules: built in, platform (`?scope=platform`),
company. `GET`, `PUT` and `DELETE`.

- `automatic`, `delay_minutes` (0 to 10,080), `kinds`, `on_finance_approval`.
- `show_amount`: off by default. The amount is in the attachment, not in the text people see on a locked phone.
- `sign_name`, `sign_role`: blank signs as "The HR team" of the company.
- One subject and message per situation: `regular`, `casual`, `intern`, `final_pay`, `consultant`, `casual_work`,
  `exit_papers`. Placeholders: `{{first_name}}`, `{{month}}`, `{{company}}`, `{{amount}}`, `{{last_day}}`, `{{work}}`.

The look of the letter (logo, colours, facts, list of files) belongs to notifications-api, template `erp/letter`.

## 4. Routes under `/api/v1/hrm/payroll/pay-emails`

Reading needs `hrm.payroll.view`, everything else `hrm.payroll.manage`.

| Route | What it does |
| --- | --- |
| `GET /recipients?payment_period=YYYY-MM[&kind=]` | everybody paid in the month with the last e-mail; the people filters apply |
| `POST /` `{items: [{kind, id}], subject?, message?, send_at?, again?}` | schedules; answers `{scheduled, left: [{kind, id, name, reason}]}` |
| `GET /?payment_period, kind, status, trigger, from, to, search, page, limit` | the history, with `counts` per status |
| `POST /preview` `{kind, id?, employment_type?, subject?, message?}` | how the letter reads, without sending |
| `POST /send-now` `{payment_period}` | lets everything that waits for the month go |
| `POST /handed-over` `{items}` | marks papers as given another way |
| `PUT /address` `{kind, id, email}` | keeps the person's address |
| `POST /{id}/cancel`, `POST /{id}/resend` | stops a waiting e-mail, sends an earlier one again |

`POST /hrm/payroll/email-payslips` and `POST /hrm/payroll/consultant-vouchers/email` are the older routes. They use
the same service and go away once no screen calls them.

## 5. Sources

- [Zoho Payroll, send pay slips](https://www.zoho.com/in/payroll/kb/pay-runs/send-pay-slip.html) and
  [QuickBooks, payslip notifications](https://quickbooks.intuit.com/learn-support/en-uk/help-articles/sending-payslip-notifications-in-quickbooks-online-advanced/00/253280):
  sending after the approval, a log per person.
- [Xero users asking for automatic payslip e-mails](https://productideas.xero.com/forums/967118/suggestions/47181197).
- [AccountingWEB on payslips and data protection](https://www.accountingweb.co.uk/any-answers/gdpr-payslips): why the amount
  stays out of the text by default.
