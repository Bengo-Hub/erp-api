package payrollsettings

import "testing"

func TestTaxCardReminders(t *testing.T) {
	set := DefaultTaxCards()
	if err := set.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ left, days int }{{31, -1}, {30, 30}, {12, 30}, {7, 7}, {2, 7}, {1, 1}, {0, 1}, {-1, -1}} {
		days, ok := set.ReminderDue(c.left)
		if ok != (c.days >= 0) || ok && days != c.days {
			t.Errorf("%d days left: reminder %d (%v), want %d", c.left, days, ok, c.days)
		}
	}
	from, until := set.Dates(2026)
	if from.Format("2006-01-02") != "2027-01-15" || until.Format("2006-01-02") != "2027-04-30" {
		t.Errorf("dates = %s, %s", from, until)
	}
	for name, bad := range map[string]TaxCards{
		"no date":       {SendFrom: "", FilingDeadline: "04-30"},
		"not a day":     {SendFrom: "01-15", FilingDeadline: "04-31"},
		"after the end": {SendFrom: "05-01", FilingDeadline: "04-30"},
		"far reminder":  {SendFrom: "01-15", FilingDeadline: "04-30", ReminderDays: []int{200}},
	} {
		if bad.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
