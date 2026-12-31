# logrusx

Asynchronous JSON logger for services, built on top of [logrus](https://github.com/sirupsen/logrus).

## Usage

```go
package main

import (
	"github.com/Uspacy/logrusx"
	"github.com/sirupsen/logrus"
)

func main() {
	log, err := logrusx.New("my-service", logrusx.WithLevel(logrus.DebugLevel))
	if err != nil {
		panic(err)
	}
	// Flushes queued messages before exit
	defer log.Close()

	log.Info("service started", logrusx.LogField{Key: "port", Value: 8080})
	log.Warning("cache is disabled")
}
```

Messages are written by a background goroutine. Call `Close` before the program
exits, otherwise queued messages may be lost. `defer` does not run on `os.Exit`,
so close the logger explicitly before calling it.

`Fatal` waits until all previous messages and the fatal message are written, then
exits the process with code 1.

Every message has the fields `service` and `release`. The release is the value of
the `APP_VERSION` environment variable, `unknown` if it is not set.

### Sentry

Set `SENTRY_DSN` to send the messages of `Error` and `Fatal` to Sentry. No code is needed. Without
the variable, or with an invalid DSN, the logger only writes to its output.

| Variable | Purpose |
|---|---|
| `SENTRY_DSN` | The DSN of the Sentry project |
| `SENTRY_ENVIRONMENT` | The environment of the events, for example `production` |
| `APP_VERSION` | The release of the events: `<service name>@<APP_VERSION>` |

Sentry is a third party, so an event holds less than the log message:

- `service`, `portal`, `domain`, `trace_id` and `span_id` are sent as tags, use `trace_id` to find
  the full message in the logs;
- IDs (`id`, `*_id`, `*ID`) are sent as the context `log`;
- of the other fields only the names are sent;
- in the message, URLs are cut to the host and email addresses are hidden.

The rest of the message is sent, so do not put customer data into it.

Events are grouped by the place that logged the message. A message logged while recovering from a
panic gets the stack trace of the panic. A panic that nothing recovers from is not reported.

### Traces

`WithContext` returns a logger that adds `trace_id` and `span_id` of the
OpenTelemetry span in the context to every message:

```go
log.WithContext(ctx).Info("order created")
```

Without a valid span in the context the messages have no trace fields.

The span comes from the W3C `traceparent` header of a request or a queue message.
Read it at the entrance of the service:

```go
// net/http
handler = logrusx.TraceMiddleware(handler)

// gin
router.Use(func(c *gin.Context) {
	c.Request = c.Request.WithContext(logrusx.ContextWithRequestTrace(c.Request.Context(), c.Request.Header))
	c.Next()
})

// SNS in a Lambda function
ctx = logrusx.ContextWithMessageTrace(ctx, logrusx.SNSAttributes(record.SNS.MessageAttributes), record.SNS.MessageID)

// SNS through SQS
ctx = logrusx.ContextWithMessageTrace(ctx, logrusx.SNSBodyAttributes(*msg.Body), *msg.MessageId)

// Pub/Sub
ctx = logrusx.ContextWithMessageTrace(ctx, msg.Attributes, msg.ID)
```

A message without a valid trace gets one computed from its ID, so all attempts to
process it share one trace. `ContextWithComputedTrace` does the same for any other
stable key, such as the ID of a job.

Pass the trace on to other services:

```go
// Every request of a client. Only for your own services, not for third parties
client := &http.Client{Transport: logrusx.TraceTransport(nil)}

// One request
logrusx.InjectTrace(ctx, req.Header)

// A message to publish
attributes := logrusx.TraceAttributes(ctx)
```

The request must be created with the context: `http.NewRequestWithContext(ctx, ...)`.

### Options

- `WithLevel(level)` — minimum level to write (default: `logrus.InfoLevel`).
- `WithOutput(w)` — destination writer (default: `os.Stdout`).
