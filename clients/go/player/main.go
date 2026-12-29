// Command player does with the Go client what the list of cases tells it to: a line of JSON says what, and a line of JSON says
// what came of it. Every client has one, and clients/cases has the list.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"time"

	"github.com/court-vision/moxie/clients/go/internal/host"
	"github.com/court-vision/moxie/clients/go/internal/queue"
	"github.com/court-vision/moxie/clients/go/metrics"
)

type order struct {
	Do string `json:"do"`

	// start
	Service, URL, Token string
	Waits               []float64

	// metric, check
	Name, About, Subject, Unit, Title string
	Alerts                            []struct {
		Kind                     string
		Count, Of, Hours         int
		Limit                    float64
		Across, Level, Title, Do string
		Subjects                 []string
	}
	Level    metrics.Level
	Advice   string
	InARowOf int `json:"in_a_row_of"`

	// ok, refused, failed, is
	Times  int
	So     bool
	Why    string
	Value  *float64
	Labels map[string]any
	Detail any
	At     *time.Time
	Once   string

	// timed
	Wait            float64
	Later           map[string]any
	Refused, Failed string
	LeftOut         bool `json:"left_out"`
	Ends            string

	// flush, stop
	Timeout float64

	// container
	Root string
}

type answer map[string]any

var (
	made   = map[string]*metrics.Metric{}
	checks = map[string]*metrics.Check{}
)

func main() {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	lines := bufio.NewScanner(os.Stdin)
	lines.Buffer(nil, 1<<24)
	out := json.NewEncoder(os.Stdout)
	for lines.Scan() {
		var o order
		if err := json.Unmarshal(lines.Bytes(), &o); err != nil {
			panic(err)
		}
		_ = out.Encode(play(o))
	}
}

func play(o order) (said answer) {
	defer func() {
		if odd := recover(); odd != nil {
			said = answer{"error": fmt.Sprint(odd)}
		}
	}()
	switch o.Do {
	case "defaults":
		waits := []float64{}
		for _, wait := range queue.Waits {
			waits = append(waits, wait.Seconds())
		}
		return answer{"waits": waits, "pace": queue.FirstPace, "timeout": queue.Timeout.Seconds()}
	case "start":
		if len(o.Waits) > 0 {
			queue.Process.Waits = nil
			for _, wait := range o.Waits {
				queue.Process.Waits = append(queue.Process.Waits, seconds(wait))
			}
		}
		metrics.Start(metrics.Settings{Service: o.Service, URL: o.URL, Token: o.Token})
	case "stop":
		metrics.Stop(seconds(o.Timeout))
	case "flush":
		return answer{"taken": metrics.Flush(seconds(o.Timeout))}
	case "metric":
		spec := metrics.Spec{Name: o.Name, About: o.About, Subject: o.Subject, Unit: o.Unit}
		for _, a := range o.Alerts {
			level := metrics.Level(a.Level)
			switch a.Kind {
			case "often":
				spec.Often = append(spec.Often, metrics.Often{Count: a.Count, Of: a.Of, Level: level, Title: a.Title, Do: a.Do, Subjects: a.Subjects})
			case "over":
				spec.Over = append(spec.Over, metrics.Over{Limit: a.Limit, Count: a.Count, Of: a.Of, Level: level, Title: a.Title, Do: a.Do,
					Subjects: a.Subjects})
			case "silent":
				spec.Silent = append(spec.Silent, metrics.Silent{Hours: a.Hours, Level: level, Title: a.Title, Do: a.Do, Subjects: a.Subjects})
			default:
				spec.Alerts = append(spec.Alerts, metrics.InARow{Count: a.Count, Across: a.Across, Level: level, Title: a.Title, Do: a.Do,
					Subjects: a.Subjects})
			}
		}
		made[o.Name] = metrics.New(spec)
	case "check":
		checks[o.Name] = metrics.NewCheck(metrics.CheckSpec{Name: o.Name, About: o.About, Subject: o.Subject, Unit: o.Unit,
			Level: o.Level, Do: o.Advice, Title: o.Title, InARowOf: o.InARowOf})
	case "ok", "refused", "failed":
		for range max(1, o.Times) {
			switch metric := made[o.Name]; o.Do {
			case "ok":
				metric.OK(more(o)...)
			case "refused":
				metric.Refused(o.Why, more(o)...)
			case "failed":
				metric.Failed(o.Why, more(o)...)
			}
		}
	case "timed":
		if err := timed(o); err != nil {
			return answer{"raised": err.Error()}
		}
	case "is":
		return answer{"so": checks[o.Name].Is(o.So, append(more(o), metrics.Why(o.Why))...)}
	case "container":
		host.Pretend(host.Host{Root: o.Root, Now: func() time.Time { return *o.At }})
	case "hardware":
		metrics.Hardware()
	case "serve":
		return answer{"port": serve()}
	default:
		return answer{"error": "no such thing: " + o.Do}
	}
	return answer{}
}

type lost struct{}

func (lost) Error() string { return "words that nobody may keep" }

// timed is something that takes Wait seconds and ends as Ends says.
func timed(o order) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("a crash")
		}
	}()
	return func() (err error) {
		said := o
		said.Value, said.Detail, said.Once = nil, nil, ""
		run := made[o.Name].Begin(more(said)...)
		defer run.End(&err)
		time.Sleep(seconds(o.Wait))
		run.Say(more(order{Value: o.Value, Detail: o.Detail, Once: o.Once, Labels: o.Later})...)
		if o.Refused != "" {
			run.Refused(o.Refused)
		}
		if o.Failed != "" {
			run.Failed(o.Failed)
		}
		if o.LeftOut {
			run.LeaveOut()
		}
		switch o.Ends {
		case "a normal no":
			if o.Failed == "" {
				run.Refused("a normal no")
			}
			return lost{}
		case "an error":
			return fmt.Errorf("words that nobody may keep: %w", lost{})
		case "a crash":
			panic("words that nobody may keep")
		case "called off":
			return fmt.Errorf("words that nobody may keep: %w", context.Canceled)
		}
		return nil
	}()
}

func more(o order) []metrics.More {
	var said []metrics.More
	if o.Subject != "" {
		said = append(said, metrics.On(o.Subject))
	}
	if o.Value != nil {
		said = append(said, metrics.Value(*o.Value))
	}
	for name, value := range o.Labels {
		said = append(said, metrics.Label(name, value))
	}
	if o.Detail != nil {
		said = append(said, metrics.Detail(o.Detail))
	}
	if o.At != nil {
		said = append(said, metrics.At(*o.At))
	}
	if o.Once != "" {
		said = append(said, metrics.Once(o.Once))
	}
	return said
}

// serve answers a few routes, each request timed.
func serve() int {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(http.ResponseWriter, *http.Request) {})
	mux.HandleFunc("POST /hardware", metrics.ServeHardware())
	mux.HandleFunc("GET /things/{id}", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("a thing")) })
	mux.HandleFunc("POST /things/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusConflict) })
	mux.HandleFunc("GET /down", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	mux.HandleFunc("GET /crash", func(http.ResponseWriter, *http.Request) { panic("a slip") })
	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-time.After(300 * time.Millisecond):
		}
	})
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: 1\n\n"))
		_ = http.NewResponseController(w).Flush()
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte("data: 2\n\n"))
	})
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		panic(err)
	}
	server := &http.Server{Handler: metrics.Requests(mux), ErrorLog: slog.NewLogLogger(slog.DiscardHandler, 0)}
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			panic(err)
		}
	}()
	return listener.Addr().(*net.TCPAddr).Port
}

func seconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }
