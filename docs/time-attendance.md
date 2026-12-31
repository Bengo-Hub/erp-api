# Time and attendance

How a clock-in reaches the ERP, which settings steer it and how a paper register is taken over. Devices,
corrections, overtime and pay are in the sprint notes (`erp-ui/docs/sprints/sprint-6-time-attendance.md`).

## 1. Ways to clock in

| Way | Who it suits | How |
|---|---|---|
| Clock-in station | one shared device at work (tablet, laptop, desktop or phone), no terminal | tap the name, enter a PIN of 4 digits |
| Till | staff who open a till shift anyway | the shift start counts when the person has not clocked in yet, ending the shift clocks out unless they already did |
| Own phone | field staff, offices | My Attendance, with location and an optional photo |
| Fingerprint or face terminal | many staff, doors | ZKTeco push (`/iclock`) |
| Month sheet | paper registers, months before the system | HR marks each day P, A or O |

All ways end in the same attendance record of the work day, through `attendance.Service.clock`. The punch keeps
its source (`device`, `web`, `mobile`, `manual`, `kiosk`, `pos`).

A till shift that the system closes by itself after 12 hours says nothing about the person, so POS sends no
event for it and the day stays open for HR.

When the station and the till both speak on one day, the station wins. Somebody who clocked in at 07:30 and
starts the till shift at the first order keeps 07:30. Ending the till shift may only be a handover, so the
station still offers them the clock-out and that later time counts. Once they clocked out on the station, a till
shift ended afterwards changes nothing. The record keeps the way of the last clock-out in `out_source`.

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

`attendance_mode` on an employee (`PUT /hrm/employees/{id}`): `site` is the default, `field` may clock in
anywhere, `none` means the hours are not followed, such as an owner.

## 4. The month sheet

`GET /hrm/attendance/register?month=YYYY-MM` answers one row per person with a mark per day: P present, H half
day, A absent, O day off, L approved leave. `PUT` writes P, A, O or an empty mark. A day somebody clocked
themselves cannot be changed here, only through a correction, and is listed under `skipped`. A present day from
the sheet has no times, so it never makes anyone late and adds no overtime.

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
- The run and the preview list the days without a mark (`empty_days`), staff without a start date (`no_start_date`)
  and two records that look like one person (`same_person`) before anybody is paid.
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

`GET /hrm/attendance/records` takes `from`, `to`, `search` (name or staff number), `employee_id`,
`department_id`, `outlet_id` and `status`, in any combination.
