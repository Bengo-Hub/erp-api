# erp-api Architecture

> Go 1.26 service, matching `inventory-api`, `pos-api`, `ordering-backend` and `treasury-api`.
> Module path `github.com/Bengo-Hub/erp-api`. Every statement here was checked against the code on `main`.

---

## 1. What erp-api is

`erp-api` is the **HR and internal-ops service**. Money, stock, CRM, orders and POS live in other services:

| Domain | Owner |
|---|---|
| products, stock, vendors, procurement, manufacturing, asset register | `inventory-api` |
| finance, payments, tax, budgets, reconciliation, depreciation | `treasury-api` |
| CRM (contacts, leads, pipeline, campaigns) | `marketflow` |
| cart and orders | `ordering-backend` |
| POS | `pos-api` |
| notifications (templates, providers, delivery) | `notifications-api` |
| identity, tenants, outlets, global RBAC, branding | `auth-api` (SSO) |

`erp-api` owns: **HRM** (employees, payroll, payroll settings, leave, attendance, appraisals,
performance, recruitment, training), **approvals**, **business config**, a task tracker and FX rates.

---

## 2. Stack

| Concern | Choice |
|---|---|
| Language | Go 1.26 |
| ORM and schema | Ent (`entgo.io/ent`), schema as code in `internal/ent/schema` |
| Migrations | Atlas versioned SQL in `internal/ent/migrate/migrations`, applied by `cmd/migrate` |
| Database | PostgreSQL, schema `public` (the connection sets no `search_path`, see `internal/config/config.go`) |
| Auth | `shared-auth-client` (JWKS RS256, claims, middleware) |
| HTTP middleware | `httpware` (CORS, request id, logging, recovery) |
| Events | `shared-events` (`OutboxPoller` over NATS JetStream) |
| Cache | `cache` (cache-aside over Redis) |
| Service to service | `shared-service-client` (retry, circuit breaker, tracing) |
| Pagination | `pagination` (`data/total/limit/page/hasMore` envelope) |
| Rate limiting | `shared-ratelimit` |
| Config | `kelseyhightower/envconfig`, see `internal/config/config.go` |
| Logging | `go.uber.org/zap` |

---

## 3. Repository layout

```
cmd/
  server/                   HTTP server entrypoint
  migrate/                  Atlas migration runner (the server never auto-migrates in prod)
  seed/                     RBAC permissions and system roles (idempotent)
  seed-payroll/             global statutory rate set under the system tenant
  seed-defaults/            per-tenant HR reference data (idempotent)
  seed-contracts/           back-fill contracts for employees that have none
  sync-employees/           staff backfill from auth-api members, non-staff review, single-outlet linking
  backfill-tenant-defaults/ bootstrap one tenant that missed the seeders
internal/
  config/                   envconfig structs
  ent/                      generated Ent code; schema/ is authored
  http/                     handlers, middleware, router, swagger docs
  modules/                  one package per bounded context
  platform/                 auth, cache, database, events, lookups, media, subscriptions, treasury
  services/usersync/        just-in-time tenant, outlet and user sync from auth-api
  shared/logger/
scripts/entrypoint.sh       container start: migrate, seed, then serve
```

### Modules

