package logrusx

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"testing"

	"go.opentelemetry.io/otel/trace"
)

const (
	testTraceID     = "4bf92f3577b34da6a3ce929d0e0e4736"
	testTraceparent = "00-" + testTraceID + "-00f067aa0ba902b7-01"

	// SHA-256 of "message-1", cut the way services in other languages do it
	computedTraceparent = "00-9deb880b43bdf6f465a0afb130aed71b-31cf219626f3637f-01"
)

func traceparent(ctx context.Context) string {
	return TraceAttributes(ctx)["traceparent"]
}

func contextWithTestTrace() context.Context {
	return ContextWithMessageTrace(context.Background(), map[string]string{"traceparent": testTraceparent}, "")
}

func TestTraceMiddleware(t *testing.T) {
	for name, test := range map[string]struct{ header, want string }{
		"valid":   {testTraceparent, testTraceparent},
		"invalid": {"junk", ""},
		"none":    {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			var got string
			handler := TraceMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got = traceparent(r.Context())
			}))
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			if test.header != "" {
				request.Header.Set("Traceparent", test.header)
			}
			handler.ServeHTTP(httptest.NewRecorder(), request)
			if got != test.want {
				t.Fatalf("traceparent = %q, want %q", got, test.want)
			}
		})
	}
}

func TestContextWithMessageTrace(t *testing.T) {
	for name, test := range map[string]struct {
		ctx        context.Context
		attributes map[string]string
		want       string
	}{
		"from attributes":        {context.Background(), map[string]string{"traceparent": testTraceparent}, testTraceparent},
		"no attributes":          {context.Background(), nil, computedTraceparent},
		"invalid trace":          {context.Background(), map[string]string{"traceparent": "junk"}, computedTraceparent},
		"replaces trace of ctx":  {contextWithTestTrace(), nil, computedTraceparent},
		"attributes replace ctx": {ContextWithComputedTrace(context.Background(), "other"), map[string]string{"traceparent": testTraceparent}, testTraceparent},
	} {
		t.Run(name, func(t *testing.T) {
			if got := traceparent(ContextWithMessageTrace(test.ctx, test.attributes, "message-1")); got != test.want {
				t.Fatalf("traceparent = %q, want %q", got, test.want)
			}
		})
	}
}

func TestContextWithComputedTraceWithoutKey(t *testing.T) {
	if got := traceparent(ContextWithComputedTrace(context.Background(), "")); got != "" {
		t.Fatalf("empty key gives the trace %q", got)
	}
}

func TestSNSAttributes(t *testing.T) {
	want := map[string]string{"service": "orders", "traceparent": testTraceparent}
	got := SNSAttributes(map[string]any{
		"service":     map[string]any{"Type": "String", "Value": "orders"},
		"traceparent": map[string]any{"Type": "String", "Value": testTraceparent},
		"number":      map[string]any{"Value": 1},
		"junk":        "junk",
	})
	if !maps.Equal(got, want) {
		t.Fatalf("attributes = %v, want %v", got, want)
	}
}

func TestSNSBodyAttributes(t *testing.T) {
	for name, test := range map[string]struct {
		body string
		want map[string]string
	}{
		"envelope":      {`{"Message":"{}","MessageAttributes":{"traceparent":{"Type":"String","Value":"` + testTraceparent + `"}}}`, map[string]string{"traceparent": testTraceparent}},
		"no attributes": {`{"Message":"{}"}`, nil},
		"not JSON":      {`junk`, nil},
		"other JSON":    {`{"MessageAttributes":"junk"}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			if got := SNSBodyAttributes(test.body); !maps.Equal(got, test.want) {
				t.Fatalf("attributes = %v, want %v", got, test.want)
			}
		})
	}
}

func TestTraceAttributesKeepTracestate(t *testing.T) {
	want := map[string]string{"traceparent": testTraceparent, "tracestate": "vendor=value"}
	if got := TraceAttributes(ContextWithMessageTrace(context.Background(), want, "")); !maps.Equal(got, want) {
		t.Fatalf("attributes = %v, want %v", got, want)
	}
	if got := TraceAttributes(context.Background()); len(got) != 0 {
		t.Fatalf("attributes without a trace: %v", got)
	}
}

type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestTraceTransport(t *testing.T) {
	for name, test := range map[string]struct {
		ctx  context.Context
		want string
	}{
		"trace":    {contextWithTestTrace(), testTraceparent},
		"no trace": {context.Background(), ""},
	} {
		t.Run(name, func(t *testing.T) {
			var got string
			base := roundTripperFunc(func(r *http.Request) (*http.Response, error) {
				got = r.Header.Get("traceparent")
				return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
			})
			request := httptest.NewRequest(http.MethodGet, "/", nil).WithContext(test.ctx)
			if _, err := TraceTransport(base).RoundTrip(request); err != nil {
				t.Fatal(err)
			}
			if got != test.want {
				t.Fatalf("traceparent = %q, want %q", got, test.want)
			}
			if len(request.Header) != 0 {
				t.Fatalf("the caller's request was modified: %v", request.Header)
			}
		})
	}
}

func TestTraceTransportUsesTheDefaultTransport(t *testing.T) {
	var got string
	server := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("traceparent")
	}))
	defer server.Close()

	request, err := http.NewRequestWithContext(contextWithTestTrace(), http.MethodGet, server.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := (&http.Client{Transport: TraceTransport(nil)}).Do(request)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if got != testTraceparent {
		t.Fatalf("traceparent = %q, want %q", got, testTraceparent)
	}
}

func TestInjectTraceIntoNilHeader(t *testing.T) {
	InjectTrace(contextWithTestTrace(), nil) // must not panic
}

func TestTraceIsRemote(t *testing.T) {
	for name, ctx := range map[string]context.Context{
		"message":  contextWithTestTrace(),
		"computed": ContextWithComputedTrace(context.Background(), "message-1"),
	} {
		if !trace.SpanContextFromContext(ctx).IsRemote() {
			t.Errorf("%s: the span must be remote", name)
		}
	}
}
