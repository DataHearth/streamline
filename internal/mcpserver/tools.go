package mcpserver

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"

	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/observability"
	"github.com/datahearth/streamline/internal/otelx"
)

// audience is who a tool is for. Everything but everyone writes.
type audience uint8

const (
	everyone audience = iota
	adders
	requesters
)

const (
	methodListTools = "tools/list"
	methodCallTool  = "tools/call"
)

const (
	outcomeSuccess = "success"
	outcomeRefused = "refused"
	outcomeError   = "error"
)

var (
	tracer = otel.Tracer("github.com/datahearth/streamline/internal/mcpserver")
	meter  = otel.Meter("github.com/datahearth/streamline/internal/mcpserver")

	toolCalls = otelx.Must(meter.Int64Counter(
		"streamline.mcp.tool_calls",
		metric.WithDescription("Tool calls at /mcp by tool + outcome"),
	))

	errPanicked = &jsonrpc.Error{
		Code: jsonrpc.CodeInternalError, Message: "internal error",
	}
)

type toolDef struct {
	name     string
	audience audience
	register func(*mcp.Server, Dispatcher)
}

// tools is every tool there is. Which of them a caller may use is refusal's.
var tools = slices.Concat(readers, surveyors, writers)

// define builds a tool from what it does. Its annotations follow from its
// audience: clients skip their confirmation for a read-only tool, so the two
// must not be able to disagree.
func define[In, Out any](
	a audience,
	t mcp.Tool,
	run func(context.Context, Dispatcher, Caller, In) (Out, error),
) toolDef {
	hints := mcp.ToolAnnotations{}
	if t.Annotations != nil {
		hints = *t.Annotations
	}
	hints.ReadOnlyHint = a == everyone
	hints.DestructiveHint = new(false)
	t.Annotations = &hints
	return toolDef{
		name:     t.Name,
		audience: a,
		register: func(s *mcp.Server, d Dispatcher) {
			mcp.AddTool(s, &t, func(
				ctx context.Context,
				req *mcp.CallToolRequest,
				in In,
			) (*mcp.CallToolResult, Out, error) {
				out, err := run(ctx, d, callerFrom(req), in)
				return nil, out, err
			})
		},
	}
}

// refusal is what c is told when it may not use t, empty when it may. It saves
// the assistant a call bound to fail; the API is what enforces it.
func refusal(c Caller, t toolDef) string {
	if t.audience == everyone {
		return ""
	}
	switch c.Block {
	case blockServer:
		return "This server does not let assistants make changes " +
			"(mcp.writes is off)."
	case blockUser:
		return "Changes by assistants are turned off on your Streamline " +
			"account page."
	case blockConnection:
		return "This connection is read-only. Connect the app again and " +
			"allow changes, or use a full API key."
	}
	requestOnly := c.User.Role == entuser.RoleRequestOnly
	switch {
	case t.audience == adders && requestOnly:
		return "This account can only file requests: use request_title."
	case t.audience == requesters && !requestOnly:
		return "This account adds titles directly: use add_title."
	}
	return ""
}

// newServer returns the server holding every tool in defs, each call and
// listing held to what its caller may use.
func newServer(
	impl *mcp.Implementation,
	d Dispatcher,
	defs []toolDef,
) *mcp.Server {
	s := mcp.NewServer(impl, &mcp.ServerOptions{
		// Without list-change notifications, which a stateless server has no
		// stream to send on.
		Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		// The protocol's default is public, and what is listed depends on the
		// caller.
		SetCacheable: func(_ context.Context, _ mcp.Request, c *mcp.Cacheable) {
			c.CacheScope = "private"
		},
	})
	byName := make(map[string]toolDef, len(defs))
	for _, t := range defs {
		t.register(s, d)
		byName[t.name] = t
	}
	s.AddReceivingMiddleware(guard, gate(byName))
	return s
}

// guard ties a request to the HTTP call it came in on, and keeps a panic in it
// from taking the process down. The SDK runs requests on goroutines of its
// own, past the router's Recoverer, and cancels them on a client that hangs up
// for the newest protocol version only.
func guard(next mcp.MethodHandler) mcp.MethodHandler {
	return func(
		ctx context.Context,
		method string,
		req mcp.Request,
	) (mcp.Result, error) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		if call, ok := ctx.Value(httpCallKey{}).(context.Context); ok {
			defer context.AfterFunc(call, cancel)()
		}

		var (
			res mcp.Result
			err error = errPanicked
		)
		func() {
			defer observability.RecoverPanic(ctx, "mcp request", nil)
			res, err = next(ctx, method, req)
		}()
		return res, err
	}
}

// gate leaves out of a listing the tools its caller may not use, and answers a
// call to one with the reason.
func gate(byName map[string]toolDef) mcp.Middleware {
	return func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(
			ctx context.Context,
			method string,
			req mcp.Request,
		) (mcp.Result, error) {
			switch method {
			case methodListTools:
				res, err := next(ctx, method, req)
				if err != nil {
					return nil, err
				}
				c, list := callerFrom(req), res.(*mcp.ListToolsResult)
				list.Tools = slices.DeleteFunc(list.Tools, func(t *mcp.Tool) bool {
					return refusal(c, byName[t.Name]) != ""
				})
				return list, nil
			case methodCallTool:
				t, ok := byName[req.GetParams().(*mcp.CallToolParamsRaw).Name]
				if !ok {
					// The SDK's to refuse. The name is whatever the client sent,
					// so it reaches no metric.
					return next(ctx, method, req)
				}
				return callTool(ctx, next, req, t)
			}
			return next(ctx, method, req)
		}
	}
}

// callTool runs one tool, or refuses it, and records which.
func callTool(
	ctx context.Context,
	next mcp.MethodHandler,
	req mcp.Request,
	t toolDef,
) (mcp.Result, error) {
	c := callerFrom(req)
	ctx, span := tracer.Start(ctx, "mcp.call_tool", trace.WithAttributes(
		semconv.GenAIToolName(t.name),
		attribute.String("mcp.scope", string(c.Scope)),
	))
	defer span.End()

	outcome, failure := outcomeError, error(errPanicked)
	defer func() {
		toolCalls.Add(ctx, 1, metric.WithAttributes(
			attribute.String("tool", t.name),
			attribute.String("outcome", outcome),
		))
		otelx.RecordSpanError(span, failure)
		if failure != nil {
			slog.InfoContext(ctx, "assistant tool call failed",
				"tool", t.name, "outcome", outcome, "error", failure)
			return
		}
		slog.InfoContext(ctx, "assistant tool called",
			"tool", t.name, "outcome", outcome)
	}()

	if text := refusal(c, t); text != "" {
		outcome, failure = outcomeRefused, errors.New(text)
		res := &mcp.CallToolResult{}
		res.SetError(failure)
		return res, nil
	}
	res, err := next(ctx, methodCallTool, req)
	if err != nil {
		failure = err
		return nil, err
	}
	if failure = res.(*mcp.CallToolResult).GetError(); failure == nil {
		outcome = outcomeSuccess
	}
	return res, nil
}