| Package | Responsibility |
|---|---|
| `employees` | employee, salary, HR details, contracts, contacts, next of kin, documents, bank accounts |
| `payroll` (+ `payrollengine`) | payslips, earnings, deductions, loans, advances, expense and per diem claims, attendance deductions, background runs, reports; the statutory calculation engine |
| `payrollsettings` | effective-dated formulas, reliefs, components, HR settings |
| `leave` | leave types, days per year, requests, balances, daily job. See [leave.md](leave.md) |
| `attendance` | shifts, records, rules, rosters, timesheets, ESS settings, clock-in stations, the month sheet, layered settings. See [time-attendance.md](time-attendance.md) |
| `staffsync` | brings a company's outlets and staff logins from auth-api into the ERP: by button and once when the company first gets ERP |
| `appraisals`, `performance`, `recruitment`, `training` | people management |
| `approvals` | typed, tenant-scoped approval engine wired into leave, appraisals, payroll runs, attendance regularisations and overtime; keeps the approver's signature at sign-off (section 5b) |
| `business`, `orgsettings`, `defaults` | company settings, document sequences, per-tenant defaults |
| `fx` | exchange rates and the scheduled fetch |
| `reports` | P9, P10A, SHIF, NHIF, NSSF, NITA, withholding tax, bank schedule, variance, HR analytics |
| `tasks` | internal task tracker with comments and logs |
| `rbac` | service roles and permissions, `GET /auth/me` |
| `backup`, `consumers`, `contracts`, `staffpurchase`, `docs` | backups, NATS consumers, contract lifecycle, staff purchase, document helpers (PDF, XLSX, CSV and the HTML to Word writer) |
| `doctemplates`, `inherited` | the inherited officer pay policy, contract and legal templates, share-link defaults and document share links; the shared inherit and customise helpers (`inherited.Spec` for a typed setting) |
| `exits`, `finalpay`, `checklists` | people who leave: resignation, clearance list, final pay, certificate of service; the onboarding and exit checklists. See [people-lifecycle.md](people-lifecycle.md) |
| `grievances`, `workforce` | grievances with their privacy rules; the staffing plan of a year and successors of key jobs. Same doc |

---

## 4. Request lifecycle

1. `httpware` middleware (request id, logging, recovery, CORS).
2. `shared-auth-client` validates the RS256 JWT against auth-api's JWKS and builds the claims.
3. Tenant and outlet context: the tenant comes from the claims; a platform owner may override it with
   `?tenantId=`; the outlet comes from `X-Outlet-ID`. Tenant and outlet shadows are synced from
   auth-api on demand (`services/usersync`).
4. RBAC: handlers check fine-grained permission codes. `GET /api/v1/auth/me` returns the service
   roles and permissions for the UI to gate on. A person's own records need no code
   (`handlers/own_records.go`), and the default `staff` role holds none that opens other people's.
5. Subscription gating: plan-gated features ask subscriptions-api for the tenant's entitlements
   (cached, fails open) and answer `403 feature_not_available` when the plan lacks them (see
   `integrations.md`).

Every tenant-scoped table carries `tenant_id` with composite indexes, and handlers filter by the
claims' tenant.

### Eventing

Domain code writes a row to `outbox_events` inside the same transaction as the change. The
`shared-events` `OutboxPoller` publishes pending rows to NATS JetStream and retries up to
`EVENTS_MAX_ATTEMPTS`. Consumers (`internal/modules/consumers`) subscribe to `auth.tenant.*`,
`auth.outlet.*` and `auth.user.created|updated|deleted`. Published subjects include `erp.payroll.processed`,
`erp.email.requested`, `erp.notification.requested` and the expense claim events; see `integrations.md`.

### Background jobs

Goroutines started by the server: leave accrual (`LEAVE_ACCRUAL_INTERVAL`), FX rate fetch
(`FX_FETCH_INTERVAL`), scheduled database backup (`BACKUP_SCHEDULE_*`), the hourly close of exits
whose last working day has passed, the outbox poller, the NATS consumers and background payroll runs (`PayrollRunJob`, one active run per tenant, progress over
Server-Sent Events, stale runs swept on every pod).

### Component diagram

```mermaid
flowchart TB
  Client[erp-ui / ESS] -->|JWT| R[httpware router /api/v1]
  subgraph erp-api
    R --> MW[auth + tenant + subscription middleware]
    MW --> H[handlers]
    H --> M[modules]
    M --> ENT[(Ent ORM)]
    M --> OB[(outbox_events)]
    ENT --> PG[(PostgreSQL schema public)]
    OB --> PG
    OP[OutboxPoller] --> OB
    CN[NATS consumers]
    CR[jobs: FX fetch, leave accrual, backup]
  end
  OP -->|publish| NATS[(NATS JetStream)]
  CN -->|subscribe| NATS
  H -->|S2S| AUTH[auth-api]
  H -->|S2S| TREAS[treasury-api]
  AUTH -->|JWKS| MW
```

---

## 5. Payroll calculation engine

