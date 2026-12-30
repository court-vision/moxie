// Package contract is what the other services say to this one, and what it answers. The types here are the only place
// those messages are written: `moxie contract` writes the OpenAPI document that the type registry makes every
// client's types from.
package contract

import (
	"encoding/json"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
)

// Outcome is how the thing that a point is about went.
type Outcome string

const (
	OK      Outcome = "ok"
	Refused Outcome = "refused"
	Failed  Outcome = "failed"
)

func (Outcome) Schema(r huma.Registry) *huma.Schema {
	return words(r, "Outcome", "How the thing that a point is about went.", [][2]string{
		{"ok", "It went as it should."},
		{"refused", "A normal no. It is kept and counted, and no rule takes it for a failure."},
		{"failed", "It went wrong. The rules count these."},
	})
}

// Level is how loud an alert is.
type Level string

const (
	Warning  Level = "warning"
	Critical Level = "critical"
)

func (Level) Schema(r huma.Registry) *huma.Schema {
	return words(r, "Level", "How loud an alert is.", [][2]string{
		{"warning", "Something to look at. It waits for the morning's email."},
		{"critical", "Something to stop for. It is sent at once, and so is the word that it recovered."},
	})
}

// RuleKind is what a rule looks for.
type RuleKind string

const (
	InARow RuleKind = "in_a_row"
	Often  RuleKind = "often"
	Over   RuleKind = "over"
	Silent RuleKind = "silent"
)

func (RuleKind) Schema(r huma.Registry) *huma.Schema {
	return words(r, "RuleKind", "What a rule looks for.", [][2]string{
		{"in_a_row", "So many failures one after another, with nothing that went well in between."},
		{"often", "So many failures among the last ones, whatever went well in between. It is over once there are half as many."},
		{"over", "So many of the last ones that went well had a value over a limit: it works, and it is slow. It is over once there are half as many."},
		{"silent", "Nothing for so many hours, not even a failure: it no longer runs. The next one ends it."},
	})
}

// Point is one thing that happened.
type Point struct {
	ID        uuid.UUID         `json:"id" format:"uuid" doc:"The sender makes it up, so a batch that is sent twice is kept once."`
	At        time.Time         `json:"at" doc:"When it happened, not when it was sent."`
	Metric    string            `json:"metric" pattern:"^[a-z][a-z0-9_]*(\\.[a-z0-9_]+)*$" maxLength:"64" doc:"What was measured, such as job.run."`
	Subject   string            `json:"subject,omitempty" doc:"Which one of them: the job, the route, the check. One of a small set."`
	Outcome   Outcome           `json:"outcome"`
	Value     *float64          `json:"value,omitempty" doc:"The one number, in the metric's unit."`
	StandsFor int               `json:"stands_for,omitempty" minimum:"1" maximum:"1000000" doc:"How many it counts for, when the sender was asked to send only a share. 1 when it is left out."`
	Labels    map[string]string `json:"labels,omitempty" doc:"What else to tell points apart by. Ids and small sets, never a name or an address."`
	Why       string            `json:"why,omitempty" doc:"Why it was refused or failed, in a line."`
	Detail    json.RawMessage   `json:"detail,omitempty" doc:"Anything that helps to look into it. It is kept as it came. Nothing here goes by it. Whoever reads the totals can have an entry that is a map of numbers added up, by its name."`
}

// Points is a batch of them, from one service.
type Points struct {
	Service string  `json:"service" pattern:"^[a-z][a-z0-9-]*$" maxLength:"40" doc:"Who sends it."`
	Points  []Point `json:"points" minItems:"1" maxItems:"5000"`
}

// Pace is how to send from now on. It comes with every answer, so how often every service sends is changed here.
type Pace struct {
	GatherMS int                `json:"gather_ms" doc:"How long to gather points before sending them."`
	Full     int                `json:"full" doc:"How many make a batch that doesn't wait."`
	Hold     int                `json:"hold" doc:"How many to hold at most, while nothing takes them."`
	Shares   map[string]float64 `json:"shares,omitempty" doc:"By metric, what share of its successes to send, where that isn't all of them. Everything else is always sent."`
}

// PointsTaken says that a batch is saved. The sender may let go of it.
type PointsTaken struct {
	Saved   int      `json:"saved"`
	Known   int      `json:"known" doc:"How many were here already, from a batch whose answer got lost."`
	LeftOut int      `json:"left_out" doc:"How many were too old to keep, or from the future."`
	Unsaid  []string `json:"unsaid,omitempty" doc:"Metrics in it that the service hasn't said anything about, so no rule was checked. Say what they are."`
	Pace    Pace     `json:"pace"`
}

