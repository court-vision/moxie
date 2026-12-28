// Package queue holds what a service measured until the metrics proxy has it.
//
// The proxy sets the pace: every answer says how long to gather points, how many make a batch that doesn't wait, how many to
// hold while nothing takes them, and what share of a metric's successes to send. FirstPace is for before the first answer.
// How long to wait between tries stays here, since it matters when nothing answers.
package queue

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/court-vision/typestry/go/metrics"
	"github.com/google/uuid"
)

// FirstPace is how to send until the proxy says.
var FirstPace = metrics.Pace{GatherMs: 5000, Full: 500, Hold: 5000}

// Waits is how long to wait between tries. The last one is for every try after.
var Waits = []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second, 40 * time.Second, time.Minute}

// Timeout is how long one try may take.
const Timeout = 20 * time.Second

var lost = metrics.Metric{
	Name: "metrics.lost", About: "Points that were let go of because nothing took them for too long", Unit: ptr("points"),
	Rules: []metrics.Rule{{Kind: metrics.RuleKindInARow, Count: 1, Level: metrics.LevelWarning, Title: "Some metrics were lost",
		Do: "The totals of that time are too low. See what kept the metrics proxy from answering."}},
}

// Refused is an answer that trying again won't change.
type Refused struct{ Why string }

func (r Refused) Error() string { return r.Why }

// Post sends a body to one of the proxy's paths and returns the answer's. An error that isn't Refused is worth another try.
type Post func(path string, body []byte) ([]byte, error)

// Queue is one service's. A process has one, Process.
type Queue struct {
	Waits []time.Duration

	mu       sync.Mutex
	changed  chan struct{} // closed, and made anew, when something changed that somebody may wait for
	known    map[string]metrics.Metric
	log      *slog.Logger
	post     Post
	service  string
	pace     metrics.Pace
	points   []*metrics.Point
	sending  int // how many at its front are on their way
	lost     int // let go of, and not told yet
	everLost int
	flushes  int // how many wait for it all to be sent
	toSay    map[string]bool
	saidAll  bool // whether the whole list was said since the start
	urgent   bool
	stopping bool
	running  chan struct{} // closed when the goroutine that sends has ended, and nil while there is none
}

// Process is the queue of this process.
var Process = New()

func New() *Queue {
	return &Queue{
		Waits: Waits, changed: make(chan struct{}), known: map[string]metrics.Metric{lost.Name: lost}, log: slog.Default(),
		pace: FirstPace, toSay: map[string]bool{},
	}
}

// What a service does

// Start keeps and sends what is measured from now on.
func (q *Queue) Start(service string, post Post, log *slog.Logger) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.service, q.post, q.log, q.stopping = service, post, log, false
	q.toSay, q.saidAll = map[string]bool{}, false
	for name := range q.known {
		q.toSay[name] = true
	}
	q.wake()
}

// Stop sends what there is, once, and keeps nothing more.
func (q *Queue) Stop(timeout time.Duration) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.stopping = true
	q.tell()
	if running := q.running; running != nil {
		q.mu.Unlock()
		select {
		case <-running:
		case <-time.After(timeout):
		}
		q.mu.Lock()
	}
	if left := len(q.points); left > 0 {
		q.log.Warn("metrics_left_at_the_end", "points", left)
		q.everLost += left
	}
	q.post, q.points = nil, nil
	q.sending = 0 // an answer may still come, and then there is nothing of it left to let go of
	q.tell()
}

// Flush sends what there is without waiting for more, and says whether it was all taken in that time.
func (q *Queue) Flush(timeout time.Duration) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.points) == 0 {
		return true
	}
	last, before := q.points[len(q.points)-1], q.everLost
	q.flushes++
	q.tell()
	left := q.waitFor(timeout, func() bool { return !slices.Contains(q.points, last) })
	q.flushes--
	return left && q.everLost == before
}

// Know adds to what the service measures.
func (q *Queue) Know(metric metrics.Metric) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if was, known := q.known[metric.Name]; known {
		if !reflect.DeepEqual(was, metric) {
			return fmt.Errorf("%s is declared twice, and not the same", metric.Name)
		}
		return nil
	}
	q.known[metric.Name] = metric
	if q.post != nil {
		q.toSay[metric.Name] = true
		q.tell()
		q.wake()
	}
	return nil
}

