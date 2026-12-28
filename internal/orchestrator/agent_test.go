package orchestrator

import (
	"errors"
	"strings"
	"testing"
)

func TestMoveKeys(t *testing.T) {
	cases := []struct {
		layout   string
		from, to int
		want     string
	}{
		{"list", 0, 2, "down,down"},
		{"list", 3, 1, "up,up"},
		{"list", 1, 1, ""},
		{"buttons", 0, 2, "right,right"},
		{"buttons", 2, 0, "left,left"},
	}
	for _, c := range cases {
		if got := strings.Join(moveKeys(c.layout, c.from, c.to), ","); got != c.want {
			t.Errorf("moveKeys(%s, %d, %d) = %q, want %q", c.layout, c.from, c.to, got, c.want)
		}
	}
}

func TestDialogAnswerValidate(t *testing.T) {
	one := 1
	cases := []struct {
		name string
		ans  DialogAnswer
		ok   bool
	}{
		{"option", DialogAnswer{DialogID: "abc", Option: &one}, true},
		{"empty selection submits nothing checked", DialogAnswer{DialogID: "abc", Selected: []int{}}, true},
		{"cancel", DialogAnswer{DialogID: "abc", Cancel: true}, true},
		{"no dialog id", DialogAnswer{Option: &one}, false},
		{"nothing chosen", DialogAnswer{DialogID: "abc"}, false},
		{"option and cancel", DialogAnswer{DialogID: "abc", Option: &one, Cancel: true}, false},
		{"option and selection", DialogAnswer{DialogID: "abc", Option: &one, Selected: []int{0}}, false},
		{"text too long", DialogAnswer{DialogID: "abc", Option: &one, Text: strings.Repeat("x", maxTypedAnswer+1)}, false},
	}
	for _, c := range cases {
		err := c.ans.validate()
		if c.ok && err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		if !c.ok && !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", c.name, err)
		}
	}
}

func TestDialogAnswerFlattensText(t *testing.T) {
	one := 0
	a := DialogAnswer{DialogID: "x", Option: &one, Text: "  use printf\ninstead\r\nof echo  "}
	if err := a.validate(); err != nil {
		t.Fatal(err)
	}
	if a.Text != "use printf instead of echo" {
		t.Fatalf("text = %q", a.Text)
	}
}
