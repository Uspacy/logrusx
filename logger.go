package logrusx

import (
	"context"
	"errors"
	"io"
	"maps"
	"os"
	"sync"

	"github.com/getsentry/sentry-go"
	"github.com/sirupsen/logrus"
	"go.opentelemetry.io/otel/trace"
)

const defaultBufferSize = 100

// Type for passing logger requests over a goroutine
type logRequest struct {
	level  logrus.Level
	msg    string
	fields logrus.Fields
	done   chan struct{} // Closed after the request is written (used by Fatal)
}

type LogField struct {
	Key   string
	Value interface{}
}

// logger is a writer with the fields it adds to every message. The loggers
// returned by WithContext share the writer of the logger they come from.
type logger struct {
	*writer
	fields logrus.Fields // Base fields, never mutated
}

type writer struct {
	logrusLogging *logrus.Logger
	logChannel    chan logRequest // Channel for logger requests
	sentry        *sentryReporter // nil when Sentry is off

	mu     sync.RWMutex  // Guards closed and sending to logChannel
	closed bool          // Set by Close, no more sends to logChannel after that
	done   chan struct{} // Closed when processLogQueue has drained the queue
}

type config struct {
	level  logrus.Level
	output io.Writer

	sentryTransport sentry.Transport // Set by tests, nil sends over HTTP
}

// Option configures a logger created by New
type Option func(*config)

// WithLevel sets the minimum level of messages to be written (default: Info)
func WithLevel(level logrus.Level) Option {
	return func(c *config) { c.level = level }
}

// WithOutput sets the destination of log messages (default: os.Stdout)
func WithOutput(w io.Writer) Option {
	return func(c *config) { c.output = w }
}

// Create a new logger with JSON configuration and custom service name,
// returns error if service name is invalid.
// Every message has the fields service and release. The release is taken from
// the APP_VERSION environment variable, "unknown" if it is not set.
// Messages of the error and fatal levels are also sent to Sentry when the
// SENTRY_DSN environment variable is set.
// Close must be called before the program exits to flush queued messages.
func New(serviceName string, opts ...Option) (Logging, error) {
	if serviceName == "" {
		return nil, errors.New("invalid service name")
	}

	cfg := config{level: logrus.InfoLevel, output: os.Stdout}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	fieldMap := logrus.FieldMap{}
	fieldMap[logrus.FieldKeyMsg] = "message"

	Logger := logrus.New()
	Logger.SetOutput(cfg.output)
	Logger.SetLevel(cfg.level)
	Logger.SetFormatter(&logrus.JSONFormatter{
		PrettyPrint: false,
		FieldMap:    fieldMap,
	})

	release := os.Getenv("APP_VERSION")
	if release == "" {
		release = "unknown"
	}

	reporter, sentryErr := newSentryReporter(serviceName, release, cfg.sentryTransport)

	// Create a channel for logs and run a goroutine for processing
	l := &logger{
		writer: &writer{
			logrusLogging: Logger,
			logChannel:    make(chan logRequest, defaultBufferSize),
			sentry:        reporter,
			done:          make(chan struct{}),
		},
		fields: logrus.Fields{"service": serviceName, "release": release},
	}

	// Start goroutine to process logs
	go l.processLogQueue()

	if sentryErr != nil {
		// A wrong DSN must not stop the service
		l.Warning("Sentry is off: " + sentryErr.Error())
	}

	return l, nil
}

type Logging interface {
	Info(msg string, fields ...LogField)
	Debug(msg string, fields ...LogField)
	Warning(msg string, fields ...LogField)
	Error(msg string, fields ...LogField)
	// Fatal blocks until the message is written, then exits the process
	Fatal(msg string, fields ...LogField)
	// WithContext returns a logger that adds trace_id and span_id of the
	// OpenTelemetry span in ctx to every message. Without a valid span it
	// returns the same logger. Both loggers share one queue, so only the one
	// created by New needs to be closed.
	WithContext(ctx context.Context) Logging
	// Close flushes all queued messages and stops the background goroutine.
	// It is safe to call Close multiple times and concurrently with logging.
	// Messages logged after Close are written synchronously.
	Close() error
}

func (l *logger) Info(msg string, fields ...LogField) {
	l.log(logrus.InfoLevel, msg, fields)
}

func (l *logger) Debug(msg string, fields ...LogField) {
	l.log(logrus.DebugLevel, msg, fields)
}

func (l *logger) Warning(msg string, fields ...LogField) {
	l.log(logrus.WarnLevel, msg, fields)
}

func (l *logger) Error(msg string, fields ...LogField) {
	l.log(logrus.ErrorLevel, msg, fields)
}

func (l *logger) Fatal(msg string, fields ...LogField) {
	l.log(logrus.FatalLevel, msg, fields)
}

func (l *logger) WithContext(ctx context.Context) Logging {
	span := trace.SpanContextFromContext(ctx)
	if !span.IsValid() {
		return l
	}

	fields := maps.Clone(l.fields)
	fields["trace_id"] = span.TraceID().String()
	fields["span_id"] = span.SpanID().String()
	return &logger{writer: l.writer, fields: fields}
}

func (w *writer) Close() error {
	w.mu.Lock()
	if !w.closed {
		w.closed = true
		close(w.logChannel)
	}
	w.mu.Unlock()

	<-w.done
	w.sentry.flush()
	return nil
}

// Method that sends requests to the channel
func (l *logger) log(level logrus.Level, msg string, fields []LogField) {
	// Fatal must always exit, even if its level is disabled (same as logrus)
	if level != logrus.FatalLevel && !l.logrusLogging.IsLevelEnabled(level) {
		return
	}

	// Fields are captured at call time so later changes by the caller don't affect the entry
	req := logRequest{level: level, msg: msg, fields: l.fillFields(fields)}
	if level == logrus.FatalLevel {
		req.done = make(chan struct{})
	}
	l.sentry.report(level, msg, req.fields)

	l.mu.RLock()
	if l.closed {
		l.mu.RUnlock()
		// Wait for the queue tail to be written to preserve message order
		<-l.done
		l.write(req)
		return
	}
	l.logChannel <- req
	l.mu.RUnlock()

	if req.done != nil {
		<-req.done
	}
}

func (w *writer) processLogQueue() {
	defer close(w.done)
	for req := range w.logChannel {
		w.write(req)
	}
}

func (w *writer) write(req logRequest) {
	w.logrusLogging.WithFields(req.fields).Log(req.level, req.msg)
	if req.level == logrus.FatalLevel {
		w.sentry.flush()
		w.logrusLogging.Exit(1)
	}
	if req.done != nil {
		close(req.done)
	}
}

func (l *logger) fillFields(fields []LogField) logrus.Fields {
	allFields := make(logrus.Fields, len(l.fields)+len(fields))

	for key, value := range l.fields {
		allFields[key] = value
	}

	for _, field := range fields {
		allFields[field.Key] = field.Value
	}

	return allFields
}
