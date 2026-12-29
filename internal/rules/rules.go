// Package rules says whether a metric is a problem, from its latest points. It reads no clock and no table.
package rules

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/court-vision/moxie/internal/contract"
)

// For is the rules that a subject goes by: of each kind the ones that name it, or else the ones that name nobody. A rule for
// silence that names nobody is about all the subjects together, so it stands whatever the others name.
func For(all []contract.Rule, subject string) []contract.Rule {
	var out []contract.Rule
	for _, rule := range all {
		named := slices.ContainsFunc(all, func(r contract.Rule) bool {
			return r.Kind == rule.Kind && r.Kind != contract.Silent && slices.Contains(r.Subjects, subject)
		})
		if slices.Contains(rule.Subjects, subject) || (len(rule.Subjects) == 0 && !named) {
			out = append(out, rule)
		}
	}
	return out
}

// Clash says what is wrong with a metric's rules, by themselves or together, or nothing. A rule that goes across a label counts
// the failures of every subject, so no subject can have a rule of its own beside it.
func Clash(all []contract.Rule) string {
	across, named := false, false
	for _, rule := range all {
		switch {
		case rule.Kind == contract.InARow:
			across, named = across || rule.Across != "", named || len(rule.Subjects) > 0
		case rule.Across != "":
			return "only failures in a row can go across a label"
		case rule.Kind == contract.Silent && rule.Hours == 0:
			return "a rule for silence needs its `hours`"
		case rule.Kind != contract.Silent && rule.Of < rule.Count:
			return "a rule about the last ones needs to look at (`of`) as many as it counts, or more"
		case rule.Kind == contract.Over && rule.Limit == nil:
			return "a rule about a value needs its `limit`"
		}
	}
	if across && named {
		return "a rule across a label and a rule for some subjects can't be on one metric"
	}
	return ""
}

// Heeds says whether a rule looks at what ended like this. A normal no is only a sign that something still runs.
func Heeds(rule contract.Rule, outcome contract.Outcome) bool {
	switch rule.Kind {
	case contract.Silent:
		return true
	case contract.Over: // a slow failure is a failure, which the other rules are about
		return outcome == contract.OK
	default:
		return outcome != contract.Refused
	}
}

// Against says whether a point is one of those that a rule counts.
func Against(rule contract.Rule, p contract.Point) bool {
	switch rule.Kind {
	case contract.Silent:
		return false
	case contract.Over:
		return p.Outcome == contract.OK && p.Value != nil && *p.Value > *rule.Limit
	default:
		return p.Outcome == contract.Failed
	}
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

// Last is how the last ones went, for a rule that counts among them.
type Last struct {
	Of      int // how many there were to look at
	Against int
	At      time.Time // the newest of them all
	Since   time.Time // the first of those against
	Newest  time.Time // the newest of those against
	Why     string    // of that one
	Value   float64   // of that one
}

// Opens says whether so many of them are a problem.
func (l Last) Opens(rule contract.Rule) bool { return l.Against >= rule.Count }

// Ends says whether an open problem is over: only once there are half as many, or one that is right at the count would come and
// go with every point.
func (l Last) Ends(rule contract.Rule) bool { return l.Against <= rule.Count/2 }

// Said is what an alert says of them.
func (l Last) Said(rule contract.Rule, unit string) string {
	said := fmt.Sprintf("%d of the last %d ", l.Against, l.Of)
	if rule.Kind == contract.Over {
		return said + fmt.Sprintf("were over %s, the newest of them at %s", amount(*rule.Limit, unit), amount(l.Value, unit))
	}
	if l.Why == "" {
		return said + "failed"
	}
	return said + "failed, the newest of them with: " + l.Why
}

// amount is a value as somebody reads it: 8210 ms, 0.0213 usd.
func amount(value float64, unit string) string {
	text := strconv.FormatFloat(value, 'g', 3, 64)
	if math.Abs(value) >= 100 {
		text = strconv.FormatFloat(value, 'f', 0, 64)
	}
	return strings.TrimSuffix(text+" "+unit, " ")
}

// Subject is what the rule goes by: a point's own subject, or all of them together.
func Subject(rule contract.Rule, subject string) string {
	if rule.Across != "" || (rule.Kind == contract.Silent && len(rule.Subjects) == 0) {
		return ""
	}
	return subject
}

// Key names one problem. While it is open, more of the same only adds to it. How the rule is worded isn't part of it. The kind of
// the rule is its third word, up to the colon, and the store and the ops dashboard read it there.
func Key(service, metric string, rule contract.Rule, subject string) string {
	many := strconv.Itoa(rule.Count)
	switch rule.Kind {
	case contract.Often:
		many += "/" + strconv.Itoa(rule.Of)
	case contract.Over:
		many += "/" + strconv.Itoa(rule.Of) + ">" + strconv.FormatFloat(*rule.Limit, 'g', -1, 64)
	case contract.Silent:
		many = strconv.Itoa(rule.Hours) + "h"
		if len(rule.Subjects) == 0 { // and a rule for what has no subject is another one
			many += " of all"
		}
	}
	return fmt.Sprintf("%s %s %s:%s:%q:%s %q", service, metric, rule.Kind, many, rule.Across, rule.Level, Subject(rule, subject))
}