`internal/modules/payroll/payrollengine` is the single source of truth for Kenyan statutory payroll.
It is data driven through effective-dated formulas, with national defaults in `KRADefaults()` that
`cmd/seed-payroll` writes under the system tenant (`PAYROLL_SYSTEM_TENANT_ID`). Formulas, reliefs and
the earnings, deductions and benefits catalogue are platform rows every tenant inherits; a tenant
customises only the item it needs, and one resolver in `payrollsettings` serves the settings screens,
the engine, payslips and reports (see [payroll-settings.md](payroll-settings.md)). Approved statutory
rate changes from treasury are applied to the platform rows only. A golden-master test pins the result
(gross 100,000 gives net 71,617.65).

Covered: progressive PAYE with personal relief, tiered NSSF, SHIF (and NHIF for periods before the
cutover), Housing Levy, employee recoverables (loans, advances, losses, non-cash benefits) and
deduction phasing before tax, after tax, after PAYE and final. Money uses decimals, never floats.

**Payroll to money.** On finalisation the ERP publishes `erp.payroll.processed` (treasury posts the
journal) and calls treasury's `POST /api/v1/s2s/{tenant}/payouts/disburse` for net pay. Disbursement
is synchronous: payslips are marked published when that call succeeds. The ERP never posts ledgers or
moves cash.

---

## 5a. Contracts, legal templates, officer pay and share links (2026-12-02)

**Inheritance model.** These settings follow the same rule as the payroll catalogue. The platform
tenant (`PAYROLL_SYSTEM_TENANT_ID`) holds the default as an `AppSetting` row; until that row exists a
code default stands in, so every company works from day one. A company row holds only the fields or
templates it changes (copy on write), the effective value is the platform default overlaid by the
company row, and Reset deletes the company row. The layering of a typed setting is the shared package
`httpware/settings`; `inherited.Spec` puts it on the `app_settings` table and maps the platform tenant
to the platform's row. A setting that is a map of overrides (the document templates) uses
`inherited.Load`, `Save` and `Delete`. `internal/modules/doctemplates` holds the settings.

| AppSetting key | Shape | Default |
|---|---|---|
| `officer_remuneration` | `{salary_enabled, dividends_enabled, bonuses_enabled, dividend_timing, reserve_months, bonus_rule, salary_note, follow_attendance, follow_leave}`; a company row stores only changed fields | all three on, `financial_year_end`, 3 months, `board_discretion`, outside attendance and yearly leave days |
| `document_templates` | map of template key to `{title, body_html, updated_by, updated_at}` | the built-in templates in code |
| `document_sharing` | `{default_expiry_days}` | 30 |

`dividend_timing` is `financial_year_end` or `interim_and_final`; `reserve_months` is 0 to 36; at least
one of salary, dividends and bonuses must stay on. `follow_attendance` and `follow_leave` put directors and
shareholders under the staff rules; `works_as_staff` on one employee does it for that person
(`docs/time-attendance.md`, section 5).

**Document and staff numbers** come from one place, `internal/modules/docs/sequence`. `GET /business/sequences`
lists every kind of number with its format and the number that comes next (`next`), and `PUT` changes a format. A
company uses the standard format until it changes it. Numbers that start again every year, month or day do so at
midnight of the company's time zone, and only when the date in them changes as often, so no number comes twice.

Every new employee, also one copied from a login, takes the next staff number. `GET /hrm/employees/next-number` shows
it before. HR may type another one; two people on staff cannot have the same, and the numbering skips a typed one.
When a staff number changes, a welfare or SACCO number that was the same changes with it. `POST
/hrm/employees/renumber` numbers everybody again from one, in the order they were added, and leaves out numbers of
removed records.

**Staff logins.** One person has one record, whoever makes it first. When auth-api reports a new staff login,
`employees.ProjectAuthMember` looks at the staff list before it adds anybody: the login joins the one record with its
e-mail address that has no login yet, and when only the name is the same nothing is made and HR decides. `GET
/hrm/employees/logins` lists the staff logins with the record each belongs to, or the person it probably belongs to.
`PUT /hrm/employees/{id}/login` with `{user_id}` gives a login to a person, `null` takes it off, and the till gets the
staff number through `erp.employee.upserted`. `POST /hrm/employees/sync-staff` with `{user_ids}` adds the chosen
logins as new people, also when the name exists already or HR removed them before. A purchase at the till by somebody
whose login waits goes to the pay of the one person with that name.

