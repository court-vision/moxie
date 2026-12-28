package metrics

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
)

// requests is the same metric in every service and language, so a page can put them side by side. A service that times none
// doesn't say that it does.
var requests = sync.OnceValue(func() *Metric {
	return New(Spec{
		Name: "api.request", About: "A request that a service answered", Subject: "route", Unit: "ms",
		Alerts: []InARow{{Count: 5, Level: Warning, Title: "A route keeps failing",
			Do: "Look at the service's logs for that route, at the time of the last failure."}},
		Often: []Often{{Count: 10, Of: 50, Level: Warning, Title: "A route often fails",
			Do: "Its page has the failed ones, with what they answered and when. The service's logs say why."}},
	})
})

// left is the status of a request whose caller was gone before there was an answer, as nginx has it.
const left = 499

// Requests times what next answers, as the metric api.request: one point for each request, whose subject is the method and the
// pattern of the route that http.ServeMux found for it.
//
//	server := &http.Server{Handler: metrics.Requests(mux)}
//
// A status under 400 is ok, one under 500 is a normal no, and any other is a failure, as a panic is. A caller who left before
// there was an answer is a no with status 499. Left out are a path that no route is for, HEAD and OPTIONS, and what only asks
// whether the service is up: /health, /ping and /. An event stream is timed until it starts, since how long it stays open says
// nothing of how fast it was.
//
// Any request that comes in, a health check too, also has it look at the container now and then, as Hardware does.
//
// It has to be handed the mux's own request, so nothing between the two may copy it (Request.WithContext does).
func Requests(next http.Handler) http.Handler {
	requests()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		Hardware()
		if r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		a := &answer{ResponseWriter: w, r: r, began: time.Now()}
		defer a.end() // also as a panic goes by, which net/http then logs
		next.ServeHTTP(a, r)
		a.returned = true
	})
}

// answer notes the status that goes through it.
type answer struct {
	http.ResponseWriter
	r        *http.Request
	began    time.Time
	status   int
	returned bool // the handler did, so it didn't panic
	told     bool
}

func (a *answer) WriteHeader(status int) {
	if a.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		a.status = status
		if a.gone() {
			a.status = left
		}
		if status < 400 && strings.HasPrefix(a.Header().Get("Content-Type"), "text/event-stream") {
			a.tell()
		}
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *answer) Write(b []byte) (int, error) {
	if a.status == 0 {
		a.WriteHeader(http.StatusOK)
	}
	return a.ResponseWriter.Write(b)
}

// Unwrap is how http.ResponseController finds what the writer below can do, such as a deadline.
func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// FlushError is what http.ResponseController asks for, and Flush for a handler that asks the writer itself.
func (a *answer) FlushError() error {
	if a.status == 0 {
		a.WriteHeader(http.StatusOK)
	}
	return http.NewResponseController(a.ResponseWriter).Flush()
}

func (a *answer) Flush() { _ = a.FlushError() }

// gone says whether the caller is. The server ends a request's context when its connection closes.
func (a *answer) gone() bool { return a.r.Context().Err() != nil }

func (a *answer) end() {
	switch {
	case !a.returned:
		a.status = http.StatusInternalServerError
	case a.status != 0:
	case a.gone():
		a.status = left
	default:
		a.status = http.StatusOK
	}
	a.tell()
}

func (a *answer) tell() {
	route := a.r.Pattern
	if a.told || route == "" {
		return
	}
	a.told = true
	// A pattern may begin with a method, and with a host: "GET /v1/players/{player_id}"
	switch route = route[strings.IndexByte(route, '/'):]; route {
	case "/health", "/ping", "/", "/{$}":
		return
	}
	more := []More{On(method(a.r) + " " + route), At(a.began), Took(time.Since(a.began)), Label("status", a.status)}
	switch why := fmt.Sprintf("answered %d", a.status); {
	case a.status < 400:
		requests().OK(more...)
	case a.status < 500:
		requests().Refused(why, more...)
	default:
		requests().Failed(why, more...)
	}
}

// method is the request's own, unless it isn't one of HTTP's: a route without a method takes any word a caller sends, and a
// subject isn't for callers to write.
func method(r *http.Request) string {
	switch r.Method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodConnect, http.MethodTrace:
		return r.Method
	}
	return "OTHER"
}
