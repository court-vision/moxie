// Package notify tells people about an alert. It writes what to say, and has the notification service send it.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	_ "time/tzdata" // the image has none

	"github.com/court-vision/typestry/go/notifier"

	"github.com/court-vision/moxie/internal/contract"
	"github.com/court-vision/moxie/internal/store"
)

// Message is one notification, as the notification service takes it.
type Message = notifier.Notification

// ErrRefused is a no that asking again won't change.
var ErrRefused = errors.New("the notification service refused it")

// Named starts the key and the tag of every message from here, because all who use the notification service share its keys.
const Named = "moxie/"

// sendTime is more than the notification service takes at its slowest, 35 seconds.
const sendTime = 45 * time.Second

// Sender sends one message. An error means that it didn't go out. Unless it is ErrRefused, it is worth another try.
type Sender interface {
	Send(ctx context.Context, m Message) error
}

// Service is the notification service.
type Service struct {
	URL, Token string
	Client     *http.Client
}

func (s Service) Send(ctx context.Context, m Message) error {
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, sendTime)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(s.URL, "/")+notifier.SendPath(), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+s.Token)
	resp, err := s.Client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 == 2 {
		return nil
	}
	said, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
	err = fmt.Errorf("the notification service answered %d: %s", resp.StatusCode, said)
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusUnprocessableEntity {
		return errors.Join(ErrRefused, err)
	}
	return err
}

// Eastern is the time that a message gives, whoever reads it.
var Eastern = func() *time.Location {
	at, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic(err) // it can't be: time/tzdata brings the zones along
	}
	return at
}()

// When is a time as a message gives it.
func When(at time.Time) string { return at.In(Eastern).Format("Jan 2 3:04 PM") + " ET" }

// title says which one it is, where a metric has many.
func title(a store.Alert) string {
	if a.Subject == "" {
		return a.Title
	}
	return a.Title + ": " + a.Subject
}

// Opened is what somebody hears when something broke.
func Opened(a store.Alert, page string) Message {
	what := a.Service + " " + a.Metric
	if a.Subject != "" {
		what += " (" + a.Subject + ")"
	}
	lines := []string{title(a) + ".", ""}
	how := fmt.Sprintf("%s, since %s: %s.", what, When(a.OpenedAt), a.Why)
	if inARow(a) {
		how = fmt.Sprintf("%s failed %s since %s.", what, times(a.Failures), When(a.OpenedAt))
		if a.Why != "" {
			lines = append(lines, "The last one said: "+a.Why, "")
		}
	}
	lines = append(lines, "What to do: "+a.Do, "", how)
	if page != "" {
		lines = append(lines, page)
	}
	line := a.Do
	if a.Why != "" {
		line = a.Why + ". " + a.Do
	}
	return Message{
		Key: tag(a) + "-open", By: notifier.WayPush, Title: title(a), Line: line,
		Body: strings.Join(lines, "\n"), URL: page, Tag: tag(a),
	}
}

// inARow says that an alert's reason is what the last failure said. For the other kinds of rule it is what the rule found.
func inARow(a store.Alert) bool { return a.Kind == "" || a.Kind == contract.InARow }

// Closed is what they hear when it went well again. It takes the first one's place on a phone.
func Closed(a store.Alert, page string) Message {
	after := spell(a.ClosedAt.Sub(a.OpenedAt).Round(time.Minute))
	text := fmt.Sprintf("It went well again after %s. It had failed %s.", after, times(a.Failures))
	switch a.Kind {
	case contract.Often:
		text = fmt.Sprintf("It fails less often again, after %s. It had failed %s.", after, times(a.Failures))
	case contract.Over:
		text = fmt.Sprintf("It is back under its limit after %s. It had been over it %s.", after, times(a.Failures))
	case contract.Silent:
		text = fmt.Sprintf("It ran again, after %s of nothing.", after)
	}
	body := text
	if page != "" {
		body += "\n\n" + page
	}
	return Message{
		Key: tag(a) + "-closed", By: notifier.WayPush, Title: "Recovered: " + title(a), Line: text,
		Body: body, URL: page, Tag: tag(a),
	}
}

func tag(a store.Alert) string { return fmt.Sprintf("%salert-%d", Named, a.ID) }

func times(n int) string {
	if n == 1 {
		return "once"
	}
	return fmt.Sprintf("%d times", n)
}

func spell(d time.Duration) string {
	switch minutes := int(d.Minutes()); {
	case minutes < 1:
		return "less than a minute"
	case minutes == 1:
		return "a minute"
	case minutes < 120:
		return fmt.Sprintf("%d minutes", minutes)
	case minutes < 48*60:
		return fmt.Sprintf("%d hours", minutes/60)
	default:
		return fmt.Sprintf("%d days", minutes/60/24)
	}
}