**Officer pay.** The director, shareholder and director_shareholder remuneration clause is composed
from the enabled components: a salary paragraph (the amount from the contract's `metadata.salary`,
else the payroll record or Board resolution; subject to PAYE; for a shareholder only with an executive
role), a dividends paragraph (declared at the timing above only out of distributable profits after
all expenses, liabilities, taxes including Corporate Income Tax and the reserve, in proportion to
shareholding under the Companies Act, 2015) and a bonuses paragraph (Board discretion by documented
resolution, the officer does not vote, no carry-over). With salary off the clause states that no
salary, wage or directors' fee is payable unless the Board resolves otherwise. Shareholders earn no
sales commission. Staff types keep their own clauses. The policy replaced the short-lived
`company_settings.officer_remuneration_policy` column, which `cmd/migrate` now drops.

**Templates.** Keys are `contract:<employment type>` (director, shareholder, director_shareholder,
permanent, contractor, casual, internship), `letter:certificate_of_service` (with `{{start_date}}`,
`{{last_day}}`, `{{place_of_work}}`, `{{staff_number}}` and `{{company_contact}}`) and `governance:shareholders_agreement`. A contract body
resolves in this order: the employee's saved `Contract.terms_html`, the company template, the platform
template, the built-in template. Placeholders are filled server-side with HTML escaping:
`{{company_name}}`, `{{company_address}}`, `{{employee_name}}`, `{{role_title}}`, `{{role_duties}}`,
`{{remuneration_clause}}`, `{{governance_clauses}}` and `{{date}}`. An unknown placeholder is left as
written so the author notices it. A table row whose value is unknown is left out. Scripts are rejected on
save. Every letter and contract prints through `docs.LetterPDF` (letterhead, headings, lists, tables,
signature lines).

**Names.** `people.FullName` is the one way to write a person's name on a document: first, middle and last.
The middle name lives in the employee's metadata.

| Method and path | Permission | Body |
|---|---|---|
| `GET /business/officer-pay` | business.view | returns `{value, sources, customised}`, `sources` maps each field to `platform` or `tenant` |
| `PUT /business/officer-pay` | business.manage | partial policy JSON |
| `DELETE /business/officer-pay` | business.manage | Reset |
| `GET, PUT, DELETE /business/document-sharing` | view / manage | `{default_expiry_days}` |
| `GET /business/document-templates` | business.view | returns `{templates, placeholders}`, each with `source` (`tenant`, `platform`, `built_in`) |
| `GET /business/document-templates/{key}` | business.view | |
| `PUT /business/document-templates/{key}` | business.manage | `{title, body_html}` |
| `DELETE /business/document-templates/{key}` | business.manage | Reset |
| `GET /business/document-templates/{key}/preview` | business.view | `?employee_id=&role=&format=html,pdf,docx` |
| `GET /hrm/employees/{id}/contract/pdf`, `/contract/download` | the person's own, else hrm.employee.view_private or hrm.employee.manage | `?type=&role=&format=pdf,docx` |

Adding `?scope=platform` to the settings and template routes reads or writes the platform default and
needs the platform owner claim.

**Staff role policy.** Only staff become employees. `employees.StaffRoles.Classify` makes the decision and
`employees.ProjectAuthMember` applies it. They are the only way an SSO member becomes an employee, on every
path: the `auth.user` consumer, `cmd/sync-employees` and the POS staff purchase.
- A system account is never an employee of any company, whatever its roles. That is auth's `account_type`
  "system" or member `kind` "system", or the older platform-domain admin check.
- A member of `kind` "customer" is not staff. auth-api's `kind` (staff, customer, system) is followed when
  it is sent; user events carry none, so the role list decides there.
