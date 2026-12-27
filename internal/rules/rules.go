// Package rules says whether a metric is a problem, from its latest failures. It reads no clock and no table.
package rules

import (
	"fmt"
	"slices"
	"time"

	"github.com/court-vision/moxie/internal/contract"
)

// For is the rules that a subject goes by: the ones that name it, or else the ones that name nobody.
func For(all []contract.Rule, subject string) []contract.Rule {
	var named, others []contract.Rule
	for _, rule := range all {
		switch {
		case len(rule.Subjects) == 0:
			others = append(others, rule)
		case slices.Contains(rule.Subjects, subject):
			named = append(named, rule)
		}
	}
	if len(named) > 0 {
		return named
	}
	return others
}

// Clash says what is wrong with a metric's rules together, or nothing. A rule that goes across a label counts the failures of
// every subject, so no subject can have a rule of its own beside it.
func Clash(all []contract.Rule) string {
	across := slices.ContainsFunc(all, func(r contract.Rule) bool { return r.Across != "" })
	named := slices.ContainsFunc(all, func(r contract.Rule) bool { return len(r.Subjects) > 0 })
	if across && named {
		return "a rule across a label and a rule for some subjects can't be on one metric"
	}
	return ""
}

// Run is a metric's failures since it last went well.
type Run struct {
	Failures int
	Labels   int // how many different ones there are of the label that the rule goes across
	Since    time.Time
}

// Holds says whether a run is long enough to be a problem.
func Holds(rule contract.Rule, run Run) bool {
	if rule.Across != "" {
		return run.Labels >= rule.Count
	}
	return run.Failures >= rule.Count
}

// Subject is what the rule goes by: a point's own subject, or all of them together.
func Subject(rule contract.Rule, subject string) string {
	if rule.Across != "" {
		return ""
	}
	return subject
}

// Key names one problem. While it is open, more of the same only adds to it. How the rule is worded isn't part of it.
func Key(service, metric string, rule contract.Rule, subject string) string {
	return fmt.Sprintf("%s %s %s:%d:%q:%s %q", service, metric, rule.Kind, rule.Count, rule.Across, rule.Level, Subject(rule, subject))
}
