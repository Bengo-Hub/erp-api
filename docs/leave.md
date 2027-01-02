# Leave

**Last updated:** 2027-01-02

How the ERP gives leave days, renews them every year and limits requests. Code: `internal/modules/leave`.

## Leave types

The platform's types (annual 21 days, sick 14, compassionate 3, maternity 90, paternity 14, study and unpaid
without days) belong to the system tenant and every company uses them without a copy. A company changes one
for itself (`leave.types`), goes back to the platform's values, or adds its own type. A type says how many
days a year it gives, whether it is paid, whether unused days carry over and how many at most (0 is no
limit), whether working or calendar days count, and what happens to a request beyond the balance.

## Days of a year

A leave year is the calendar year. For each active employee and each active type:

    days of the year = own days + days brought forward

- **Own days** are what HR set for the person and year (Entitlement page), otherwise the days of the type.
- **The year somebody joins**: annual leave is earned by month, a twelfth of the year's days for each
  completed month up to 31 December. 21 days make 1.75 a month, so a start on 1 April gives 15.75 days and a
  start on 2 December none. Annual leave means a paid type that carries over. Other types are a right to be
  away and count in full from the first day. A person without a start date counts as employed all year, so
  fill in start dates.
- **Brought forward** are the days left of the year before, up to the limit of the type. When a start date is
  entered later, the days left of the first year are counted again, so nobody brings days they never earned.
- Directors and shareholders get days only when the company applies leave to them or they also work as staff.

`GET`, `PUT` and `DELETE /hrm/leave/settings/days` hold the rule for the first year: `first_year` is
`by_month` (platform default) or `full`, which gives the whole year's days from the first day. The platform
owner changes the default with `?scope=platform`. A company's change counts for the current year at once.

## Renewal

The daily job (`LEAVE_ACCRUAL_INTERVAL`, one replica at a time) writes the balances of the current year, so on
1 January everybody has the new year's days plus what carries over. It may run any number of times: days taken
stay, and only what changed is written. HR can start it by hand on the Balances page
(`POST /hrm/leave/accrue?year=`), also for an earlier year.

## The limit

A request counts against the balance of the year it starts in, less other pending requests of the type. Before
a balance is written, for a new employee or for leave booked into next year, the same calculation gives the
limit. Only a type that gives no days by itself, and none to this person, has no limit. A paid type refuses a
request beyond the balance and an unpaid type warns; a company changes that per type.

## Sources

- Employment Act, section 28: 21 working days after every twelve months of service, and one and three quarter
  days for each completed month when employment ends earlier
  ([SheriaPlex](https://www.sheriaplex.com/kenya-acts/1442-annual-leave),
  [text of the Act](https://www.asi.it/wp-content/uploads/2022/11/1_EmploymentAct.pdf)).
- Frappe HR counts leave of a part year from the joining date
  ([policy assignment and allocation](https://docs.frappe.io/hr/leave-management/help-articles/leave-policy-assignment-and-allocation)).

## Open

- Sick leave: the Act gives seven days on full pay and seven on half pay after two months of service. The type
  gives 14 days on full pay from the first day; the half pay and the two months are not modelled.
- An exit in the year a person joined treats days HR set by hand as the days of a whole year.
- Nothing warns HR about employees without a start date on the leave pages.
