package logrusx

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/sirupsen/logrus"
)

const testDSN = "https://key@sentry.example.com/1"

type transportMock struct {
	mu      sync.Mutex
	events  []*sentry.Event
	flushes int
}

func (t *transportMock) Configure(sentry.ClientOptions) {}
func (t *transportMock) Close()                         {}
func (t *transportMock) SendEvent(event *sentry.Event) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.events = append(t.events, event)
}
func (t *transportMock) Flush(time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.flushes++
	return true
}
func (t *transportMock) FlushWithContext(context.Context) bool { return t.Flush(0) }

func newSentryTestLogger(t *testing.T, opts ...Option) (*logger, *bytes.Buffer, *transportMock) {
	t.Helper()
	t.Setenv("SENTRY_DSN", testDSN)
	t.Setenv("SENTRY_ENVIRONMENT", "production")
	t.Setenv("APP_VERSION", "sha-abc1234")
	transport := &transportMock{}
	l, buf := newTestLogger(t, append(opts, func(c *config) { c.sentryTransport = transport })...)
	return l, buf, transport
}

func TestSentryGetsOnlyErrors(t *testing.T) {
	l, buf, transport := newSentryTestLogger(t, WithLevel(logrus.DebugLevel))
	l.Debug("debug")
	l.Info("info")
	l.Warning("warning")
	l.Error("order is not saved")
	l.Close()

	if got := len(readEntries(t, buf)); got != 4 {
		t.Fatalf("expected 4 log entries, got %d", got)
	}
	if len(transport.events) != 1 {
		t.Fatalf("expected 1 event, got %d", len(transport.events))
	}
	e := transport.events[0]
	if e.Message != "order is not saved" || e.Level != sentry.LevelError ||
		e.Environment != "production" || e.Release != "test-service@sha-abc1234" {
		t.Fatalf("unexpected event: %q %q %q %q", e.Message, e.Level, e.Environment, e.Release)
	}
	if transport.flushes == 0 {
		t.Fatal("Close did not flush the events")
	}
}

func TestSentryIsOffWithoutDSN(t *testing.T) {
	t.Setenv("SENTRY_DSN", "")
	l, buf := newTestLogger(t)
	l.Error("msg")
	l.Close()
	if l.sentry != nil {
		t.Fatal("Sentry is on without a DSN")
	}
	if got := len(readEntries(t, buf)); got != 1 {
		t.Fatalf("expected 1 entry, got %d", got)
	}
}

func TestInvalidSentryDSNOnlyWarns(t *testing.T) {
	t.Setenv("SENTRY_DSN", "not a dsn")
	l, buf := newTestLogger(t)
	l.Error("msg")
	l.Close()
	entries := readEntries(t, buf)
	if len(entries) != 2 || entries[0]["level"] != "warning" || entries[1]["message"] != "msg" {
		t.Fatalf("unexpected entries: %v", entries)
	}
}

func TestSentryDoesNotGetFieldValues(t *testing.T) {
	l, buf, transport := newSentryTestLogger(t)
	automationID := 42
	l.Error("msg",
		LogField{Key: "portal", Value: "demo.uspacy.ua"},
		LogField{Key: "automation_id", Value: &automationID},
		LogField{Key: "AutomationID", Value: uint(7)},
		LogField{Key: "owner_id", Value: map[string]string{"name": "secret"}},
		LogField{Key: "action_body", Value: "secret"},
	)
	l.Close()

	if got := readEntries(t, buf)[0]["action_body"]; got != "secret" {
		t.Fatalf("the log lost a field: %v", got)
	}
	e := transport.events[0]
	if e.Tags["portal"] != "demo.uspacy.ua" || e.Tags["service"] != "test-service" {
		t.Fatalf("unexpected tags: %v", e.Tags)
	}
	details := e.Contexts["log"]
	if details["automation_id"] != "42" || details["AutomationID"] != "7" {
		t.Fatalf("unexpected context: %v", details)
	}
	if omitted := details["omitted_fields"].([]string); len(omitted) != 2 {
		t.Fatalf("unexpected omitted fields: %v", omitted)
	}
	for key, value := range details {
		if value == "secret" {
			t.Fatalf("the value of %s was sent", key)
		}
	}
}

