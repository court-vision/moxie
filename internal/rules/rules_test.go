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

func TestWhatMakesItAnotherProblem(t *testing.T) {
	limit, higher := 5000.0, 6000.5
	often := contract.Rule{Kind: contract.Often, Count: 10, Of: 50, Level: contract.Warning}
	over := contract.Rule{Kind: contract.Over, Count: 10, Of: 50, Limit: &limit, Level: contract.Warning}
	silent := contract.Rule{Kind: contract.Silent, Count: 1, Hours: 26, Level: contract.Warning}
	of, much, hours := often, over, silent
	of.Of, much.Limit, hours.Hours = 60, &higher, 50
	keys := map[string]bool{}
	for _, rule := range []contract.Rule{often, of, over, much, silent, hours} {
		keys[Key("backend", "espn.move", rule, "pickup")] = true
	}
	if len(keys) != 6 {
		t.Errorf("six rules have the names %v", keys)
	}
	for rule, want := range map[*contract.Rule]string{
		&often: `backend espn.move often:10/50:"":warning "pickup"`, &much: `backend espn.move over:10/50>6000.5:"":warning "pickup"`,
		&silent: `backend espn.move silent:26h of all:"":warning ""`, // it names no subject, so it is about all of them together
	} {
		if got := Key("backend", "espn.move", *rule, "pickup"); got != want {
			t.Errorf("%s, not %s", got, want)
		}
	}
	whole := Key("backend", "espn.move", silent, "")
	if silent.Subjects = []string{""}; Key("backend", "espn.move", silent, "") == whole {
		t.Error("no subject and all of them are one problem")
	}
	silent.Subjects = []string{"pickup"}
	if got := Key("backend", "espn.move", silent, "pickup"); got != `backend espn.move silent:26h:"":warning "pickup"` {
		t.Error(got)
	}
}

func TestFor(t *testing.T) {
	fast := contract.Rule{Kind: contract.InARow, Count: 9, Subjects: []string{"live-stats"}}
	slow := contract.Rule{Kind: contract.InARow, Count: 3, Subjects: []string{"news", "playoffs"}}
	rest := contract.Rule{Kind: contract.InARow, Count: 2}
	for subject, want := range map[string]int{"live-stats": 9, "playoffs": 3, "a new job": 2, "": 2} {
		if got := For([]contract.Rule{rest, fast, slow}, subject); len(got) != 1 || got[0].Count != want {
			t.Errorf("%q goes by %+v", subject, got)
		}
	}
	if got := For([]contract.Rule{fast}, "news"); len(got) != 0 {
		t.Errorf("a subject that no rule is for goes by %+v", got)
	}
	// Each kind by itself: one that names a subject takes only the place of its own kind's
	often := contract.Rule{Kind: contract.Often, Count: 10, Of: 50}
	whole := contract.Rule{Kind: contract.Silent, Hours: 30}
	named := contract.Rule{Kind: contract.Silent, Hours: 26, Subjects: []string{"news"}}
	if got := For([]contract.Rule{rest, slow, often, whole, named}, "news"); len(got) != 4 || got[0].Count != 3 || got[1].Kind != contract.Often {
		t.Errorf("news goes by %+v", got)
	}
}

func TestClash(t *testing.T) {
	limit := 1.0
	across, named := contract.Rule{Kind: contract.InARow, Across: "team"}, contract.Rule{Kind: contract.InARow, Subjects: []string{"a"}}
	plain := contract.Rule{Kind: contract.InARow}
	often := contract.Rule{Kind: contract.Often, Count: 10, Of: 50, Subjects: []string{"a"}}
	over := contract.Rule{Kind: contract.Over, Count: 50, Of: 50, Limit: &limit}
	silent := contract.Rule{Kind: contract.Silent, Count: 1, Hours: 26}
	for _, fine := range [][]contract.Rule{{across, plain}, {named, plain}, {across, often, over, silent}, nil} {
		if clash := Clash(fine); clash != "" {
			t.Errorf("%+v: %s", fine, clash)
		}
	}
	few, noLimit, noHours, wide := often, over, silent, over
	few.Of, noLimit.Limit, noHours.Hours, wide.Across = 9, nil, 0, "team"
	for _, wrong := range [][]contract.Rule{{plain, across, named}, {few}, {noLimit}, {noHours}, {wide}} {
		if Clash(wrong) == "" {
			t.Errorf("nothing is wrong with %+v", wrong)
		}
	}
}

func TestWhatARuleLooksAt(t *testing.T) {
	limit, slow, quick := 100.0, 100.1, 100.0
	over := contract.Rule{Kind: contract.Over, Limit: &limit}
	for _, c := range []struct {
		rule           contract.Rule
		point          contract.Point
		heeds, against bool
	}{
		{contract.Rule{Kind: contract.Often}, contract.Point{Outcome: contract.OK}, true, false},
		{contract.Rule{Kind: contract.Often}, contract.Point{Outcome: contract.Refused}, false, false},
		{contract.Rule{Kind: contract.Often}, contract.Point{Outcome: contract.Failed}, true, true},
		{over, contract.Point{Outcome: contract.OK, Value: &quick}, true, false},
		{over, contract.Point{Outcome: contract.OK, Value: &slow}, true, true},
		{over, contract.Point{Outcome: contract.OK}, true, false},
		{over, contract.Point{Outcome: contract.Failed, Value: &slow}, false, false},
		{contract.Rule{Kind: contract.Silent}, contract.Point{Outcome: contract.Refused}, true, false},
		{contract.Rule{Kind: contract.Silent}, contract.Point{Outcome: contract.Failed}, true, false},
	} {
		if heeds, against := Heeds(c.rule, c.point.Outcome), Against(c.rule, c.point); heeds != c.heeds || against != c.against {
			t.Errorf("%s of %+v: %v, %v", c.rule.Kind, c.point, heeds, against)
		}
	}
}

func TestLast(t *testing.T) {
	limit := 0.05
	often := contract.Rule{Kind: contract.Often, Count: 5, Of: 20}
	over := contract.Rule{Kind: contract.Over, Count: 5, Of: 20, Limit: &limit}
	for against, want := range map[int][2]bool{0: {false, true}, 2: {false, true}, 3: {false, false}, 4: {false, false}, 5: {true, false}, 9: {true, false}} {
		l := Last{Of: 20, Against: against}
		if l.Opens(often) != want[0] || l.Ends(often) != want[1] {
			t.Errorf("%d of 20 opens %v, ends %v", against, l.Opens(often), l.Ends(often))
		}
	}
	for said, got := range map[string]string{
		"5 of the last 20 failed, the newest of them with: a timeout":          Last{Of: 20, Against: 5, Why: "a timeout"}.Said(often, "ms"),
		"5 of the last 20 failed":                                              Last{Of: 20, Against: 5}.Said(often, ""),
		"5 of the last 6 were over 0.05 usd, the newest of them at 0.0712 usd": Last{Of: 6, Against: 5, Value: 0.07123}.Said(over, "usd"),
		"5 of the last 6 were over 0.05, the newest of them at 8210":           Last{Of: 6, Against: 5, Value: 8210.4}.Said(over, ""),
	} {
		if got != said {
			t.Errorf("%q, not %q", got, said)
		}
	}
}