- Otherwise any role outside the policy's `non_staff_roles` makes the member staff, and a member whose roles
  are all in the list, or whose role list is empty, is not staff.
- A superuser role alone never excludes a person.

A non-staff or system member gets no Employee and no CustomUser. An existing record is left untouched for HR
to review. An event without roles (an email change) only updates an existing record. A soft-deleted record
is never re-created.

The list is an inherited setting (AppSetting `staff_role_policy`). The source of its default is auth-api's
`CUSTOMER_ROLES` (customer, member, student, parent, client, isp_customer, library_member, guest, patient),
plus `marketflow_reviewer`. A company can override it, and the resolved policy is cached for a minute.

The login shadow sync (`middleware.EnsureServiceUser`) drops non-staff roles before mapping to ERP roles. A
customer's CustomUser therefore never gets the "staff" role. A token with `account_type` "system" (a
company's shared administrator login) gets the ERP roles its SSO roles stand for, without "staff", and never an
Employee.

| Method and path | Permission | Body |
|---|---|---|
| `GET /business/staff-roles` | business.view | returns `{value: {non_staff_roles}, sources, customised}` |
| `PUT /business/staff-roles` | business.manage | `{"non_staff_roles": [...]}` (the whole list) |
| `DELETE /business/staff-roles` | business.manage | Reset |

**Employee outlet default.** A new employee with no outlet chosen gets the company's default outlet. That
is its only active outlet, else its one active HQ outlet. With several outlets and no single HQ, the outlet
is an explicit choice. An SSO sync fills a missing outlet only when the company has a single outlet, and
never moves an existing link.

**`cmd/sync-employees`** (manual, after review):
- The default mode is the staff backfill through `ProjectAuthMember`. It asks auth-api for
  `?kind=staff`. An auth-api without that filter answers every member, and each one is still judged.
- `--review-non-staff` is read only. It prints JSON per company: the employee records of non-staff or system
  members, with payslip, contract, attendance and punch counts. `candidate` marks the ones without history.
- `--link-sole-outlet [--apply]` is a dry run without `--apply`. It links current employees with no outlet in
  single-outlet companies, and repeating it changes nothing.
- Each mode takes `<tenant-slug-or-id>` or `--all`.

Removing an employee (`DELETE /hrm/employees/{id}`) is a soft delete: `deleted=true` on that row only. Pay,
contract and attendance rows stay.

**Word export.** `docs.HTMLToDOCX(title, header, html)` writes a minimal OOXML package with the
standard library only (headings, paragraphs, bold, italic, underline, lists, line breaks, simple
tables, a page header with the company name).

**Plan gate (2026-12-03).** Share links and Word (.docx) downloads need the subscriptions feature
`document_sharing` (ERP tier 2+, PowerSuite Professional, use-case tier 3+; subscriptions-api
f025679). Creating a share link and the authenticated contract and template Word downloads answer
403 `feature_not_in_plan` without it; links already created keep working. PDF, templates and
contracts themselves are core HR and never gated. The gate is the subscriptions client, which fails
open, so a subscriptions outage never blocks a paying tenant.

**Share links.** `document_shares` (migration `20261202160000_document_shares_drop_officer_policy`)
stores one row per link: tenant, `target_type` (`contract`, `employee_document`, `document_template`),
`target_id` (employee id, document id or template key), optional `employee_id`, render `params`,
`allowed_formats`, `expires_at`, `revoked_at`, `created_by`, `access_count`, `last_accessed_at`. The
token is 32 random bytes in base64url, returned once at creation; only its SHA-256 is stored, under a
unique index.

| Method and path | Permission | Body |
|---|---|---|
| `POST /hrm/shares` | manage permission of the target | `{target_type, target_id, employee_id?, params?, formats?, expires_in_days? or expires_at?, no_expiry?}`, returns the link with `token` and `path` |
| `GET /hrm/shares?target_type=&target_id=` | view permission of the target | lists links, revoked and expired included |
| `DELETE /hrm/shares/{id}` | manage permission of the target | revokes |
| `GET /api/v1/public/docs/{token}` | none (the token) | branded HTML view; `?format=pdf` (inline, `&download=true` to save) or `?format=docx` |

