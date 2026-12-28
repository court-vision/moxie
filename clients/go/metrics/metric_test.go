package metrics_test

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/court-vision/moxie/clients/go/metrics"
)

var moves = metrics.New(metrics.Spec{Name: "test.move", About: "A move we sent", Subject: "source", Unit: "ms"})

var board = metrics.NewCheck(metrics.CheckSpec{
	Name: "test.board", About: "A board has enough prices", Level: metrics.Warning, Do: "Look."})

type broken struct{}

func (broken) String() string               { panic("broken") }
func (broken) MarshalJSON() ([]byte, error) { panic("broken") }

type celsius float64

func (c celsius) Format(f fmt.State, _ rune) { _, _ = fmt.Fprintf(f, "%.1f C", float64(c)) }

func recorded(t *testing.T, does func()) []metrics.Point {
	t.Helper()
	points, stop := metrics.Recording()
	defer stop()
	does()
	return points()
}

func TestWhatIsMeasuredNeverNotices(t *testing.T) {
	points := recorded(t, func() {
		moves.Failed("no", metrics.On("pickup"), metrics.Label("team", broken{}), metrics.Value(math.NaN()), metrics.Detail(math.Inf(1)), nil)
		moves.Failed("no", metrics.Detail(broken{}))
		moves.OK(metrics.At(time.Date(20000, 1, 1, 0, 0, 0, 0, time.UTC)))
		moves.OK(metrics.Value(math.Inf(-1)))
	})
	if len(points) != 2 {
		t.Fatalf("%d points: %+v", len(points), points)
	}
	if p := points[0]; p.Value != nil || string(p.Detail) != `"+Inf"` || *p.Subject != "pickup" {
		t.Errorf("%+v", p)
	}
	for _, p := range points {
		if _, err := json.Marshal(p); err != nil {
			t.Error(err)
		}
	}
}

func TestLabels(t *testing.T) {
	team, none := 25, (*int)(nil)
	at := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	p := recorded(t, func() {
		moves.OK(metrics.Label("a", &team), metrics.Label("b", none), metrics.Label("c", nil), metrics.Label("d", metrics.Critical),
			metrics.Label("e", &at), metrics.Label("f", true), metrics.Label("g", celsius(23.5)))
	})[0]
	for name, want := range map[string]string{"a": "25", "d": "critical", "e": "2026-12-28 00:00:00 +0000 UTC", "f": "true",
		"g": "23.5 C"} {
		if p.Labels[name] != want {
			t.Errorf("%s is %q, not %q", name, p.Labels[name], want)
		}
	}
	if len(p.Labels) != 5 {
		t.Errorf("%v", p.Labels)
	}
}

func TestACheckLeavesWhatItIsHanded(t *testing.T) {
	more := make([]metrics.More, 1, 4)
	more[0] = metrics.Value(3)
	points := recorded(t, func() {
		if board.Is(false, more...) || !board.Is(true, more...) {
			t.Error("it hands back what it was given")
		}
	})
	if *points[0].Why != "saw 3" || points[1].Why != nil || more[:2][1] != nil {
		t.Errorf("%+v", points)
	}
}

func TestALongTitleIsCut(t *testing.T) {
	metrics.NewCheck(metrics.CheckSpec{Name: "test.long", About: "É" + strings.Repeat("é", 299), Level: metrics.Warning, Do: "Look."})
	for name, spec := range map[string]metrics.Spec{
		"no about": {Name: "test.wrong"},
		"no level": {Name: "test.wrong", About: "x", Alerts: []metrics.InARow{{Count: 1, Title: "t", Do: "d"}}},
		"no count": {Name: "test.wrong", About: "x", Alerts: []metrics.InARow{{Level: metrics.Warning, Title: "t", Do: "d"}}},
		"no do":    {Name: "test.wrong", About: "x", Alerts: []metrics.InARow{{Count: 1, Level: metrics.Warning, Title: "t"}}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: it was taken", name)
				}
			}()
			metrics.New(spec)
		}()
	}
}

func TestManyAtOnce(t *testing.T) {
	points := recorded(t, func() {
		var all sync.WaitGroup
		for range 8 {
			all.Go(func() {
				for range 100 {
					moves.OK(metrics.On("pickup"), metrics.Label("team", 25))
				}
			})
		}
		all.Wait()
	})
	if len(points) != 800 {
		t.Errorf("%d points", len(points))
	}
}
