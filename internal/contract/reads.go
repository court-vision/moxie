package contract

import (
	"encoding/json"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/google/uuid"
)

// What this service answers about what it holds: its own four tables, and nothing else. Every answer says over which time it is.

// Which are the points that a question is about.
type Which struct {
	Services []string          `json:"services,omitempty" maxItems:"50" doc:"Only what these sent. Everybody's, when it is left out."`
	Metrics  []string          `json:"metrics,omitempty" maxItems:"100" doc:"Only these. All of them, when it is left out."`
	Subject  string            `json:"subject,omitempty" maxLength:"200" doc:"Only of this one."`
	Outcomes []Outcome         `json:"outcomes,omitempty" maxItems:"3" doc:"Only those that went like this."`
	Labels   map[string]string `json:"labels,omitempty" doc:"Only those with these labels."`
	Since    time.Time         `json:"since"`
	Until    *time.Time        `json:"until,omitempty" doc:"Up to here and not including it. Now, when it is left out."`
}

// AskMetrics asks what is measured, how it went over some days, and what was wrong.
type AskMetrics struct {
	Days     int      `json:"days" minimum:"1" maximum:"400" doc:"How many UTC days, today's included."`
	Services []string `json:"services,omitempty" maxItems:"50" doc:"Only what these measure."`
	Metrics  []string `json:"metrics,omitempty" maxItems:"100" doc:"Only these."`
}

// AskTotals asks how many points there were, how they went and how big they were.
type AskTotals struct {
	Which
	By        []Apart  `json:"by,omitempty" maxItems:"5" doc:"What to tell them apart by. With nothing named here or below it is one total for all of them."`
	ByLabels  []string `json:"by_labels,omitempty" maxItems:"3" doc:"And by these labels."`
	Slice     int      `json:"slice,omitempty" minimum:"60" doc:"And by slices of time, so many seconds each."`
	Of        string   `json:"of,omitempty" maxLength:"64" doc:"The number in their detail that the sizes are of. Their value, when it is left out."`
	Different string   `json:"different,omitempty" maxLength:"200" doc:"Count how many different ones of this label there are."`
	Maps      []string `json:"maps,omitempty" maxItems:"8" doc:"The maps of numbers in their detail to add up."`
}

// AskPoints asks for the points themselves.
type AskPoints struct {
	Which
	Order Order `json:"order,omitempty" doc:"The newest first, when it is left out."`
	Each  bool  `json:"each,omitempty" doc:"Only the newest of each subject."`
	Limit int   `json:"limit" minimum:"1" maximum:"1000"`
}

// Alert is something that is wrong, or was. It is this service's judgement, by a rule that a service declared, and never a point.
type Alert struct {
	ID         int64      `json:"id"`
	Kind       RuleKind   `json:"kind" doc:"Of the rule that opened it."`
	Service    string     `json:"service"`
	Metric     string     `json:"metric"`
	Subject    string     `json:"subject" doc:"Empty when the rule goes across subjects."`
	Level      Level      `json:"level"`
	Title      string     `json:"title"`
	Do         string     `json:"do"`
	Why        string     `json:"why,omitempty" doc:"Of the last failure."`
	OpenedAt   time.Time  `json:"opened_at"`
	LastAt     time.Time  `json:"last_at" doc:"When it last happened."`
	Failures   int        `json:"failures"`
	ClosedAt   *time.Time `json:"closed_at,omitempty"`
	ClosedBy   string     `json:"closed_by,omitempty" doc:"well: it went well again. rule gone: nothing measures it now."`
	Quiet      bool       `json:"quiet" doc:"A warning that came back within a day, so nobody is told again."`
	ToldOpenAt *time.Time `json:"told_open_at,omitempty" doc:"When somebody was told."`
}

// Lately is how one metric went in the last hours.
type Lately struct {
	Service     string    `json:"service"`
	Name        string    `json:"name" doc:"The metric's."`
	Unit        string    `json:"unit,omitempty"`
	OK          int64     `json:"ok"`
	Refused     int64     `json:"refused"`
	Failed      int64     `json:"failed"`
	P50         *float64  `json:"p50,omitempty"`
	P95         *float64  `json:"p95,omitempty"`
	Longest     *float64  `json:"longest,omitempty"`
	LastAt      time.Time `json:"last_at"`
	Hours       []int64   `json:"hours" doc:"How many in each hour, the oldest first."`
	FailedHours []int64   `json:"failed_hours" doc:"How many of those failed."`
}

// Now is what is going on: the last 24 hours of everything that is measured, and what is wrong at this moment.
type Now struct {
	Since    time.Time `json:"since"`
	Until    time.Time `json:"until"`
	Services []string  `json:"services" doc:"Every service that measures something, also one that said nothing lately."`
	Metrics  []Lately  `json:"metrics" doc:"The ones that had a point, by service and name."`
	Alerts   []Alert   `json:"alerts" doc:"The open ones, the newest first."`
}

// Day is one UTC day of a metric.
type Day struct {
	Day     string `json:"day" format:"date"`
	OK      int64  `json:"ok"`
	Refused int64  `json:"refused"`
	Failed  int64  `json:"failed"`
}

