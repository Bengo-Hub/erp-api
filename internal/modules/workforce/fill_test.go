package workforce

import (
	"testing"

	"github.com/google/uuid"
	"github.com/shopspring/decimal"

	"github.com/Bengo-Hub/erp-api/internal/ent"
	"github.com/Bengo-Hub/erp-api/internal/ent/headcountposition"
)

func line(title uuid.UUID, dept, outlet *uuid.UUID, planned, from int) *ent.HeadcountPosition {
	return &ent.HeadcountPosition{ID: uuid.New(), JobTitleID: title, DepartmentID: dept, OutletID: outlet, Planned: planned, StartMonth: from}
}

func TestFill(t *testing.T) {
	waiter, chef, cashier := uuid.New(), uuid.New(), uuid.New()
	town, beach, service := uuid.New(), uuid.New(), uuid.New()

	anywhere := line(waiter, nil, nil, 4, 1)
	inTown := line(waiter, nil, &town, 2, 1)
	chefs := line(chef, nil, nil, 1, 1)
	filled, left := fill([]*ent.HeadcountPosition{anywhere, inTown, chefs}, []group{
		{title: waiter, outlet: town, people: 3},
		{title: waiter, outlet: beach, dept: service, people: 1},
		{title: chef, outlet: town, people: 2},
		{title: cashier, outlet: town, people: 1},
		{people: 2}, // no job title
	})
	if filled[inTown.ID] != 2 {
		t.Errorf("the branch's own line comes first: got %d, want 2", filled[inTown.ID])
	}
	if filled[anywhere.ID] != 2 { // one waiter in town beyond the branch line, one at the beach
		t.Errorf("line for every branch: got %d, want 2", filled[anywhere.ID])
	}
	if filled[chefs.ID] != 2 {
		t.Errorf("people above the plan show on the line: got %d, want 2", filled[chefs.ID])
	}
	if len(left) != 2 || left[0].title != cashier || left[1].people != 2 {
		t.Errorf("people without a line: %+v", left)
	}
}

func TestFillTakesTheEarlierStartFirst(t *testing.T) {
	waiter := uuid.New()
	july, january := line(waiter, nil, nil, 2, 7), line(waiter, nil, nil, 2, 1)
	filled, _ := fill([]*ent.HeadcountPosition{july, january}, []group{{title: waiter, people: 3}})
	if filled[january.ID] != 2 || filled[july.ID] != 1 {
		t.Errorf("january %d, july %d, want 2 and 1", filled[january.ID], filled[july.ID])
	}
}

func TestNeeds(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       headcountposition.Status
		filled, open int
		cost         int64 // October to December at 30,000 a month
	}{
		{"nobody hired yet", headcountposition.StatusDraft, 0, 2, 180000},
		{"one more than planned", headcountposition.StatusApproved, 3, 0, 180000},
		{"frozen hires nobody", headcountposition.StatusFrozen, 1, 0, 90000},
	} {
		p := line(uuid.New(), nil, nil, 2, 10)
		p.MonthlyCost, p.Status = decimal.NewFromInt(30000), tc.status
		if open, cost := needs(p, tc.filled); open != tc.open || !cost.Equal(decimal.NewFromInt(tc.cost)) {
			t.Errorf("%s: %d open, cost %s; want %d and %d", tc.name, open, cost, tc.open, tc.cost)
		}
	}
}
