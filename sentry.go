package logrusx

import (
	"fmt"
	"os"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/sirupsen/logrus"
)

const (
	sentryFlushTimeout = 2 * time.Second
	sentryMaxTagLength = 200 // Sentry drops longer tag values
)

// packagePath is not a constant: a fork of the module has another path.
var packagePath = reflect.TypeOf(sentryReporter{}).PkgPath()

// urlPattern matches a URL up to its path. Paths and query strings may hold tokens, for example the
// ones of incoming webhooks.
var urlPattern = regexp.MustCompile(`(?i)\b(https?://)(?:[^\s"'<>/?#@]*@)?([^\s"'<>/?#]+)[^\s"'<>]*`)

var emailPattern = regexp.MustCompile(`(?i)[^\s@"'<>(),:;=]+@[^\s@"'<>(),:;=]+\.[a-z]{2,}`)

// sentryReporter sends the messages of the error and fatal levels to Sentry.
type sentryReporter struct {
	client *sentry.Client
}

// newSentryReporter returns nil when SENTRY_DSN is not set.
func newSentryReporter(serviceName, release string, transport sentry.Transport) (*sentryReporter, error) {
	dsn := os.Getenv("SENTRY_DSN")
	if dsn == "" {
		return nil, nil
	}

	client, err := sentry.NewClient(sentry.ClientOptions{
		Dsn:         dsn,
		Environment: os.Getenv("SENTRY_ENVIRONMENT"),
		// Release names are shared by all projects of a Sentry organization
		Release:   serviceName + "@" + release,
		Transport: transport,
	})
	if err != nil {
		return nil, err
	}
	return &sentryReporter{client: client}, nil
}

// report must be called by the goroutine that logs the message: the event gets its stack trace.
// It does not block, the transport sends events in the background.
func (r *sentryReporter) report(level logrus.Level, msg string, fields logrus.Fields) {
	if r == nil || level > logrus.ErrorLevel {
		return
	}

	event := sentry.NewEvent()
	event.Level = sentry.LevelError
	if level <= logrus.FatalLevel {
		event.Level = sentry.LevelFatal
	}
	event.Message = redact(msg)
	event.Threads = []sentry.Thread{{Stacktrace: callerStacktrace(), Current: true}}
	event.Tags, event.Contexts["log"] = sentryFields(fields)

	r.client.CaptureEvent(event, nil, nil)
}

func (r *sentryReporter) flush() {
	if r != nil {
		r.client.Flush(sentryFlushTimeout)
	}
}

// sentryFields picks the fields to send. Sentry is a third party and fields may hold customer data,
// so only the names of the fields are sent, and the values of the ones that identify something.
func sentryFields(fields logrus.Fields) (map[string]string, sentry.Context) {
	tags := map[string]string{}
	details := sentry.Context{}
	var omitted []string

	for key, value := range fields {
		text, scalar := scalarText(value)
		switch {
		case key == "release": // The release of the event
		case scalar && isTagField(key):
			tags[key] = text
		case scalar && isIDField(key):
			details[key] = text
		default:
			omitted = append(omitted, key)
		}
	}
	if len(omitted) > 0 {
		details["omitted_fields"] = omitted
	}
	return tags, details
}

func isTagField(key string) bool {
	switch key {
	case "service", "portal", "domain", "trace_id", "span_id":
		return true
	}
	return false
}

func isIDField(key string) bool {
	return key == "id" || strings.HasSuffix(key, "_id") || strings.HasSuffix(key, "ID")
}

// scalarText formats strings, numbers and booleans, and pointers to them.
func scalarText(value any) (string, bool) {
	v := reflect.ValueOf(value)
	for v.Kind() == reflect.Pointer && !v.IsNil() {
		v = v.Elem()
	}
	switch v.Kind() {
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
	default:
		return "", false
	}
	text := fmt.Sprint(v.Interface())
	return text, text != "" && len(text) <= sentryMaxTagLength
}

// redact cuts URLs to the host and hides email addresses.
func redact(text string) string {
	return emailPattern.ReplaceAllString(urlPattern.ReplaceAllString(text, "$1$2"), "[email]")
}

// callerStacktrace returns the stack without the frames of this package, so that the last frame is
// the one that logged the message. Sentry groups events by it. For a message logged while recovering
// from a panic the last frame is the one that panicked.
func callerStacktrace() *sentry.Stacktrace {
	stack := sentry.NewStacktrace()
	if stack == nil {
		return nil
	}
	frames := stack.Frames // The most recent call is the last
	for len(frames) > 0 && isOwnFrame(frames[len(frames)-1]) {
		frames = frames[:len(frames)-1]
	}
	stack.Frames = frames
	return stack
}

func isOwnFrame(frame sentry.Frame) bool {
	return frame.Module == packagePath && !strings.HasSuffix(frame.AbsPath, "_test.go")
}