// Sends says whether what is measured now goes anywhere.
func (q *Queue) Sends() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.post != nil
}

// Add keeps a point until it is sent.
func (q *Queue) Add(point *metrics.Point) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.post == nil {
		return
	}
	if share, asked := q.pace.Shares[point.Metric]; asked && share < 1 && point.Outcome == metrics.OutcomeOk {
		// By the id, so that what is said again is sent again or left out again, and stands for as many
		sent, more := chances(point.ID)
		if share <= 0 || sent >= share {
			return
		}
		standsFor := int(1 / share)
		if more < 1/share-float64(standsFor) {
			standsFor++
		}
		point.StandsFor = &standsFor
	}
	q.points = append(q.points, point)
	if len(q.points) > q.pace.Hold {
		q.letGo()
	}
	if point.Outcome == metrics.OutcomeFailed {
		q.urgent = true
	}
	if q.urgent || len(q.points) >= q.pace.Full {
		q.tell()
	}
	q.wake()
}

// chances are two numbers from 0 to 1 that an id comes to: its first six bytes and its last six, which are by chance in any id.
func chances(id string) (first, last float64) {
	of := uuid.MustParse(id)
	part := func(bytes []byte) float64 {
		var n uint64
		for _, b := range bytes {
			n = n<<8 | uint64(b)
		}
		return float64(n) / (1 << 48)
	}
	return part(of[:6]), part(of[10:])
}

// letGo makes room: the oldest that isn't a failure goes, and is counted.
func (q *Queue) letGo() {
	waiting := q.points[q.sending:] // those before it are on their way
	if len(waiting) == 0 {
		return
	}
	i := max(0, slices.IndexFunc(waiting, func(p *metrics.Point) bool { return p.Outcome != metrics.OutcomeFailed }))
	q.points = slices.Delete(q.points, q.sending+i, q.sending+i+1)
	q.lost++
	q.everLost++
}

// tell wakes whoever waits for something to change.
func (q *Queue) tell() {
	close(q.changed)
	q.changed = make(chan struct{})
}

// waitFor waits until it is so or the time is up, and says whether it is. The lock is let go of meanwhile.
func (q *Queue) waitFor(most time.Duration, so func() bool) bool {
	up := time.NewTimer(most)
	defer up.Stop()
	for !so() {
		changed := q.changed
		q.mu.Unlock()
		select {
		case <-changed:
			q.mu.Lock()
		case <-up.C:
			q.mu.Lock()
			return so()
		}
	}
	return true
}

// The goroutine. It starts with the first thing to send and ends with the last.

func (q *Queue) wake() {
	if q.running == nil && !q.stopping {
		q.running = make(chan struct{})
		go q.run()
	}
}

func (q *Queue) run() {
	q.mu.Lock()
	defer q.mu.Unlock()
	defer func() {
		close(q.running)
		q.running = nil
	}()
	for tries := 0; len(q.points) > 0 || len(q.toSay) > 0; {
		if tries > 0 {
			q.waitFor(q.Waits[min(tries, len(q.Waits))-1], func() bool { return q.stopping })
		} else if len(q.toSay) == 0 {
			q.waitFor(time.Duration(q.pace.GatherMs)*time.Millisecond, func() bool {
				return q.stopping || q.urgent || q.flushes > 0 || len(q.toSay) > 0 || len(q.points) >= q.pace.Full
			})
		}
		last := q.stopping
		if q.post == nil {
			return
		}
		switch {
		case q.say() && q.send():
			tries = 0
		case last:
			return
		default:
			tries++
		}
	}
}

// say tells the proxy what this service measures, if there is something that it hasn't been told.
func (q *Queue) say() bool {
	if len(q.toSay) == 0 {
		return true
	}
	message := metrics.Metrics{Service: q.service, Metrics: []metrics.Metric{}}
	names := make([]string, 0, len(q.toSay))
	for name := range q.toSay {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		message.Metrics = append(message.Metrics, q.known[name])
	}
	if q.saidAll {
		message.Adds = ptr(true)
	}
	var answer metrics.MetricsKnown
	switch err := q.ask(metrics.KnowMetricsPath(), message, &answer, &answer.Pace); {
	case err == nil:
		q.pace = answer.Pace
	case errors.As(err, new(Refused)):
		q.log.Error("metrics_refused", "error", err.Error())
	default:
		q.log.Info("metrics_proxy_unreachable", "error", err.Error())
		return false
	}
	for _, name := range names {
		delete(q.toSay, name)
	}
	q.saidAll = true
	return true
}

