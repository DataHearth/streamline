package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"

	"github.com/datahearth/streamline/internal/otelx"
	"github.com/datahearth/streamline/internal/server/middleware"
)

// Dispatcher calls Streamline's own API inside the process.
type Dispatcher struct {
	// Root is the server's whole router: its auth middleware and role table
	// decide every call, as they do for a request from the network.
	Root http.Handler
}

// APIError is an API call that was refused or failed. Its text is the API's
// own, which a tool passes on as it is.
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string { return e.Message }

// Do calls the API as c. path is the unescaped path, /api/v1 included. body is
// sent as JSON unless nil, and a successful answer is decoded into out unless
// nil. An answer outside 2xx is an *APIError.
func (d Dispatcher) Do(
	ctx context.Context,
	c Caller,
	method, path string,
	query url.Values,
	body, out any,
) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// The router's RouteTagger renames the span it finds to the route, so the
	// call needs one of its own or the tool's would lose its name.
	ctx, span := tracer.Start(ctx, "mcp.dispatch")
	defer span.End()

	var payload io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return otelx.RecordSpanError(
				span, fmt.Errorf("encode %s %s: %w", method, path, err),
			)
		}
		payload = bytes.NewReader(raw)
	}
	// chi reuses a route context it finds, and would match this request with
	// the routing state of /mcp.
	inner := context.WithValue(ctx, chi.RouteCtxKey, (*chi.Context)(nil))
	inner = middleware.ContextWithDelegated(inner, c.delegated())
	target := url.URL{Path: path, RawQuery: query.Encode()}
	req, err := http.NewRequestWithContext(inner, method, target.String(), payload)
	if err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("build %s %s: %w", method, path, err),
		)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if id := chimw.GetReqID(ctx); id != "" {
		req.Header.Set(chimw.RequestIDHeader, id)
	}

	answer := &recorder{header: make(http.Header)}
	d.Root.ServeHTTP(answer, req)
	status := answer.result()
	span.SetAttributes(semconv.HTTPResponseStatusCode(status))
	if status < 200 || status > 299 {
		return otelx.RecordSpanError(
			span, apiError(status, answer.body.Bytes()),
		)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(answer.body.Bytes(), out); err != nil {
		return otelx.RecordSpanError(
			span, fmt.Errorf("decode %s %s: %w", method, path, err),
		)
	}
	return nil
}

// apiError reads a refusal: JSON from a handler, plain text from the auth
// middleware.
func apiError(status int, body []byte) *APIError {
	var refusal struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	}
	e := &APIError{Status: status}
	if err := json.Unmarshal(body, &refusal); err == nil {
		e.Message, e.Code = refusal.Message, refusal.Code
	} else {
		e.Message = strings.TrimSpace(string(body))
	}
	if e.Message == "" {
		e.Message = http.StatusText(status)
	}
	return e
}

// recorder keeps an answer in memory.
type recorder struct {
	header http.Header
	status int
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(status int) {
	if r.status == 0 {
		r.status = status
	}
}

func (r *recorder) Write(p []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.body.Write(p)
}

func (r *recorder) result() int {
	if r.status == 0 {
		return http.StatusOK
	}
	return r.status
}
