# Time and attendance

How a clock-in reaches the ERP, which settings steer it and how a paper register is taken over. Devices,
corrections, overtime and pay are in the sprint notes (`erp-ui/docs/sprints/sprint-6-time-attendance.md`).

## 1. Ways to clock in

| Way | Who it suits | How |
|---|---|---|
| Clock-in station | one shared device at work (tablet, laptop, desktop or phone), no terminal | tap the name, enter a PIN of 4 digits |
| Till | staff who open a till shift anyway | the shift start counts when the person has not clocked in yet, ending the shift clocks out unless they already did; only at work (below) |
| Own phone | field staff, offices | My Attendance, with location and an optional photo |
| Fingerprint or face terminal | many staff, doors | ZKTeco push (`/iclock`) |
| Month sheet | paper registers, months before the system | HR marks each day P, A or O |

All ways end in the same attendance record of the work day, through `attendance.Service.clock`. The punch keeps
its source (`device`, `web`, `mobile`, `manual`, `kiosk`, `pos`).

A till shift that the system closes by itself after 12 hours, or that somebody else ends, says nothing about the
person, so POS sends no event for it and the day stays open for HR.

### Where a till shift counts

The POS opens in any browser, so a shift alone does not show that somebody is at work. It clocks in or out only

- on one of the outlet's own tills: a manager marks the browser once in the POS (Settings, Devices, "Stays at the
  outlet"); or
- inside a work site, with the location of the browser.

Anywhere else the shift itself still starts or ends and attendance stays as it is. The till says so and why. That
holds for `geo_mode` flag and block alike, because a started shift is not a request to clock in that HR could
review. With `geo_mode` off every till shift counts, and field staff clock in anywhere.

| | |
|---|---|
| `pos.shift.opened`, `pos.shift.closed` | carry `own_till` and, when needed, `location {lat, lng, accuracy_m}`; the ERP decides (`attendance.Service.RecordTillShift`) |
| `POST /hrm/attendance/till-check` | S2S from pos-api, same rules, changes nothing: `{auth_user_id, own_till, location}` answers `{follows, counts, reason, state, fence}`; reasons `location_needed`, `outside`, `no_site` |

The till asks for the location only when this answer says `location_needed`, so an own till and a company without
till clock-in never ask. It is read once, at the moment of the shift, and kept on the punch like a phone clock-in.
The accuracy a browser reports earns at most `geo_tolerance_m` of slack.