// Rule says when a metric is a problem, and what to do about it.
type Rule struct {
	Kind     RuleKind `json:"kind"`
	Count    int      `json:"count" minimum:"1" maximum:"100" doc:"How many make a problem: in a row, or for often and over among the last ones. 1 for silent."`
	Of       int      `json:"of,omitempty" minimum:"1" maximum:"500" doc:"For often and over: how many of the last ones are looked at, a week back at most. One that was refused isn't among them."`
	Limit    *float64 `json:"limit,omitempty" doc:"For over: the most that a value should be, in the metric's unit."`
	Hours    int      `json:"hours,omitempty" minimum:"1" maximum:"336" doc:"For silent: how long nothing may come."`
	Across   string   `json:"across,omitempty" maxLength:"64" doc:"For in_a_row: a label. The failures then have to come from so many different ones of it, whatever their subject. Left out, each subject is looked at by itself."`
	Subjects []string `json:"subjects,omitempty" maxItems:"200" doc:"Which subjects it is for. A rule that names none is for every subject that no other rule of its kind names, and one for silence that names none is for all of them together. A metric with a rule that goes across a label has no other in_a_row that names any."`
	Level    Level    `json:"level"`
	Title    string   `json:"title" minLength:"1" maxLength:"120" doc:"What is wrong, in a few words."`
	Do       string   `json:"do" minLength:"1" maxLength:"500" doc:"What to do about it. An alert that can't say so is noise."`
}

// Metric is one thing that a service measures.
type Metric struct {
	Name    string `json:"name" pattern:"^[a-z][a-z0-9_]*(\\.[a-z0-9_]+)*$" maxLength:"64"`
	About   string `json:"about" minLength:"1" maxLength:"300" doc:"What one point of it is."`
	Subject string `json:"subject,omitempty" maxLength:"64" doc:"What its subjects are: job, route, check."`
	Unit    string `json:"unit,omitempty" maxLength:"16" doc:"What its value is in: ms, rows, usd."`
	Rules   []Rule `json:"rules,omitempty"`
}

// Metrics is everything that a service measures. It says so when it starts.
type Metrics struct {
	Service string   `json:"service" pattern:"^[a-z][a-z0-9-]*$" maxLength:"40"`
	Metrics []Metric `json:"metrics" maxItems:"500"`
	Adds    bool     `json:"adds,omitempty" doc:"These come on top of what the service said before. Left out, they are all of them, and one that is missing is no longer measured."`
}

// MetricsKnown says that the list is saved.
type MetricsKnown struct {
	Pace Pace `json:"pace"`
}

// Job is work of this service that comes round by the calendar. Nothing here keeps a clock: whoever keeps the calendar has it
// run when it is due, and is told when that is again.
type Job string

const (
	Morning Job = "metrics-morning"
	CleanUp Job = "metrics-clean-up"
	Silence Job = "metrics-silence"
)

func (Job) Schema(r huma.Registry) *huma.Schema {
	said := words(r, "Job", "Work that comes round by the calendar.", [][2]string{
		{"metrics-morning", "One email with the warnings that nobody has heard of yet. None when there are none."},
		{"metrics-clean-up", "The points of the days that are too long ago go. The daily totals stay."},
		{"metrics-silence", "Something may have been silent for too long: it is due when the first one can be. Not among the timers while no metric has a rule for that."},
	})
	// The calendar has to know the job before the first metric with such a rule is declared
	r.Map()["Job"].Extensions["x-readers-first"] = []string{string(Silence)}
	return said
}

// Timer says when a job comes round.
type Timer struct {
	Job   Job       `json:"job"`
	DueAt time.Time `json:"due_at"`
}

// Timers is every job there is.
type Timers struct {
	Timers []Timer `json:"timers"`
}

// JobDone says that a job ran. Running one twice does no harm.
type JobDone struct {
	Did   string    `json:"did" doc:"What came of it, in a few words, for a log."`
	DueAt time.Time `json:"due_at" doc:"When it comes round again."`
}

// words gives a set of words a name of its own in the contract, and says what each means.
func words(r huma.Registry, name, about string, each [][2]string) *huma.Schema {
	if _, there := r.Map()[name]; !there {
		s := &huma.Schema{Type: huma.TypeString, Description: about}
		var means []string // what each word means, in the same order
		for _, w := range each {
			s.Enum = append(s.Enum, w[0])
			means = append(means, w[1])
		}
		s.Extensions = map[string]any{"x-enum-descriptions": means}
		s.PrecomputeMessages()
		r.Map()[name] = s
	}
	return &huma.Schema{Ref: "#/components/schemas/" + name}
}
