package metrics_test

import (
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/court-vision/moxie/clients/go/metrics"
)

// served asks a server with one route for it, and returns the points of that.
func served(t *testing.T, pattern, path string, handler http.HandlerFunc) []metrics.Point {
	t.Helper()
	inner := http.NewServeMux()
	inner.HandleFunc(pattern, handler)
	outer := http.NewServeMux()
	outer.Handle("/v1/", inner)
	server := httptest.NewUnstartedServer(metrics.Requests(outer))
	server.Config.ErrorLog = log.New(io.Discard, "", 0)
	return recorded(t, func() {
		server.Start()
		defer server.Close() // which waits for the handlers
		if answer, err := http.Get(server.URL + path); err == nil {
			_, _ = io.Copy(io.Discard, answer.Body)
			_ = answer.Body.Close()
		}
	})
}

func TestTheWriterCanDoWhatItCould(t *testing.T) {
	points := served(t, "GET /v1/live/{game}", "/v1/live/7", func(w http.ResponseWriter, _ *http.Request) {
		control := http.NewResponseController(w)
		if err := control.SetWriteDeadline(time.Now().Add(time.Second)); err != nil {
			t.Error(err)
		}
		if _, can := w.(http.Flusher); !can || control.Flush() != nil {
			t.Error("it can't be flushed")
		}
	})
	if len(points) != 1 || *points[0].Subject != "GET /v1/live/{game}" || points[0].Labels["status"] != "200" {
		t.Errorf("%+v", points)
	}
}

// gone is the writer of a connection that has closed.
type gone struct{ http.ResponseWriter }

func (gone) FlushError() error { return net.ErrClosed }

func TestAFlushThatFailsSaysSo(t *testing.T) {
	var err error
	handler := metrics.Requests(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { err = http.NewResponseController(w).Flush() }))
	handler.ServeHTTP(gone{httptest.NewRecorder()}, httptest.NewRequest(http.MethodGet, "/v1/live", nil))
	if !errors.Is(err, net.ErrClosed) {
		t.Errorf("%v", err)
	}
}

func TestAPathThatTheInnerMuxDoesntKnow(t *testing.T) {
	if points := served(t, "GET /v1/live", "/v1/dead", func(http.ResponseWriter, *http.Request) {}); len(points) != 0 {
		t.Errorf("%+v", points)
	}
}

func TestAnAnswerThatBreaksHalfway(t *testing.T) {
	points := served(t, "/v1/live", "/v1/live", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("half"))
		panic("a slip")
	})
	if len(points) != 1 || points[0].Labels["status"] != "500" || *points[0].Why != "answered 500" {
		t.Errorf("%+v", points)
	}
}

func TestTheFirstStatusCounts(t *testing.T) {
	points := served(t, "GET /v1/live", "/v1/live", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusEarlyHints)
		w.WriteHeader(http.StatusTeapot)
		w.WriteHeader(http.StatusOK)
	})
	if len(points) != 1 || points[0].Labels["status"] != "418" {
		t.Errorf("%+v", points)
	}
}

func TestACallerWritesNoWordOfTheSubject(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/any/{id}", func(http.ResponseWriter, *http.Request) {})
	handler := metrics.Requests(mux)
	points := recorded(t, func() {
		for _, method := range []string{http.MethodPut, "SOMEBODY"} {
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(method, "/any/7", nil))
		}
	})
	if len(points) != 2 || *points[0].Subject != "PUT /any/{id}" || *points[1].Subject != "OTHER /any/{id}" {
		t.Errorf("%+v", points)
	}
}