Sources, read on 1 January 2027: W3C Geolocation, draft of 23 December 2026 (<https://www.w3.org/TR/geolocation/>:
ask only when necessary, use it only for the task, accuracy in metres at 68 percent confidence); Square's fence, which
covers the clock-in only and where sellers ask for the clock-out
(<https://community.squareup.com/t5/Product-Updates/New-Clock-in-Geofencing/ba-p/700220>); Sling by Toast, which checks
the place at the clock-in and the clock-out and follows nobody in between
(<https://support.toasttab.com/en/article/Sling-by-Toast-Time-Clock-Settings>).

When the station and the till both speak on one day, the station wins. Somebody who clocked in at 07:30 and
starts the till shift at the first order keeps 07:30. Ending the till shift may only be a handover, so the
station still offers them the clock-out and that later time counts. Once they clocked out on the station, a till
shift ended afterwards changes nothing. The record keeps the way of the last clock-out in `out_source`.

### A clock-in on the own phone

The browser sends its location and the ERP compares it with the work sites of the person's outlet
(`attendance.Service.SelfClock`). Outside all of them, or while no site is drawn, nobody knows that the person is at
work, so `geo_mode` decides: `flag` keeps the clock-in and marks the day `flagged`, `block` refuses it
(`outside_fence`, `no_work_site`), `off` does not look. Field staff clock in anywhere. A browser can be made to report a
false place, so the location helps HR to judge a day and proves nothing on its own.

## 2. The clock-in station

A station is an attendance device of mode `kiosk`. The device needs no login. It sends
`Authorization: Station <serial>.<secret>`; the database keeps a hash of the secret, and a new link makes the
old one useless.

| Method and path | Who | What |
|---|---|---|
| `POST /hrm/attendance/stations` | `hrm.attendance.manage` | new station `{name, outlet_id}`, answers the token once |
| `POST /hrm/attendance/stations/{id}/link` | same | new token, for a tablet that was replaced or lost |
| `DELETE /hrm/attendance/stations/pins/{employeeID}` | same | forget a PIN; the person chooses a new one |
| `GET /api/v1/clock-station` | the station | names, today's state, planned hours |
| `POST /api/v1/clock-station/clock` | the station | form: `employee_id`, `action` in or out, `pin` or `new_pin`, `photo` |

Rules:

- The PIN is chosen at the first clock-in and kept as a bcrypt hash. Five wrong PINs lock it for five minutes.
  It is the ERP's own PIN, not the till PIN, because kitchen and cleaning staff often have no till login. People
  may choose the same digits.
- No photo is taken unless the company switches `station_photo` on (owner's decision, 30 December 2026). With it
  on, a clock-in without a photo still counts and is flagged for HR.
- A station of a branch lists the staff of that branch and staff without a branch. Only people whose hours are
  kept are listed (section 5).
- The station needs the internet. Without it the page says so and HR adds the time as a correction.
- A photo of a person is personal data. A company that switches photos on tells its staff that they are taken,
  why and how long they are kept. Photos have no automatic end date yet (open point).

Answers a station acts on: `pin_not_set`, `pin_wrong`, `pin_locked`, `already_clocked_in`, `not_clocked_in`,
`unknown_station`, `feature_not_in_plan`.

## 3. Settings

`GET`, `PUT` and `DELETE /hrm/attendance/settings/policy` work in layers: the built-in value, then the
platform's (`?scope=platform`, platform owners), then what the company changed. A company stores only the
fields it changes, so a better platform default reaches everybody else. `GET /hrm/attendance/settings` answers
the values that apply.

| Setting | Built in |
|---|---|
| `station_pin`, `till_clock` | on |
| `station_photo` | off |
| `geo_mode`, `require_photo` (phone) | flag, off |
| `auto_absent_enabled`, `auto_absent_time` | off, 23:00 |
| `default_working_days` | Monday to Friday |
| `ot_threshold_hours`, `ot_multiplier`, `holiday_multiplier` | 8, 1.5, 2 |
| `payroll_overtime_enabled` | off |
| `overtime_requires_approval` | on: a late clock-out alone pays nothing extra |
| `match_shift` | on |

`attendance_mode` on an employee (`PUT /hrm/employees/{id}`): `site` is the default, `field` may clock in
anywhere, `none` means the hours are not followed, such as an owner.

## 4. The month sheet

`GET /hrm/attendance/register?month=YYYY-MM` answers one row per person with a mark per day: P present, H half
day, A absent, O day off, L approved leave. `PUT` writes P, A, O or an empty mark. A day somebody clocked
themselves cannot be changed here, only through a correction, and is listed under `skipped`. So are the days of
whoever fills in the sheet. A present day from the sheet has no times, so it never makes anyone late and adds no
overtime.

### Days to look at, and nobody decides about themselves

Two kinds of days are paid although something about them is open. `GET /hrm/attendance/records?review=` lists them
(`flagged`, `no_clock_out` or `any`), every record names its own under `review`, and the payroll preview and
`/hrm/payroll/run-coverage` (`attendance`) show them to HR and to the person who approves the payroll.

- `flagged`: clocked in or out away from work, or without the photo the station asks for.
  `POST /hrm/attendance/records/{id}/answer-flag` `{at_work, note}` settles it. `at_work: false` takes the clock-in back,
  so the day counts as absent; the times stay in `corrections[]`, and the person gets a message (`hrm.clock_in_refused`)
  and can still ask for a correction.
- `no_clock_out`: clocked in more than 16 hours ago and never out. The day is paid in full, because only a clock-out
  shows that it was cut short. HR types the time in (`/records/{id}/check-out` `{check_out: "17:30"}`, local time) or
  approves a correction. A time more than 16 hours after the clock-in, or one that has not come yet, is refused, so a
  clock-out entered a day late cannot add a night of work.

A typed clock-in or clock-out (`/records/check-in`, `/records/{id}/check-out`) only fills a gap. Changing a time that is
there takes a correction, which keeps both values. For their own record a manager cannot type a time, answer a flag, mark
the sheet, give a day off or approve a timesheet (403 `own_request`, or `skipped` on the sheet). They ask for a
correction like everybody else and another person approves it. An own leave that is approved can only be cancelled by
somebody else, because its days go back to the balance.

Sources, read on 1 January 2027: Frappe HR, where a check-in outside the radius is refused and a site without a radius is
not checked at all (<https://docs.frappe.io/hr/shift-location>); Syracuse University, internal controls for payroll: the
pay is approved by somebody else than the person who entered it
(<https://finance.syr.edu/audit/general-internal-controls/internal-controls-for-payroll/>).

### What the sheet does to the pay

The monthly pay follows the month sheet for every company unless it chose a fixed pay (owner's decision,
30 December 2026). The rule is the inherited setting `payroll.attendance_pay`, `GET`, `PUT` and `DELETE
/hrm/payroll-settings/attendance-pay` (`?scope=platform` for platform owners):

| Field | Values | Built in |
|---|---|---|
| `basis` | `attendance`, `fixed` | `attendance` |
| `day_rate` | `calendar_days`, `working_days`, `fixed_days` with `days_per_month` (20 to 31) | `calendar_days` |
| `half_day_percent` | what a half day still pays, 0 to 100 | 50 |
| `empty_days` | days without any mark: `paid` with a warning, `unpaid`, `block` leaves the person out of the run until they are filled in | `paid` |

- A day marked absent, approved unpaid leave and half days come off the basic pay. Allowances stay whole. Days off,
  holidays and paid leave cost nothing.
- Nobody worked at all in the month: no pay. Consultants are paid their fee, and somebody whose hours are not kept is
  paid in full.
- The run and the preview list the days without a mark (`empty_days`), flagged days and days without a clock-out
  (`attendance_review`), staff without a start date (`no_start_date`), two records that look like one person
  (`same_person`) and bank accounts that changed since the last payroll (`bank_account_changed`) before anybody is paid.
- With a fixed pay only what HR approved under `/hrm/payroll/attendance-deductions` comes off. Penalties for coming
  late use the same day rate in both cases.

Sources: Employment Act section 19(1)(c), at most a day's pay for each day away
(<https://www.sheriaplex.com/kenya-acts/1433-section-19-deduction-of-wages>); Frappe HR
(<https://docs.frappe.io/hr/payroll-settings>) and Zoho Payroll
(<https://www.zoho.com/in/payroll/kb/employer/general/how-calculate-payable-days.html>), read on 31 December 2026.

## 5. Whose hours are kept

Stations, rosters, the shift planner, the month sheet and the absence check all use the same list
(`attendance.Service.hoursKept`): current staff, without directors and shareholders and without anyone whose
`attendance_mode` is `none`. The list is also at `GET /hrm/attendance/staff?outlet_id=`, for pickers.

Directors and shareholders are outside attendance, rosters and yearly leave days by default, for every company
(owner's decision, 30 December 2026). There are two ways to change that:

- for the whole company or for the platform: `follow_attendance` and `follow_leave` in `/business/officer-pay`,
  both off by default and inherited like every other setting there;
- for one person who is a director and also works as staff: `works_as_staff` on the employee.

## 6. Rosters and the shift planner

A roster repeats after `cycle_days` days (at most 84) from its start date and holds the hours of each person per
day of the cycle. The planned shift of a day is the first of these that exists: a change made in the planner,
the roster, the person's standard shift.

`GET`, `PUT` and `DELETE /hrm/attendance/rosters/{id}` and `POST /hrm/attendance/rosters` read and save a roster
whole: `{name, cycle_days, start_date, people: [{employee_id, days: [{cycle_day, start_time, end_time,
is_off_day}]}]}`. A person follows one roster at a time. Somebody added to a roster leaves the one they were on
the day before they start here, so next month's roster can be prepared early. Somebody taken off keeps the days
that are past.

Rotations are part of the roster (merged on 30 December 2026; the separate shift rotations never changed
anybody's shift). A shift pattern is a list of steps, each a number of days of one shift, of straight days or of
days off, and the page fills the days of the chosen people with it. `GET`, `PUT` and `DELETE
/hrm/attendance/shift-patterns` hold the patterns to choose from: the platform's list until the company keeps
its own. A step can name a work shift or its place in the day (`shift_no` 1 is the shift that starts first), so
the platform's patterns fit every company. A straight day runs from the start of the first shift to the end of
the last. The table `shift_rotations` is no longer read; it goes with the next schema change.

`PUT /hrm/attendance/shift-planner/cell` changes one date for one person: a work shift, hours without a shift
(a straight day), or a day off when it has neither.

`GET /hrm/attendance/shift-planner?from=&to=&outlet_id=` answers `{staff, data}`: the people, and one cell per
person and day with the shift, its hours and `source` (`override`, `roster`, `employee` or `default`). A roster
keeps hours only, so hours equal to a work shift are shown under that shift's name. A request covers at most 62
days. Only a cell of source `override` was set by hand, and clearing it brings the roster back.

### The shift somebody works

A roster keeps hours, so its days are named after the work shift with the same hours: a shift of the person's
own outlet first, then one of every outlet. Hours from the start of one shift to the end of another are a
straight day, named after both ("Morning and Evening"), without a shift of their own.

Each clock-in puts the shift on the record (`work_shift_id`, and `shift_name`, `shift_start`, `shift_end` and
`shift_source` in `metadata`). With `match_shift` on, the shift is taken from the time of the clock-in
(`shift_source` `clock_in`) in two cases:

- nothing was planned for that day, or it was a day off;
- the person came before their planned start and closer to the start of another shift.

The shift with the closest start wins. A shift can take somebody from four hours before its start until its
end. Coming late never changes the shift: three hours late for the morning is not on time for the evening. A
change made in the planner for that very day holds too, and so does a shift HR names with a manual clock-in.

Lateness is always measured against the plan, so nobody is late for a shift they were not planned for. Leaving
early is measured against the shift they work. The record keeps the plan next to it (`planned_shift_name`,
`planned_shift_start`, `planned_shift_end`). Payroll takes the late minutes from the record, so a payslip and
the attendance reports show the same figure.

`GET /hrm/attendance/staff/{id}/shift` answers the shift of one person now: the one they clocked in for today,
else today's plan, else the one they last clocked in for in the past 14 days. `date` is the day it is of,
`planned` is today's plan when they came for another shift, and `next` is the first day within 14 days on which
the plan changes. It is worked out when asked, so it turns with the roster. People can read their own.

The standard shift on the employee stays what HR chose. It is the plan for days without a roster, and the
monthly hours behind the overtime rate come from it, so a swap of one day must not change it.

On a public holiday nobody is missed. Who has a shift that day and comes in counts as expected, in `today` of
`GET /reports/attendance-analytics`, which names the holiday in `holiday`.

Zoho People matches by the closest shift for the current day and lets managers change it
([auto shift assignment](https://help.zoho.com/portal/en/kb/people/administrator-guide/shifts/settings/articles/auto-shift-assignment)).
Frappe HR lets a punch before the start belong to the shift and skips holidays unless somebody clocked in
([shift type](https://docs.frappe.io/hr/shift-type)). Both read on 1 January 2027.

`GET /hrm/attendance/records` takes `from`, `to`, `search` (name or staff number), `employee_id`,
`department_id`, `outlet_id` and `status`, in any combination.
