package notify

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/court-vision/typestry/go/notifier"

	"github.com/court-vision/moxie/internal/store"
)

// Morning is the one email of the morning, and whether there is anything to send: a new warning, or a critical alert that
// nobody has put right. What came back within a day is only in it when it goes anyway. When it has gone already, because an
// answer got lost and the job is run again, only a new warning is worth another.
func Morning(m store.Morning, page string, now time.Time) (Message, bool) {
	if len(m.New) == 0 && (len(m.Critical) == 0 || m.Went) {
		return Message{}, false
	}
	var over []store.Alert
	open := slices.DeleteFunc(slices.Clone(m.New), func(a store.Alert) bool {
		if a.ClosedAt != nil {
			over = append(over, a)
		}
		return a.ClosedAt != nil
	})
	var parts []string
	for _, part := range []struct {
		name   string
		alerts []store.Alert
	}{
		{"CRITICAL, AND STILL SO", m.Critical},
		{"NEW, AND STILL SO", open},
		{"CAME AND WENT", over},
		{"BACK AGAIN WITHIN A DAY", m.Back},
	} {
		if len(part.alerts) > 0 {
			parts = append(parts, part.name+"\n\n"+strings.Join(listed(part.alerts), "\n\n"))
		}
	}
	if page != "" {
		parts = append(parts, page)
	}
	things := len(m.Critical) + len(m.New)
	subject := fmt.Sprintf("%d things to look at", things)
	if things == 1 {
		subject = title(slices.Concat(m.Critical, m.New)[0])
	}
	// Asked twice in a morning, the same news goes once. Anything newer makes another name of it.
	var newest int64
	for _, a := range slices.Concat(m.New, m.Back, m.Critical) {
		newest = max(newest, a.ID)
	}
	name := fmt.Sprintf("%smorning-%s-%d", Named, now.In(Eastern).Format(time.DateOnly), newest)
	return Message{Key: name, Tag: name, By: notifier.WayEmail, Title: subject, Body: strings.Join(parts, "\n\n\n"), URL: page}, true
}

// listed is an entry for each problem. Those with the same thing to do about them share one.
func listed(alerts []store.Alert) []string {
	type kind struct{ title, do string }
	var kinds []kind
	of := map[kind][]string{}
	for _, a := range alerts {
		k := kind{a.Title, a.Do}
		if of[k] == nil {
			kinds = append(kinds, k)
		}
		of[k] = append(of[k], "  - "+one(a))
	}
	var out []string
	for _, k := range kinds {
		out = append(out, k.title+"\n"+strings.Join(of[k], "\n")+"\n  What to do: "+k.do)
	}
	return out
}

func one(a store.Alert) string {
	name := a.Subject
	if name == "" {
		name = a.Service + " " + a.Metric
	}
	said := ""
	if a.Why != "" {
		said = ": " + a.Why
	}
	lasted := "since " + When(a.OpenedAt)
	if a.ClosedAt != nil {
		lasted = When(a.OpenedAt) + ", over after " + spell(a.ClosedAt.Sub(a.OpenedAt).Round(time.Minute))
	}
	return fmt.Sprintf("%s%s (failed %s, %s)", name, said, times(a.Failures), lasted)
}