// Measured is a metric as its service declared it, and how it went.
type Measured struct {
	Service string     `json:"service"`
	Metric             // its name, what it is about, its unit and its rules
	GoneAt  *time.Time `json:"gone_at,omitempty" doc:"Its service no longer measures it since then."`
	LastDay string     `json:"last_day,omitempty" format:"date" doc:"The last day that it had a point, however long ago."`
	Days    []Day      `json:"days" doc:"Every day of the window, the oldest first, also one without a point."`
	OK      int64      `json:"ok"`
	Refused int64      `json:"refused"`
	Failed  int64      `json:"failed"`
	P50     *float64   `json:"p50,omitempty" doc:"Within 5%, as it is read from the daily totals."`
	P95     *float64   `json:"p95,omitempty" doc:"Within 5%, as it is read from the daily totals."`
	Longest *float64   `json:"longest,omitempty"`
}

// MetricsMeasured is what the services measure, over whole days, and what was wrong in that time.
type MetricsMeasured struct {
	Since   string     `json:"since" format:"date"`
	Until   string     `json:"until" format:"date"`
	Metrics []Measured `json:"metrics" doc:"By service and name, the ones that nobody measures any more last."`
	Alerts  []Alert    `json:"alerts" doc:"The open ones, then those that closed in the window, each the newest first."`
	Closed  int        `json:"closed" doc:"How many closed in the window, which can be more than are here."`
}

// Read is where an answer comes from.
type Read string

const (
	FromPoints Read = "points"
	FromDays   Read = "days"
)

func (Read) Schema(r huma.Registry) *huma.Schema {
	return words(r, "Read", "Where an answer comes from.", [][2]string{
		{"points", "Every point was read."},
		{"days", "There are too many of them to read, some are gone, or the daily totals say it as well: these are those. A size is within 5% then, the window is whole UTC days, and a slice of time is a day at least. What the totals don't know is left out: first, last, different, maps, and every size in an answer about some outcomes, or by outcome."},
	})
}

// Apart is something that totals can be told apart by.
type Apart string

const (
	ByService Apart = "service"
	ByMetric  Apart = "metric"
	BySubject Apart = "subject"
	ByOutcome Apart = "outcome"
	ByWhy     Apart = "why"
)

func (Apart) Schema(r huma.Registry) *huma.Schema {
	return words(r, "Apart", "Something that totals can be told apart by.", [][2]string{
		{"service", "Who sent them."},
		{"metric", "What was measured."},
		{"subject", "Which one of them: the job, the route, the check."},
		{"outcome", "How they went."},
		{"why", "Why they were refused or failed."},
	})
}

// Order is which points come first.
type Order string

const (
	Newest  Order = "newest"
	Slowest Order = "slowest"
)

func (Order) Schema(r huma.Registry) *huma.Schema {
	return words(r, "Order", "Which points come first.", [][2]string{
		{"newest", "The last ones that happened."},
		{"slowest", "The ones with the largest value."},
	})
}

// Added is a map of numbers that the points' senders put in their detail, added up.
type Added struct {
	Points int64              `json:"points" doc:"How many of the points had the map."`
	Sums   map[string]float64 `json:"sums" doc:"Each of its entries, added up over them."`
}

// Total is some points added up. Of service, metric, subject, outcome, why and labels it has those that it was asked to tell apart.
type Total struct {
	Service string            `json:"service,omitempty"`
	Metric  string            `json:"metric,omitempty"`
	Subject string            `json:"subject,omitempty"`
	Outcome Outcome           `json:"outcome,omitempty"`
	Why     string            `json:"why,omitempty"`
	Labels  map[string]string `json:"labels,omitempty"`
	At      *time.Time        `json:"at,omitempty" doc:"The start of its slice of time."`

	OK        int64            `json:"ok"`
	Refused   int64            `json:"refused"`
	Failed    int64            `json:"failed"`
	Mean      *float64         `json:"mean,omitempty"`
	P50       *float64         `json:"p50,omitempty"`
	P75       *float64         `json:"p75,omitempty"`
	P95       *float64         `json:"p95,omitempty"`
	P99       *float64         `json:"p99,omitempty"`
	Longest   *float64         `json:"longest,omitempty"`
	LastDay   string           `json:"last_day" format:"date"`
	First     *time.Time       `json:"first,omitempty" doc:"The first of the points. Not from daily totals."`
	Last      *time.Time       `json:"last,omitempty" doc:"The last of the points. Not from daily totals."`
	Different int64            `json:"different,omitempty" doc:"How many different ones of the label that was asked about."`
	Maps      map[string]Added `json:"maps,omitempty" doc:"The maps that were asked for, by name."`
}

// Totals is points added up over a window, by what they were asked to be told apart by.
type Totals struct {
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"`
	Read   Read      `json:"read"`
	Slice  int       `json:"slice,omitempty" doc:"How many seconds a slice of time is, when there are any."`
	Totals []Total   `json:"totals" doc:"The ones with the most points first, or by time when there are slices."`
}

// Kept is a point as it is kept, with who sent it.
type Kept struct {
	ID        uuid.UUID         `json:"id" format:"uuid"`
	At        time.Time         `json:"at"`
	Service   string            `json:"service"`
	Metric    string            `json:"metric"`
	Subject   string            `json:"subject"`
	Outcome   Outcome           `json:"outcome"`
	Value     *float64          `json:"value,omitempty"`
	StandsFor int               `json:"stands_for"`
	Labels    map[string]string `json:"labels,omitempty"`
	Why       string            `json:"why,omitempty"`
	Detail    json.RawMessage   `json:"detail,omitempty"`
}

// PointsKept is some of the points themselves.
type PointsKept struct {
	Since  time.Time `json:"since" doc:"How far back they were looked for: later than was asked when reading further back would have been too much."`
	Until  time.Time `json:"until"`
	Points []Kept    `json:"points"`
}
