# Time and attendance

How a clock-in reaches the ERP, which settings steer it and how a paper register is taken over. Devices,
corrections, overtime and pay are in the sprint notes (`erp-ui/docs/sprints/sprint-6-time-attendance.md`).

## 1. Ways to clock in

| Way | Who it suits | How |
|---|---|---|
| Clock-in station | one shared tablet at work, no terminal | tap the name, enter a PIN of 4 digits, a photo is taken |
| Till | staff who open a till shift anyway | the shift start counts when the person has not clocked in yet, ending the shift clocks out |
| Own phone | field staff, offices | My Attendance, with location and an optional photo |
| Fingerprint or face terminal | many staff, doors | ZKTeco push (`/iclock`) |
| Month sheet | paper registers, months before the system | HR marks each day P, A or O |

All ways end in the same attendance record of the work day, through `attendance.Service.clock`. The punch keeps
its source (`device`, `web`, `mobile`, `manual`, `kiosk`, `pos`).

A till shift that the system closes by itself after 12 hours says nothing about the person, so POS sends no
event for it and the day stays open for HR.

## 2. The clock-in station

A station is an attendance device of mode `kiosk`. The tablet has no login. It sends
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
- A clock-in without a photo counts and is flagged for HR, so a broken camera never stops the work.
- A station of a branch lists the staff of that branch and staff without a branch. People whose attendance
  mode is `none` are never listed.
- The station needs the internet. Without it the page says so and HR adds the time as a correction.
- A photo of a person is personal data. The employer tells staff that photos are taken, why and how long they
  are kept. Photos have no automatic end date yet (open point).

Answers a station acts on: `pin_not_set`, `pin_wrong`, `pin_locked`, `already_clocked_in`, `not_clocked_in`,
`unknown_station`, `feature_not_in_plan`.

## 3. Settings

`GET`, `PUT` and `DELETE /hrm/attendance/settings/policy` work in layers: the built-in value, then the
platform's (`?scope=platform`, platform owners), then what the company changed. A company stores only the
fields it changes, so a better platform default reaches everybody else. `GET /hrm/attendance/settings` answers
the values that apply.

| Setting | Built in |
|---|---|
| `station_pin`, `station_photo`, `till_clock` | on |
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
