// Package rules says whether a metric is a problem, from its latest points. It reads no clock and no table.
package rules

import (
	"fmt"
	"time"

	"github.com/court-vision/moxie/internal/contract"
)

// Seen is a point as a rule sees it.
type Seen struct {
	At     time.Time
	Failed bool
	// Label is the point's value of the label that the rule goes across.
	Label string
	Why   string
}

// Verdict is what a rule makes of a metric. Neither Wrong nor Well: not enough of a problem yet.
type Verdict struct {
	Wrong bool // the rule holds
	Well  bool // the last thing that happened went well
	Since time.Time
	Last  Seen
	Run   int // how many failures there were in a row
}

// Judge reads a metric's points, newest first and without the refused ones.
func Judge(rule contract.Rule, latest []Seen) Verdict {
	if len(latest) == 0 {
		return Verdict{}
	}
	v := Verdict{Last: latest[0], Well: !latest[0].Failed}
	labels := map[string]bool{}
	for _, p := range latest {
		if !p.Failed {
			break
		}
		v.Run++
		v.Since = p.At
		labels[p.Label] = true
	}
	if rule.Across != "" {
		v.Wrong = len(labels) >= rule.Count
	} else {
		v.Wrong = v.Run >= rule.Count
	}
	return v
}

// Reads is how many of the latest points a rule needs to see.
func Reads(rule contract.Rule) int {
	if rule.Across != "" {
		return max(200, rule.Count*20) // one of them may fail many times before the next one does
	}
	return rule.Count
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
	return fmt.Sprintf("%s %s %s:%d:%s:%s %s", service, metric, rule.Kind, rule.Count, rule.Across, rule.Level, Subject(rule, subject))
}
