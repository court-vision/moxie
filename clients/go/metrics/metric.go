package metrics

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/court-vision/typestry/go/metrics"
	"github.com/google/uuid"

	"github.com/court-vision/moxie/clients/go/internal/queue"
)

// Spec says what a metric is.
type Spec struct {
	Name    string // lower-case words with dots between, such as job.run
	About   string // what one point of it is
	Subject string // what its subjects are: job, route, check
	Unit    string // what its value is in

	// When it is a problem. Each kind by itself: a metric may have rules of several.
	Alerts []InARow // so many failures one after another
	Often  []Often  // too many among the last ones
	Over   []Over   // too many over a limit, such as slow ones
	Silent []Silent // nothing for too long
}

// Metric is one thing that a service measures. Make it with New.
type Metric struct{ name, unit string }

// New declares a metric. It panics when the proxy wouldn't take it, as regexp.MustCompile does, so that shows as the service
// starts: the proxy refuses a list with one such metric in it, and then no rule of the service is looked at.
func New(s Spec) *Metric {
	m := metrics.Metric{Name: s.Name, About: s.About, Subject: said(s.Subject), Unit: said(s.Unit)}
	m.Rules = slices.Concat(rules(s.Alerts), rules(s.Often), rules(s.Over), rules(s.Silent))
	if err := fits(m); err != nil {
		panic("metrics: " + err.Error())
	}
	if err := queue.Process.Know(m); err != nil {
		panic("metrics: " + err.Error())
	}
	return &Metric{name: s.Name, unit: s.Unit}
}

// What the contract has room for
const (
	longestName, longestAbout, longestSubject, longestUnit = 64, 300, 64, 16
	longestAcross, longestTitle, longestDo                 = 64, 120, 500
	mostSubjects, mostCounted, mostLast, mostHours         = 200, 100, 500, 14 * 24
)

var named = regexp.MustCompile(`^[a-z][a-z0-9_]*(\.[a-z0-9_]+)*$`)

func fits(m metrics.Metric) error {
	if !named.MatchString(m.Name) {
		return fmt.Errorf("%q is not a metric's name: lower-case words with dots between, such as job.run", m.Name)
	}
	short := func(what, text string, most int) error {
		if utf8.RuneCountInString(text) > most {
			return fmt.Errorf("%s: its `%s` is longer than %d characters", m.Name, what, most)
		}
		return nil
	}
	needed := func(what, text string, most int) error {
		if text == "" {
			return fmt.Errorf("%s: its `%s` is missing", m.Name, what)
		}
		return short(what, text, most)
	}
	wrong := []error{short("name", m.Name, longestName), needed("about", m.About, longestAbout),
		short("subject", or(m.Subject), longestSubject), short("unit", or(m.Unit), longestUnit)}
	across, some := false, false
	for _, rule := range m.Rules {
		if rule.Kind == metrics.RuleKindInARow {
			across, some = across || rule.Across != nil, some || len(rule.Subjects) > 0
		}
		wrong = append(wrong, short("across", or(rule.Across), longestAcross), needed("title", rule.Title, longestTitle),
			needed("do", rule.Do, longestDo))
		between := func(what string, n, most int) {
			if n < 1 || n > most {
				wrong = append(wrong, fmt.Errorf("%s: a rule's `%s` is 1 to %d", m.Name, what, most))
			}
		}
		between("count", rule.Count, mostCounted)
		if rule.Of != nil {
			between("of", *rule.Of, mostLast)
			if *rule.Of < rule.Count {
				wrong = append(wrong, fmt.Errorf("%s: a rule about the last ones looks at (`of`) as many as it counts, or more", m.Name))
			}
		}
		if rule.Limit != nil && (math.IsNaN(*rule.Limit) || math.IsInf(*rule.Limit, 0)) {
			wrong = append(wrong, fmt.Errorf("%s: a rule's `limit` is a number", m.Name))
		}
		if rule.Hours != nil {
			between("hours", *rule.Hours, mostHours)
		}
		if rule.Level != Warning && rule.Level != Critical {
			wrong = append(wrong, fmt.Errorf("%s: a rule's level is Warning or Critical", m.Name))
		}
		if len(rule.Subjects) > mostSubjects {
			wrong = append(wrong, fmt.Errorf("%s: a rule is for %d subjects at most. One without any is for all the others", m.Name, mostSubjects))
		}
	}
	if across && some {
		wrong = append(wrong, fmt.Errorf("%s: a rule across a label and a rule for some subjects can't be on one metric", m.Name))
	}
	return errors.Join(wrong...)
}

// OK: it went as it should.
func (m *Metric) OK(more ...More) { m.add(metrics.OutcomeOk, "", more) }

// Refused is a normal no. It is counted, and no rule takes it for a failure.
func (m *Metric) Refused(why string, more ...More) { m.add(metrics.OutcomeRefused, why, more) }

// Failed: it went wrong. This is sent at once.
func (m *Metric) Failed(why string, more ...More) { m.add(metrics.OutcomeFailed, why, more) }

