// Package rules says whether a metric is a problem, from its latest failures. It reads no clock and no table.
package rules

import (
	"fmt"
	"time"

	"github.com/court-vision/moxie/internal/contract"
)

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