The public route sits outside the tenant router, is limited to 60 requests a minute per address and
answers the same 404 for unknown, revoked and expired links. Responses carry `X-Robots-Tag: noindex,
nofollow`, `Cache-Control: private, no-store`, `Referrer-Policy: no-referrer` and a CSP that blocks
scripts. Uploaded employee documents stream through the private media store after the token check and
are never converted; Word export applies to contracts and templates only. Access counts are recorded
off the request path.

## 5b. Approver signatures (2026-12-14)

auth-api owns one saved signature per user, and ERP reuses it on every approval. I never store
signature bytes in the ERP database or on local disk.

**At sign-off.** When someone approves a step through the approvals engine (`approvals.Decide`, so
leave, appraisals, payroll runs, attendance regularisations, overtime and the generic
`/approvals/{id}/approve` route all get it) or approves a consultant voucher,
`platform/signatures.Capture` asks auth-api for their current signature through the shared
auth-client `SignatureClient` (cached metadata dropped first, so a signature saved in the approve
dialog a second earlier is seen). It keeps a fixed private copy in ERP's own object storage under a
tenant-owned key of media type `signatures`, named after the user and a hash of the version, so many
approvals with the same signature share one object. The key and version go into the record's
`metadata` (`signature_key`, `signature_version`): `approval_step_actions.metadata` next to
`acted_by`, and `consultant_vouchers.metadata` next to `approver_id` (migration
`20261214120000_approval_signature_metadata`). Escalations and rejections sign nothing. When the
approver has no saved signature, the approval goes ahead and records that (`signature_unsigned`).
When auth-api does not answer within 5 seconds it goes ahead with nothing recorded. Without remote
object storage (local development) only the version is recorded.

**On documents.** The shared renderer draws a signature PNG above the "Approved By" line
(`Document.ApprovedBySignature`, scaled into an 11 mm box). An approved payslip is signed by the
final approver of its payroll run (company-wide or outlet scope); a consultant voucher by its
approver; the line also shows the approver's employee name instead of the tenant default. The PDF
prints the fixed copy. An approval with nothing recorded (made before copies existed) prints the
user's current signature. One recorded as unsigned stays blank, and one with only a version prints
the current signature while it is still that version, so a later signature never appears on it. A copy that cannot be read, or an image fpdf cannot
decode, leaves the line blank and never fails the document.