func (m *Metric) add(outcome metrics.Outcome, why string, more []More) {
	defer func() { // what is measured must never notice that it is
		if odd := recover(); odd != nil {
			slog.Error("metric_not_recorded", "metric", m.name, "error", fmt.Sprint(odd))
		}
	}()
	p := point{Point: Point{Metric: m.name, Outcome: outcome, At: time.Now(), Why: said(why)}}
	for _, say := range more {
		if say != nil {
			say(&p)
		}
	}
	if year := p.At.Year(); year < 1 || year > 9999 {
		slog.Error("metric_not_recorded", "metric", m.name, "error", "its time isn't one")
		return
	}
	p.At = p.At.UTC()
	if p.once == "" {
		p.ID = uuid.NewString()
	} else {
		p.ID = uuid.NewSHA1(onces, []byte(m.name+" "+string(outcome)+" "+p.once)).String()
	}
	add(&p.Point)
}

// The same in every client, so what is said once is said once whoever says it.
var onces = uuid.MustParse("6f0c3b0e-3d0b-5c0a-9a52-6d0d1b7b5a11")

type point struct {
	Point
	once string
}

// More is what else there is to say of a point.
type More func(*point)

// On says which subject the point is of: the job, the route, the check.
func On(subject string) More { return func(p *point) { p.Subject = said(subject) } }

// Value is the point's one number, in the metric's unit. One that isn't a number is left out.
func Value(v float64) More {
	return func(p *point) {
		if !math.IsNaN(v) && !math.IsInf(v, 0) {
			p.Value = &v
		}
	}
}

// Took is a value in milliseconds.
func Took(d time.Duration) More { return Value(float64(d.Microseconds()) / 1000) }

// Label is something else to tell points apart by: an id, or one of a small set. Nil leaves it out.
func Label(name string, value any) More {
	return func(p *point) {
		text, is := plain(value)
		if !is {
			return
		}
		if p.Labels == nil {
			p.Labels = map[string]string{}
		}
		p.Labels[name] = text
	}
}

// plain is a label's value as text: what a pointer points to, and nothing for nil.
func plain(value any) (string, bool) {
	v := reflect.ValueOf(value)
	for v.Kind() == reflect.Pointer && !v.IsNil() {
		if hasWords(v.Interface()) {
			break
		}
		v = v.Elem()
	}
	if !v.IsValid() || (v.Kind() == reflect.Pointer && v.IsNil()) {
		return "", false
	}
	if v.CanFloat() && !hasWords(v.Interface()) {
		return strconv.FormatFloat(v.Float(), 'f', -1, v.Type().Bits()), true // as the other clients have it, and not 1e+06
	}
	return fmt.Sprint(v.Interface()), true
}

// hasWords says whether a value writes itself.
func hasWords(value any) bool {
	switch value.(type) {
	case fmt.Formatter, fmt.Stringer, error:
		return true
	}
	return false
}

// Detail is anything that helps to look into it. Nothing reads it, and it holds ids, never names.
func Detail(detail any) More {
	return func(p *point) {
		raw, err := json.Marshal(detail)
		if err != nil { // JSON has no words for it
			raw, _ = json.Marshal(cut(fmt.Sprintf("%+v", detail), 2000))
		}
		if string(raw) != "null" {
			p.Detail = raw
		}
	}
}

// At is when it happened, where that isn't now.
func At(when time.Time) More { return func(p *point) { p.Point.At = when } }

// Once makes the point count once, however often it is sent: the proxy keeps one of those that say the same, for the same
// metric and outcome, on the same day (UTC, by its time). So how many people did something can be counted without saying who.
func Once(text string) More { return func(p *point) { p.once = text } }

// Why says why a check isn't so, where its value doesn't.
func Why(why string) More { return func(p *point) { p.Point.Why = said(why) } }

// CheckSpec says what a check is.
type CheckSpec struct {
	Name, About   string
	Subject, Unit string
	Level         Level
	Do            string // what to do about it
	Title         string // what is wrong. Left out, it is made of About
	InARowOf      int    // how many failures in a row are an alert. Left out, it is the first
}

// Check is something that should be true. Make it with NewCheck.
type Check struct{ metric *Metric }

// NewCheck declares a check: a metric whose first failure is an alert, or a few in a row. It panics as New does.
func NewCheck(s CheckSpec) *Check {
	if s.Title == "" && s.About != "" {
		first, size := utf8.DecodeRuneInString(s.About)
		s.Title = cut("Not so: "+strings.ToLower(string(first))+s.About[size:], longestTitle)
	}
	return &Check{New(Spec{Name: s.Name, About: s.About, Subject: s.Subject, Unit: s.Unit, Alerts: []InARow{
		{Count: max(1, s.InARowOf), Level: s.Level, Title: s.Title, Do: s.Do}}})}
}

// Is records whether it is so, and hands that back, so it can stand in an if. Its Value is the number it went by.
func (c *Check) Is(so bool, more ...More) bool {
	if so {
		c.metric.OK(append(slices.Clone(more), func(p *point) { p.Point.Why = nil })...)
		return so
	}
	c.metric.Failed("", append(slices.Clone(more), func(p *point) {
		switch {
		case p.Point.Why != nil:
		case p.Value != nil:
			p.Point.Why = said("saw " + strconv.FormatFloat(*p.Value, 'g', 6, 64))
		default:
			p.Point.Why = said("it isn't so")
		}
	})...)
	return so
}

func said(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

func or(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}

// cut keeps the start of a text that is too long.
func cut(text string, most int) string {
	if utf8.RuneCountInString(text) <= most {
		return text
	}
	return string([]rune(text)[:most-1]) + "…"
}
