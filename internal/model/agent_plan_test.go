package model

import (
	"slices"
	"testing"
)

func TestPlanOrder(t *testing.T) {
	plan := func(items ...[]string) (out []PlanItem) {
		for _, i := range items {
			out = append(out, PlanItem{ID: i[0], BlockedBy: i[1:]})
		}
		return out
	}
	for name, c := range map[string]struct {
		items  []PlanItem
		order  []int
		circle []string
	}{
		"empty":           {nil, nil, nil},
		"as they stand":   {plan([]string{"a"}, []string{"b"}, []string{"c"}), []int{0, 1, 2}, nil},
		"backwards":       {plan([]string{"a", "b"}, []string{"b", "c"}, []string{"c"}), []int{2, 1, 0}, nil},
		"a diamond":       {plan([]string{"d", "c", "b"}, []string{"b", "a"}, []string{"c", "a"}, []string{"a"}), []int{3, 1, 2, 0}, nil},
		"unknown blocker": {plan([]string{"a", "gone"}), []int{0}, nil},
		"itself":          {plan([]string{"a", "a"}), nil, []string{"a"}},
		"two":             {plan([]string{"a", "b"}, []string{"b", "a"}), nil, []string{"a", "b"}},
		// The one that only waits for the round is not in it.
		"behind another": {plan([]string{"x", "a"}, []string{"a", "b"}, []string{"b", "c"}, []string{"c", "a"}), nil, []string{"a", "b", "c"}},
	} {
		order, circle := PlanOrder(c.items)
		if !slices.Equal(order, c.order) || !slices.Equal(circle, c.circle) {
			t.Errorf("%s: %v, %v", name, order, circle)
		}
	}
}

func TestAutonomyBelow(t *testing.T) {
	for i, a := range []Autonomy{AutonomyAsk, AutonomyManage, AutonomyAutopilot} {
		for j, b := range []Autonomy{AutonomyAsk, AutonomyManage, AutonomyAutopilot} {
			if a.Below(b) != (i < j) || !a.Valid() {
				t.Errorf("%s below %s: %v", a, b, a.Below(b))
			}
		}
	}
	if Autonomy("root").Valid() {
		t.Error("root is a level")
	}
}
