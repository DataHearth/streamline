package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/server/restapi"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

const callerID = 7

// refused is an answer outside 2xx.
type refused struct {
	status        int
	code, message string
}

// answer builds a reply from the request.
type answer func(r *http.Request, body []byte) any

type fakeCall struct {
	method, path string
	query        url.Values
	body         string
}

func (c fakeCall) String() string { return c.method + " " + c.path }

// fakeAPI answers canned replies, keyed "METHOD /path" below /api/v1, and
// holds every request to the routes and parameters the real API has.
type fakeAPI struct {
	contract http.Handler
	answers  map[string]any
	// lenient answers an empty object where there is no canned reply.
	lenient bool

	mu    sync.Mutex
	calls []fakeCall
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	defer GinkgoRecover()
	body, err := io.ReadAll(r.Body)
	Expect(err).NotTo(HaveOccurred())
	path := strings.TrimPrefix(r.URL.Path, "/api/v1")

	probe := httptest.NewRecorder()
	check := r.Clone(r.Context())
	check.Body = io.NopCloser(bytes.NewReader(body))
	f.contract.ServeHTTP(probe, check)
	Expect(probe.Code).To(Equal(http.StatusNotImplemented),
		"the API has no %s %s: %s", r.Method, r.URL, probe.Body)

	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{
		r.Method, path, r.URL.Query(), string(body),
	})
	f.mu.Unlock()

	reply, ok := f.answers[r.Method+" "+path]
	if !ok && f.lenient {
		reply, ok = struct{}{}, true
	}
	Expect(ok).To(BeTrue(), "no answer for %s %s", r.Method, path)
	if build, ok := reply.(answer); ok {
		reply = build(r, body)
	}
	switch v := reply.(type) {
	case nil:
		w.WriteHeader(http.StatusNoContent)
	case refused:
		w.WriteHeader(v.status)
		Expect(json.NewEncoder(w).Encode(restapi.Error{
			Message: v.message, Code: &v.code,
		})).To(Succeed())
	default:
		Expect(json.NewEncoder(w).Encode(v)).To(Succeed())
	}
}

func (f *fakeAPI) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	for i, c := range f.calls {
		out[i] = c.String()
	}
	return out
}

func (f *fakeAPI) last() fakeCall {
	GinkgoHelper()
	f.mu.Lock()
	defer f.mu.Unlock()
	Expect(f.calls).NotTo(BeEmpty())
	return f.calls[len(f.calls)-1]
}

var ownerFixture = ent.User{
	ID: callerID, Role: entuser.RoleMember, AssistantWrites: true,
}

type oneKey struct{ role entuser.Role }

func (k oneKey) ValidateAPIKey(context.Context, string) (*ent.ApiKey, error) {
	return &ent.ApiKey{
		ID: 1, Scope: apikey.ScopeFull,
		Edges: ent.ApiKeyEdges{Owner: &ent.User{
			ID: callerID, Role: k.role, AssistantWrites: true,
		}},
	}, nil
}

// toolbox is /mcp with the real tools in front of a fake API.
type toolbox struct {
	*fakeAPI
	mcp http.Handler
}

func newToolbox(role entuser.Role, answers map[string]any) *toolbox {
	GinkgoHelper()
	configtest.Setup(map[string]any{
		"mcp": map[string]any{"enabled": true, "writes": true},
	})
	api := &fakeAPI{
		contract: restapi.HandlerWithOptions(
			restapi.Unimplemented{},
			restapi.ChiServerOptions{BaseURL: "/api/v1"},
		),
		answers: answers,
	}
	return &toolbox{api, NewHandler(api, oneKey{role}, nil, nil)}
}

type toolAnswer struct {
	Result struct {
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent json.RawMessage `json:"structuredContent"`
		IsError           bool            `json:"isError"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (t *toolbox) rpc(ctx context.Context, method string, params, out any) {
	GinkgoHelper()
	body := must(json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	}))
	req := httptest.NewRequestWithContext(
		ctx, http.MethodPost, "/mcp", bytes.NewReader(body),
	)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("X-API-Key", "key")
	rr := httptest.NewRecorder()
	t.mcp.ServeHTTP(rr, req)
	Expect(rr.Code).To(Equal(http.StatusOK), rr.Body.String())
	Expect(json.Unmarshal(rr.Body.Bytes(), out)).To(Succeed(), rr.Body.String())
}

func (t *toolbox) callIn(
	ctx context.Context, tool string, args any,
) toolAnswer {
	GinkgoHelper()
	var a toolAnswer
	t.rpc(ctx, methodCallTool, map[string]any{
		"name": tool, "arguments": args,
	}, &a)
	return a
}

// list is the tools the caller is offered.
func (t *toolbox) list() []*mcp.Tool {
	GinkgoHelper()
	var a struct {
		Result mcp.ListToolsResult `json:"result"`
	}
	t.rpc(context.Background(), methodListTools, map[string]any{}, &a)
	return a.Result.Tools
}

func must[T any](v T, err error) T {
	GinkgoHelper()
	Expect(err).NotTo(HaveOccurred())
	return v
}

// ask calls a tool that must work, and reads its answer.
func ask[T any](t *toolbox, tool string, args any) T {
	GinkgoHelper()
	a := t.callIn(context.Background(), tool, args)
	Expect(a.Error).To(BeNil())
	Expect(a.Result.IsError).To(BeFalse(), "%v", a.Result.Content)
	var out T
	Expect(json.Unmarshal(a.Result.StructuredContent, &out)).To(Succeed())
	return out
}

// refusal calls a tool that must fail, and returns the text the model reads.
func (t *toolbox) refusal(tool string, args any) string {
	GinkgoHelper()
	a := t.callIn(context.Background(), tool, args)
	Expect(a.Error).To(BeNil())
	Expect(a.Result.IsError).To(BeTrue(), "%s", a.Result.StructuredContent)
	Expect(a.Result.Content).To(HaveLen(1))
	return a.Result.Content[0].Text
}

type args = map[string]any

func items[T any](rows ...T) page[T] {
	if rows == nil {
		rows = []T{}
	}
	return page[T]{Items: rows, Total: uint32(len(rows))}
}

// paged answers a list the way the API does, by page and limit.
func paged[T any](rows []T) answer {
	return func(r *http.Request, _ []byte) any {
		var p struct{ page, limit int }
		q := r.URL.Query()
		Expect(json.Unmarshal([]byte(q.Get("page")), &p.page)).To(Succeed())
		Expect(json.Unmarshal([]byte(q.Get("limit")), &p.limit)).To(Succeed())
		from := min((p.page-1)*p.limit, len(rows))
		to := min(from+p.limit, len(rows))
		return page[T]{Items: rows[from:to], Total: uint32(len(rows))}
	}
}