func TestSentryTraceTags(t *testing.T) {
	l, _, transport := newSentryTestLogger(t)
	ctx := ContextWithComputedTrace(context.Background(), "job-1")
	l.WithContext(ctx).Error("msg")
	l.Close()
	if e := transport.events[0]; len(e.Tags["trace_id"]) != 32 || len(e.Tags["span_id"]) != 16 {
		t.Fatalf("unexpected tags: %v", e.Tags)
	}
}

func TestSentryStacktraceEndsAtCaller(t *testing.T) {
	l, _, transport := newSentryTestLogger(t)
	l.Error("msg")
	l.Close()
	if got := lastFrame(t, transport.events[0]); got != "TestSentryStacktraceEndsAtCaller" {
		t.Fatalf("the last frame is %q", got)
	}
}

func panics() { panic("boom") }

func TestSentryStacktraceOfPanic(t *testing.T) {
	l, _, transport := newSentryTestLogger(t)
	func() {
		defer func() {
			if recover() != nil {
				l.Error("recovered")
			}
		}()
		panics()
	}()
	l.Close()
	if got := lastFrame(t, transport.events[0]); got != "panics" {
		t.Fatalf("the last frame is %q", got)
	}
}

func lastFrame(t *testing.T, e *sentry.Event) string {
	t.Helper()
	if len(e.Threads) != 1 || e.Threads[0].Stacktrace == nil || len(e.Threads[0].Stacktrace.Frames) == 0 {
		t.Fatal("the event has no stack trace")
	}
	frames := e.Threads[0].Stacktrace.Frames
	return frames[len(frames)-1].Function
}

func TestRedact(t *testing.T) {
	for text, want := range map[string]string{
		`Post "https://demo.uspacy.ua/company/v1/incoming_webhooks/run/T0KEN/crm?a=b": EOF`: `Post "https://demo.uspacy.ua": EOF`,
		"get http://user:pass@host:8080/x failed":                                           "get http://host:8080 failed",
		"https://host?token=1 and https://b/2":                                              "https://host and https://b",
		"mail to jane.doe+1@example.com failed":                                             "mail to [email] failed",
		"no links here: a/b":                                                                "no links here: a/b",
	} {
		if got := redact(text); got != want {
			t.Errorf("redact(%q) = %q, want %q", text, got, want)
		}
	}
}

func TestSentryIsFlushedBeforeFatalExits(t *testing.T) {
	if os.Getenv("TEST_FATAL_CHILD") == "1" {
		l, err := New("test-service", func(c *config) { c.sentryTransport = printingTransport{} })
		if err != nil {
			t.Fatal(err)
		}
		l.Fatal("bye")
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestSentryIsFlushedBeforeFatalExits$")
	cmd.Env = append(os.Environ(), "TEST_FATAL_CHILD=1", "SENTRY_DSN="+testDSN)
	out, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
		t.Fatalf("expected exit code 1, got %v", err)
	}
	if got := string(out); !strings.Contains(got, "sent fatal bye\n") || !strings.Contains(got, "flushed\n") {
		t.Fatalf("unexpected output: %q", got)
	}
}

type printingTransport struct{}

func (printingTransport) Configure(sentry.ClientOptions) {}
func (printingTransport) Close()                         {}
func (printingTransport) SendEvent(e *sentry.Event) {
	os.Stdout.WriteString("sent " + string(e.Level) + " " + e.Message + "\n")
}
func (printingTransport) Flush(time.Duration) bool {
	os.Stdout.WriteString("flushed\n")
	return true
}
func (p printingTransport) FlushWithContext(context.Context) bool { return p.Flush(0) }