func (q *Queue) send() bool {
	batch := slices.Clone(q.points[:min(len(q.points), q.pace.Full)])
	q.urgent = slices.ContainsFunc(q.points[len(batch):], func(p *metrics.Point) bool { return p.Outcome == metrics.OutcomeFailed })
	if len(batch) == 0 {
		return true
	}
	message := metrics.Points{Service: q.service, Points: make([]metrics.Point, len(batch))}
	for i, point := range batch {
		message.Points[i] = *point
	}
	q.sending = len(batch)
	var answer metrics.PointsTaken
	switch err := q.ask(metrics.TakePointsPath(), message, &answer, &answer.Pace); {
	case err == nil:
	case errors.As(err, new(Refused)):
		q.log.Error("metrics_refused", "points", len(batch), "error", err.Error())
		q.lost += q.sending
		q.everLost += q.sending
		q.drop()
		return true
	default:
		q.log.Info("metrics_proxy_unreachable", "error", err.Error())
		q.sending = 0 // they may be let go of while this waits
		return false
	}
	q.drop()
	q.pace = answer.Pace
	for _, name := range answer.Unsaid {
		if _, known := q.known[name]; known {
			q.toSay[name] = true
		}
	}
	if q.lost > 0 && q.post != nil { // it answers again, so now this can be told
		q.points = append(q.points, lostPoint(q.lost))
		q.lost, q.urgent = 0, true
	}
	return true
}

// drop lets go of what was on its way.
func (q *Queue) drop() {
	q.points = slices.Delete(q.points, 0, q.sending)
	q.sending = 0
	q.tell()
}

// ask makes one call, without the lock. An answer with no pace to go by isn't the proxy's.
func (q *Queue) ask(path string, message, answer any, pace *metrics.Pace) error {
	post := q.post
	q.mu.Unlock()
	defer q.mu.Lock()
	var body bytes.Buffer
	zip := gzip.NewWriter(&body)
	if err := json.NewEncoder(zip).Encode(message); err != nil {
		return Refused{"it can't be sent: " + err.Error()} // and the same again would only do it again
	}
	_ = zip.Close() // a buffer takes everything
	said, err := post(path, body.Bytes())
	if err != nil {
		return err
	}
	if err := json.Unmarshal(said, answer); err != nil {
		return Refused{"an answer that can't be read: " + err.Error()}
	}
	if pace.Full < 1 || pace.Hold < 1 || pace.GatherMs < 0 {
		return Refused{"an answer that can't be read: it has no pace"}
	}
	return nil
}

func lostPoint(count int) *metrics.Point {
	return &metrics.Point{ID: uuid.NewString(), At: time.Now(), Metric: lost.Name, Outcome: metrics.OutcomeFailed,
		Value: ptr(float64(count)), Why: ptr(fmt.Sprintf("%d points were let go of", count))}
}

// PostsTo posts to the metrics proxy at an address.
func PostsTo(url, token string) Post {
	base := strings.TrimRight(url, "/")
	client := &http.Client{
		Timeout: Timeout,
		// Follows nothing: the token would go along to wherever it is sent
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return func(path string, body []byte) ([]byte, error) {
		request, err := http.NewRequest(http.MethodPost, base+path, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		request.Header.Set("Authorization", "Bearer "+token)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Content-Encoding", "gzip")
		response, err := client.Do(request)
		if err != nil {
			return nil, err
		}
		defer response.Body.Close()
		switch code := response.StatusCode; {
		case code >= 200 && code < 300:
			return io.ReadAll(response.Body)
		case code == 400 || code == 404 || code == 413 || code == 422:
			said, _ := io.ReadAll(io.LimitReader(response.Body, 300))
			return nil, Refused{fmt.Sprintf("%d %s", code, said)}
		default: // a deploy, a database that is down, a token that is being changed
			return nil, fmt.Errorf("answered %d", code)
		}
	}
}

func ptr[T any](v T) *T { return &v }
