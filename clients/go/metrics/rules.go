package metrics

import (
	"slices"

	"github.com/court-vision/typestry/go/metrics"
)

// Each kind of rule has a Title, which is what is wrong in a few words, and says in Do what to do about it: an alert that can't
// say so is noise. Its Subjects are the ones it is for. A rule without any is for those that no other rule of its kind names.

// InARow is an alert once so many have failed one after another.
type InARow struct {
	Count     int
	Level     Level
	Title, Do string

	// Across names a label: the failures then have to come from so many different ones of it, whatever their subject.
	Across   string
	Subjects []string
}

func (r InARow) rule() metrics.Rule {
	return metrics.Rule{Kind: metrics.RuleKindInARow, Count: r.Count, Level: r.Level, Title: r.Title, Do: r.Do, Across: said(r.Across),
		Subjects: sorted(r.Subjects)}
}

// Often is an alert once so many of the last ones have failed, whatever went well in between. It closes once there are half as
// many. A refusal isn't one of them, and neither is what is more than a week ago.
type Often struct {
	Count, Of int
	Level     Level
	Title, Do string
	Subjects  []string
}

func (r Often) rule() metrics.Rule {
	return metrics.Rule{Kind: metrics.RuleKindOften, Count: r.Count, Of: &r.Of, Level: r.Level, Title: r.Title, Do: r.Do,
		Subjects: sorted(r.Subjects)}
}

// Over is an alert once so many of the last ones that went well had a value over Limit, in the metric's unit: it works, and it
// is slow. It closes once there are half as many.
type Over struct {
	Limit     float64
	Count, Of int
	Level     Level
	Title, Do string
	Subjects  []string
}

func (r Over) rule() metrics.Rule {
	return metrics.Rule{Kind: metrics.RuleKindOver, Limit: &r.Limit, Count: r.Count, Of: &r.Of, Level: r.Level, Title: r.Title,
		Do: r.Do, Subjects: sorted(r.Subjects)}
}

// Silent is an alert once nothing has come for so many hours, not even a failure: it no longer runs. The next one closes it. It
// is for what runs all year, and what runs once a day needs more than 24. Without Subjects it is about all of them together.
type Silent struct {
	Hours     int
	Level     Level
	Title, Do string
	Subjects  []string
}

func (r Silent) rule() metrics.Rule {
	return metrics.Rule{Kind: metrics.RuleKindSilent, Count: 1, Hours: &r.Hours, Level: r.Level, Title: r.Title, Do: r.Do,
		Subjects: sorted(r.Subjects)}
}

func rules[R interface{ rule() metrics.Rule }](of []R) []metrics.Rule {
	var out []metrics.Rule
	for _, one := range of {
		out = append(out, one.rule())
	}
	return out
}

// sorted is nil for none, which leaves them out.
func sorted(subjects []string) []string { return slices.Sorted(slices.Values(subjects)) }
