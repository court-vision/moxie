package rules

import (
	"testing"

	"github.com/court-vision/moxie/internal/contract"
)

func TestHolds(t *testing.T) {
	three := contract.Rule{Kind: contract.InARow, Count: 3}
	across := contract.Rule{Kind: contract.InARow, Count: 2, Across: "team"}
	for _, c := range []struct {
		rule contract.Rule
		run  Run
		want bool
	}{
		{three, Run{}, false},
		{three, Run{Failures: 2, Labels: 2}, false},
		{three, Run{Failures: 3, Labels: 1}, true},
		{across, Run{Failures: 40, Labels: 1}, false},
		{across, Run{Failures: 2, Labels: 2}, true},
	} {
		if got := Holds(c.rule, c.run); got != c.want {
			t.Errorf("%+v of %+v: %v", c.run, c.rule, got)
		}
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
	// Neither a label nor a subject is ours to word, so one must not read as a part of the other
	odd := rule
	odd.Across = ":critical x"
	rule.Across = ""
	if Key("backend", "job.run", odd, "") == Key("backend", "job.run", rule, "x:critical ") {
		t.Error("two problems have one name")
	}
}

func TestFor(t *testing.T) {
	fast := contract.Rule{Count: 9, Subjects: []string{"live-stats"}}
	slow := contract.Rule{Count: 3, Subjects: []string{"news", "playoffs"}}
	rest := contract.Rule{Count: 2}
	for subject, want := range map[string]int{"live-stats": 9, "playoffs": 3, "a new job": 2, "": 2} {
		if got := For([]contract.Rule{rest, fast, slow}, subject); len(got) != 1 || got[0].Count != want {
			t.Errorf("%q goes by %+v", subject, got)
		}
	}
	if got := For([]contract.Rule{fast}, "news"); len(got) != 0 {
		t.Errorf("a subject that no rule is for goes by %+v", got)
	}
}

func TestClash(t *testing.T) {
	across, named, plain := contract.Rule{Across: "team"}, contract.Rule{Subjects: []string{"a"}}, contract.Rule{}
	if Clash([]contract.Rule{across, plain}) != "" || Clash([]contract.Rule{named, plain}) != "" || Clash([]contract.Rule{plain, across, named}) == "" {
		t.Error("only a rule across a label and one for some subjects clash")
	}
}
