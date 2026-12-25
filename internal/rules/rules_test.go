package rules

import (
	"testing"
	"time"

	"github.com/court-vision/moxie/internal/contract"
)

var noon = time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)

// seen reads a row of points, oldest first: "x" failed, "." went well. A letter is a failure of that label.
func seen(row string) []Seen {
	out := make([]Seen, len(row))
	for i, c := range row {
		p := Seen{At: noon.Add(time.Duration(i) * time.Minute), Failed: c != '.'}
		if c != '.' && c != 'x' {
			p.Label = string(c)
		}
		out[len(row)-1-i] = p
	}
	return out
}

func TestInARow(t *testing.T) {
	three := contract.Rule{Kind: contract.InARow, Count: 3}
	across := contract.Rule{Kind: contract.InARow, Count: 2, Across: "team"}
	for _, c := range []struct {
		name        string
		rule        contract.Rule
		row         string
		wrong, well bool
		run         int
	}{
		{"nothing yet", three, "", false, false, 0},
		{"two are not three", three, ".xx", false, false, 2},
		{"three are", three, ".xxx", true, false, 3},
		{"one that went well starts it over", three, "xx.xx", false, false, 2},
		{"it went well last", three, "xxx.", false, true, 0},
		{"one of them failing again and again is one", across, "aaaa", false, false, 4},
		{"two of them", across, "aab", true, false, 3},
		{"one that went well in between", across, "a.b", false, false, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			v := Judge(c.rule, seen(c.row))
			if v.Wrong != c.wrong || v.Well != c.well || v.Run != c.run {
				t.Errorf("got %+v", v)
			}
		})
	}
	if v := Judge(three, seen(".xxx")); !v.Since.Equal(noon.Add(time.Minute)) || !v.Last.At.Equal(noon.Add(3*time.Minute)) {
		t.Errorf("it started at %s and was last seen at %s", v.Since, v.Last.At)
	}
}

func TestKey(t *testing.T) {
	rule := contract.Rule{Kind: contract.InARow, Count: 3, Level: contract.Critical, Title: "One wording"}
	again := rule
	again.Title = "Another"
	if Key("backend", "job.run", rule, "a") != Key("backend", "job.run", again, "a") {
		t.Error("a new wording makes another problem of it")
	}
	if Key("backend", "job.run", rule, "a") == Key("backend", "job.run", rule, "b") {
		t.Error("two subjects are one problem")
	}
	rule.Across = "team"
	if Key("backend", "job.run", rule, "a") != Key("backend", "job.run", rule, "b") {
		t.Error("a rule across teams goes by the subject")
	}
}