**Prepared By.** A payslip and the muster roll name whoever ran the payroll of the month: the company's
own staff first (the login on the payslip, then the logins of the month's completed runs, latest first),
and only then a login without a staff record there. A run that support started again therefore keeps the
name of the company's HR officer. A consultant voucher names who made it, and any other report whoever
exports it. The tenant's default signatory prints when nobody is known (`internal/http/handlers/signers.go`).

**Tenant purge.** A confirmed `tenant.purge` deletes the tenant's copies from object storage first,
while the rows still name them, then the rows. Each copy gets three tries; one that still fails is
logged and never stops the purge.

**Cache.** `auth.user.signature_updated` drops the cached metadata on every pod through a plain core
NATS subscription. A pod that misses the event refreshes within the client's 5 minute TTL. Fixed
copies never change.

## 5c. Staff lists: one filter and one print-out (2026-12-30)

**Filter.** Every HR list reads the same query parameters for the people it shows: `search` (name, staff
number, email or phone), `employee_id`, `outlet_id`, `department_id`, `job_title_id`, `employment_type` and
`employment_status` (`active` or `terminated`). `peopleOf` in `internal/http/handlers/own_records.go` reads
them and `internal/modules/people.Filter` turns them into one SQL condition on the employee column of the list,
so paging and counts stay right. Lists of dated records also take `from`, `to` and `status`. The outlet chosen
in the top bar (`X-Outlet-ID`) goes before `outlet_id`, and somebody who may only see their own records always
gets all of them, whatever the filter says. A new list uses `peopleOf`; it does not read these parameters
itself. Casual payments, training, recruitment, grievances and appraisals do not use it yet.

**Print-out.** `POST /api/v1/documents/sheet?format=pdf|xlsx|csv` prints the tables that the caller sends, on
the company's letterhead: `{title, subtitle, meta: [[label, value]], notes, tables: [{title, columns:
[{header, width, center, number}], rows, total}]}`. It reads no records, so it needs a signed-in person and no
other permission: a page can only print what it was allowed to load. Limits: 30 tables, 60 columns, 5,000 rows
and 4 MB. The page turns sideways by itself when the columns need the room.

---

## 5d. Who approves, and approving by sending (2026-12-31)

A request goes through the company's approval chain for its module. Without a chain it has one step for
whoever may approve it: `hrm.leave.approve` for leave, `hrm.attendance.manage` for attendance corrections
and overtime. The approver is told by e-mail and WhatsApp, and the request is on the Approvals page.

Somebody who sends a request they would approve themselves approves it by sending it
(`internal/modules/approvals/sender.go`), so nobody is asked and the change applies at once:

| Request | Approved by sending when |
|---|---|
| Leave, attendance correction, overtime | the step names the sender, or names nobody and the sender may approve such requests |
| Payroll | the step names the sender. With nobody named it always waits for a second look |
| Salary advance, loss or damage | the sender may manage payroll |

Nobody approves a request about themselves, whatever their role: it waits, it is not in their own
"Waiting for me" list, and the approve route answers 403 `own_request`. In a longer chain the sender's own
steps are approved and the request waits at the first step that is somebody else's.

## 6. Configuration

All settings are environment variables read by `internal/config/config.go`. The ones you will touch:

| Variable | Default | Meaning |
|---|---|---|
| `HTTP_PORT` | `4000` | listen port |
| `POSTGRES_URL` | local `bengo_erp` | runtime connection |
| `POSTGRES_MIGRATE_URL` | unset | connection used by `cmd/migrate` and the backfill commands |
| `POSTGRES_RUN_MIGRATIONS` | `false` | let the server migrate on start (dev only) |
| `REDIS_ADDR` | `localhost:6379` | cache |
| `AUTH_SERVICE_URL`, `AUTH_ISSUER`, `AUTH_AUDIENCE`, `AUTH_JWKS_URL` | SSO defaults | JWT validation |
| `INTERNAL_SERVICE_KEY` | empty | shared secret for service to service calls |
| `EVENTS_ENABLED`, `EVENTS_NATS_URL`, `NATS_STREAM`, `OUTBOX_ENABLED` | on, local NATS | eventing |
| `TREASURY_SERVICE_URL`, `PROJECTS_SERVICE_URL`, `SUBSCRIPTION_BASE_URL` | production URLs | downstream services |
| `PAYROLL_SYSTEM_TENANT_ID` | `00000000-0000-0000-0000-0000000005ff` | owner of the global statutory rates |
| `OBJECT_STORAGE_*` | from the `object-storage` Secret | HR files (resumes, claim receipts, employee documents) on the shared object storage, all private: keys `erp/<tenant>/<type>/<owner id>/<uuid>.<ext>`, read through the API or a presigned link; a replaced resume or receipt is deleted |
| `MEDIA_ROOT` | unset | local development only: HR files on disk when no object storage is configured (read by httpware/objectstore). Tenant backups are made from the SSO client area, which collects `/api/v1/s2s/tenant-export` |

---

## 7. Deployment

- `Dockerfile` builds the Go binaries; the container exposes port 4000.
- `scripts/entrypoint.sh` runs `erp-migrate`, then `erp-seed`, `erp-seed-payroll` and
  `erp-seed-defaults` (all idempotent), then starts `erp-api`.
- `build.sh` builds and pushes the image and updates the devops-k8s values. `k8s/monitoring` holds the
  Prometheus ServiceMonitor and alerts. Rollout is GitOps through ArgoCD.
- The live ERP tables sit in the `public` schema of the production database `bengo_erp`. I checked them
  against the Ent schema on 2026-12-15: every one belongs to this service and no legacy table remains,
  so there is nothing to drop. Never drop the `public` schema.

See `integrations.md` for contracts, `erd.md` for the schema and `build-history.md` for how it was built.
