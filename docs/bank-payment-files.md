# Bank payment files

A company pays many people at once by uploading a file on its bank's website. Each bank wants its own
file. ERP writes that file from the payments that are approved and not paid yet.

- `internal/modules/bankfile` writes the file. It knows templates and payments, and nothing about
  employees or payroll, so another service can use it.
- `internal/modules/bankpay` finds who is paid, says who is left out and why, and records the download.
- `internal/http/handlers/bank_files.go` has the routes. Every route needs `hrm.payroll.manage`.
- The page is **Payroll, Bank Payment Files** in erp-ui. The payroll run, casual payments and
  consultant vouchers have a **Bank File** button that opens it with the month filled in.

## Templates

A template holds a name, the bank, the kind of file (text with tabs, CSV or Excel), the file ending,
the line ends, a title row, a heading row, what a line paid by M-Pesa shows as bank, branch and code,
and the columns in order. A column has a heading and what it shows: a field of the payment, the same
text on every line, or nothing. A column can be required, in capital letters, digits only, without
cents, cut to a length, and dates and phone numbers can be written in several ways. An account, a code
or an amount is never cut.

Templates are inherited. The built-in ones are in `bankfile.BuiltIn()`. The platform owner can change
them for everybody (`?scope=platform`), and a company can change them for itself. A company keeps only
the fields it changed, so the rest keeps following the platform. A reset goes back. A company can also
add its own template, blank or as a copy. All of it is one `app_settings` row per company, key
`payroll.bank_templates`.

### What is built in, and where the layout comes from

A bank is built in only when its layout is known from a real or a published source.

| Template | File | Source |
|---|---|---|
| KCB salaries | Text with tabs, `.txt`, Windows line ends, title and heading row | The salary sheet KCB customers fill in, seen in December 2026. The portal takes it saved as tab delimited text |
| M-PESA bulk payment | Excel, three columns to copy into Safaricom's own template | [Kwara help: bulk payments on the M-PESA portal](https://getkwara.freshdesk.com/support/solutions/articles/103000287166-how-to-make-bulk-payments-on-the-mpesa-portal). Safaricom's Excel template makes the XML file for the portal, with at most 20,000 records |

The KCB file has eight columns: Debit/From Account, Your Branch BIC/SORT Code, Beneficiary Name, Bank,
Branch, BIC/SORT Code (Mpesa 99999), Account No./ Phone Number, Net Pay/Amount. A line paid by M-Pesa
has the word Mpesa as bank and branch, 99999 as code and the phone number as 254 and nine digits. The
same template pays salaries and casual work.

An approved casual payment keeps its amount and its person, because treasury has booked them. Until it is paid,
`PUT /hrm/payroll/casual-payments/{id}` still takes another payment date, phone number and way of paying, so a wrong
number never has to be paid by hand.

These banks publish no layout, so they are not built in. The company asks its bank for the layout and
makes its own template (read in December 2026):

| Bank | What the bank says |
|---|---|
| NCBA | [Internet banking manual](https://ncbagroup.com/wp-content/uploads/sites/2/securepdfs/2025/02/NCBA-Internet-Banking-User-Manual.pdf), section g: the bank shares its file formats with the customer |
| Equity | [Bulk payments](https://equitygroupholdings.com/ke/pay-send-money/corporate-institutional-banking/payment-services/bulk-payroll-supplier-payments/): agreed when the service is set up |
| Standard Chartered | [ISO 20022 guide 2026](https://www.sc.com/en/uploads/sites/66/content/docs/ISO-20022-CBPR-Web-Payment-User-Guide-2026.pdf), section 9.1: ask the relationship manager |
| Co-operative, Absa, Stanbic, DTB, I&M, Family Bank | No published layout found |

To build in another bank: add it to `BuiltIn()`, name its source in the table above and add a test that
compares the file byte for byte.

## Who is paid

| Source | Payments of the month | Paid to |
|---|---|---|
| Salaries | Finished payslips | The way in the salary details: main bank account or payout phone |
| Casual work | Casual payments, by payroll month, else payment date, work date or the day they were added | The way on the payment, else the one of the employee. A refund goes to the employee who paid the worker. A person without a staff record is paid by M-Pesa to the phone number on the payment |
| Consultants | Consultant vouchers | The way in the salary details |
| Advances | Salary advances issued in the month | The way in the salary details |

Only approved payments that are not paid go into the file. Everybody else is listed with the reason,
and where it can be fixed the list links to the place:

- not approved, already paid, nothing to pay, or in an earlier file
- paid in cash, by cheque or another way
- no bank account, or several and none marked as primary
- no M-Pesa number, or not a Kenyan mobile number
- no bank code or branch code, or the two do not fit together
- paid to a bank account without a staff record
- another currency than the company's, or a kind of payment this file cannot carry
- a refund that does not say who gets it, or that was paid from an advance

The page shows the first lines, the total of the file, the total left out and both together. The two
add up to everything due, so the total of a payroll file can be compared with the run. The page warns
when two people share an account or a phone, when payments were also sent to Treasury, and when somebody's bank
details changed after the payslip was approved.

## Paying account and bank codes

- The paying account comes from the company's bank accounts in Treasury, or it is typed. The last one
  used is kept per template (`app_settings` key `payroll.bank_payers`). An account from Treasury is
  kept by its id only.
- A Kenyan sort code has two digits for the bank and three for the branch. The bank code comes from the
  list of banks Treasury offers. An older account without a bank code gets it from the exact name of
  the bank. There is no reliable public list of branch codes, so HR types the branch code on the
  employee's bank account.

## Safety

- The download refuses when the total is not the one on the screen, when the paying account is not
  complete and when there is nobody to pay.
- A payment that was in a file stays out of the next one until the user asks for it again. This is
  recorded in `idempotency_keys` under the scope `payroll.bank_file`.
- Each payslip gets an entry in its history, and the log says who downloaded which file. Account
  numbers are not logged.
- Nothing is marked as paid. Only the bank knows whether the money went out.
- Accounts and codes stay text, so leading zeros stay. A tab or line break in a name becomes a space.
  CSV and Excel files hold no formulas. Text and CSV are UTF-8 without a byte order mark.
- Downloads have the same limit per minute as other payment requests
  (`cfg.RateLimit.PaymentRequestsPerMinute`).

## Endpoints (under `/api/v1`)

- `GET /hrm/bank-files/accounts`: accounts to pay from and the last one used per template.
- `PUT /hrm/bank-files/accounts` (`account_id`, or `name`, `bank` and `account`, with `sort_code`): saves what was typed
  in Treasury, which owns the company's accounts. An account Treasury knows, by its id or its number, only gets its
  clearing codes; its name and number change in Treasury. A new number is added there. Templates that kept their own
  copy of that account then point to the one in Treasury.
- `POST /hrm/bank-files/preview`: first lines, totals, who is left out and warnings. Takes the usual
  payroll filters `outlet_id`, `department_id` and `employment_type`.
- `POST /hrm/bank-files/download`: the file. `total` must be the one of the preview.
- `GET`, `POST /hrm/bank-files/templates`: list, or add one (`name`, and `from` to copy one).
- `GET`, `PUT`, `DELETE /hrm/bank-files/templates/{key}`: read, change, or go back to the default. `DELETE`
  removes a template the company added.
- `POST /hrm/bank-files/sample`: two made-up people in a template that is being edited.
