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

### Traces

`WithContext` returns a logger that adds `trace_id` and `span_id` of the
OpenTelemetry span in the context to every message:

```go
log.WithContext(ctx).Info("order created")
```

Without a valid span in the context the messages have no trace fields. The logger
only reads the context: putting the span there, from the `traceparent` header of a
request or a queue message, is up to the service.

### Options

- `WithLevel(level)` — minimum level to write (default: `logrus.InfoLevel`).
- `WithOutput(w)` — destination writer (default: `os.Stdout`).
