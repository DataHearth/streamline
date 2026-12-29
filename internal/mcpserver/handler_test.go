package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/onsi/gomega/gbytes"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
	"github.com/datahearth/streamline/ent/oauthgrant"
	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/oauth"
	"github.com/datahearth/streamline/internal/server/middleware"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
)

const (
	issuer    = "https://media.example"
	challenge = `Bearer resource_metadata="` + issuer +
		`/.well-known/oauth-protected-resource/mcp"`

	serverOff = "This server does not let assistants make changes " +
		"(mcp.writes is off)."
	userOff = "Changes by assistants are turned off on your Streamline " +
		"account page."
	readOnly = "This connection is read-only. Connect the app again and " +
		"allow changes, or use a full API key."
	requestInstead = "This account can only file requests: use request_title."
	addInstead     = "This account adds titles directly: use add_title."
)

type stubInput struct {
	ID int `json:"id,omitempty"`
}

type stubOutput struct {
	Title string `json:"title"`
}

// stubTools stand in for the real table: one of each audience, and two that
// misbehave.
func stubTools() []toolDef {
	post := func(path string) func(
		context.Context, Dispatcher, Caller, stubInput,
	) (stubOutput, error) {
		return func(
			ctx context.Context, d Dispatcher, c Caller, in stubInput,
		) (stubOutput, error) {
			var out stubOutput
			return out, d.Do(ctx, c, http.MethodPost, path, nil, in, &out)
		}
	}
	get := func(path string) func(
		context.Context, Dispatcher, Caller, stubInput,
	) (stubOutput, error) {
		return func(
			ctx context.Context, d Dispatcher, c Caller, _ stubInput,
		) (stubOutput, error) {
			var out stubOutput
			return out, d.Do(ctx, c, http.MethodGet, path, nil, nil, &out)
		}
	}
	return []toolDef{
		define(everyone, mcp.Tool{Name: "get_title"}, get("/api/v1/movies/1")),
		define(everyone, mcp.Tool{Name: "slow"}, get("/api/v1/slow")),
		define(everyone, mcp.Tool{Name: "broken"}, func(
			context.Context, Dispatcher, Caller, stubInput,
		) (stubOutput, error) {
			panic("a tool that panics")
		}),
		define(adders, mcp.Tool{Name: "add_title"}, post("/api/v1/movies")),
		define(
			requesters,
			mcp.Tool{Name: "request_title"},
			post("/api/v1/requests"),
		),
	}
}

type apiCall struct {
	method, path, requestID string
	userID                  uint32
}

// app is /mcp in front of a stub API, behind the real auth middleware and on a
// real store.
type app struct {
	ctx    context.Context
	client *ent.Client
	store  *db.DB
	auth   auth.Manager
	srv    *httptest.Server
	// abandoned closes when the API's slow answer loses its caller.
	abandoned chan struct{}
	reached   chan struct{}
	// over ends the slow answer with the spec: the server waits for it to close.
	over chan struct{}

	mu    sync.Mutex
	calls []apiCall
}

func newApp(overrides ...map[string]any) *app {
	GinkgoHelper()
	cfg := map[string]any{
		"auth": map[string]any{"session_secret": "test-secret-key-for-jwt"},
		"mcp":  map[string]any{"enabled": true, "writes": true},
	}
	configtest.Setup(append([]map[string]any{cfg}, overrides...)...)
	GinkgoT().Setenv("STREAMLINE_PUBLIC_URL", issuer)

	a := &app{
		ctx:       context.Background(),
		abandoned: make(chan struct{}),
		reached:   make(chan struct{}),
		over:      make(chan struct{}),
	}
	a.client = dbtest.SetupTestDB(a.ctx)
	DeferCleanup(func() { Expect(a.client.Close()).To(Succeed()) })
	a.store = db.New(a.client)
	var err error
	a.auth, err = auth.New(a.store)
	Expect(err).NotTo(HaveOccurred())

	r := chi.NewRouter()
	r.Use(chimw.RequestID)
	r.Use(middleware.Recoverer)
	r.Use(middleware.NewAuth(a.auth, nil, []string{"/mcp"}, nil))
	r.Get("/api/v1/movies/{id}", a.record)
	r.Get("/api/v1/movies", a.record)
	r.Post("/api/v1/movies", a.record)
	r.Post("/api/v1/requests", a.record)
	r.Get("/api/v1/backups", a.record)
	r.Get("/api/v1/slow", func(_ http.ResponseWriter, r *http.Request) {
		close(a.reached)
		select {
		case <-r.Context().Done():
			close(a.abandoned)
		case <-a.over:
		}
	})
	r.Handle("/mcp", newHandler(
		r,
		a.auth,
		oauth.NewService(a.store, nil),
		auth.NewLimiter(20, time.Hour),
		stubTools(),
	))
	a.srv = httptest.NewServer(r)
	DeferCleanup(a.srv.Close)
	DeferCleanup(func() { close(a.over) })
	return a
}

func (a *app) record(w http.ResponseWriter, r *http.Request) {
	defer GinkgoRecover()
	a.mu.Lock()
	a.calls = append(a.calls, apiCall{
		method:    r.Method,
		path:      r.URL.Path,
		requestID: chimw.GetReqID(r.Context()),
		userID:    auth.ClaimsFromContext(r.Context()).UserID,
	})
	a.mu.Unlock()
	Expect(json.NewEncoder(w).Encode(stubOutput{Title: "Alien"})).To(Succeed())
}

func (a *app) apiCalls() []apiCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.calls
}

func (a *app) user(role entuser.Role) *ent.User {
	GinkgoHelper()
	u, err := a.auth.CreateUserDirect(
		a.ctx, string(role)+"@example.com", "password123", string(role), "",
	)
	Expect(err).NotTo(HaveOccurred())
	return u
}

func (a *app) key(u *ent.User, scope apikey.Scope) http.Header {
	GinkgoHelper()
	raw, _, err := a.auth.CreateAPIKey(
		a.ctx, u.ID, auth.APIKeySpec{Name: "key", Scope: scope},
	)
	Expect(err).NotTo(HaveOccurred())
	return http.Header{"X-Api-Key": {raw}}
}

// connect stores a connected app of u and returns the header that carries its
// access token.
func (a *app) connect(u *ent.User, scope apikey.Scope) http.Header {
	GinkgoHelper()
	token := "sla_" + string(u.Role)
	_, err := a.store.UpsertOAuthGrant(a.ctx, db.UpsertOAuthGrantParams{
		OwnerID:           u.ID,
		OwnerPasswordHash: u.PasswordHash,
		ClientID:          "https://claude.ai/client.json",
		ClientName:        "Claude",
		ClientHost:        "claude.ai",
		Scope:             oauthgrant.Scope(scope),
		AccessTokenHash:   sha256Hex(token),
		AccessExpiresAt:   time.Now().Add(time.Hour),
		RefreshTokenHash:  sha256Hex("slr_" + string(u.Role)),
		RefreshFamilyHash: "family-" + string(u.Role),
		RefreshExpiresAt:  time.Now().Add(24 * time.Hour),
	})
	Expect(err).NotTo(HaveOccurred())
	return bearer(token)
}

func sha256Hex(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func bearer(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

type rpcAnswer struct {
	Result struct {
		Tools []struct {
			Name        string `json:"name"`
			Annotations struct {
				ReadOnlyHint    bool  `json:"readOnlyHint"`
				DestructiveHint *bool `json:"destructiveHint"`
			} `json:"annotations"`
		} `json:"tools"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent stubOutput `json:"structuredContent"`
		IsError           bool       `json:"isError"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

func (a *app) request(
	ctx context.Context, credential http.Header, method string, params any,
) *http.Request {
	GinkgoHelper()
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": method, "params": params,
	})
	Expect(err).NotTo(HaveOccurred())
	req, err := http.NewRequestWithContext(
		ctx, http.MethodPost, a.srv.URL+"/mcp", bytes.NewReader(body),
	)
	Expect(err).NotTo(HaveOccurred())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	maps.Copy(req.Header, credential)
	return req
}

func send(req *http.Request) (*http.Response, []byte) {
	GinkgoHelper()
	resp, err := http.DefaultClient.Do(req)
	Expect(err).NotTo(HaveOccurred())
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	Expect(err).NotTo(HaveOccurred())
	return resp, body
}

func (a *app) rpc(credential http.Header, method string, params any) rpcAnswer {
	GinkgoHelper()
	resp, body := send(a.request(a.ctx, credential, method, params))
	Expect(resp.StatusCode).To(Equal(http.StatusOK), string(body))
	var answer rpcAnswer
	Expect(json.Unmarshal(body, &answer)).To(Succeed())
	return answer
}

func (a *app) listed(credential http.Header) []string {
	GinkgoHelper()
	tools := a.rpc(credential, "tools/list", nil).Result.Tools
	names := make([]string, 0, len(tools))
	for _, t := range tools {
		names = append(names, t.Name)
	}
	return names
}

func (a *app) call(credential http.Header, tool string) rpcAnswer {
	GinkgoHelper()
	return a.rpc(credential, "tools/call", map[string]any{"name": tool})
}

func (a *app) expectRefused(credential http.Header, tool, text string) {
	GinkgoHelper()
	before := len(a.apiCalls())
	answer := a.call(credential, tool)
	Expect(answer.Result.IsError).To(BeTrue())
	Expect(answer.Result.Content).To(HaveLen(1))
	Expect(answer.Result.Content[0].Text).To(Equal(text))
	Expect(a.apiCalls()).To(HaveLen(before), "a refused call reached the API")
}

func (a *app) expectDone(credential http.Header, tool string) {
	GinkgoHelper()
	before := len(a.apiCalls())
	answer := a.call(credential, tool)
	Expect(answer.Error).To(BeNil())
	Expect(answer.Result.IsError).To(BeFalse(), "%v", answer.Result.Content)
	Expect(answer.Result.StructuredContent.Title).To(Equal("Alien"))
	Expect(a.apiCalls()).To(HaveLen(before + 1))
}

type failingKeys struct{}

func (failingKeys) ValidateAPIKey(
	context.Context, string,
) (*ent.ApiKey, error) {
	return nil, errors.New("disk on fire")
}

var (
	readTools    = []string{"get_title", "slow", "broken"}
	memberTools  = append([]string{"add_title"}, readTools...)
	requestTools = append([]string{"request_title"}, readTools...)
)

var _ = Describe("Handler", Label("unit", "mcp"), func() {
	Describe("authentication", func() {
		expectChallenge := func(a *app, credential http.Header) {
			GinkgoHelper()
			resp, _ := send(a.request(a.ctx, credential, "tools/list", nil))
			Expect(resp.StatusCode).To(Equal(http.StatusUnauthorized))
			Expect(resp.Header.Values("WWW-Authenticate")).
				To(Equal([]string{challenge}))
		}

		It("sends a caller without a credential to the metadata, naming no scope",
			func() {
				a := newApp()
				expectChallenge(a, nil)
				expectChallenge(a, http.Header{"Authorization": {"Basic YTpi"}})
				Expect(challenge).NotTo(ContainSubstring("scope="))
			})

		It("answers an unknown and an expired access token alike", func() {
			a := newApp()
			expectChallenge(a, bearer("sla_nobody"))

			token := a.connect(a.user(entuser.RoleMember), apikey.ScopeFull)
			Expect(a.client.OAuthGrant.Update().
				SetAccessExpiresAt(time.Now().Add(-time.Second)).
				Exec(a.ctx)).To(Succeed())
			expectChallenge(a, token)
		})

		It("does not take a trusted address for a credential", func() {
			a := newApp(map[string]any{"auth": map[string]any{
				"session_secret":   "test-secret-key-for-jwt",
				"mode":             "trusted-network",
				"trusted_networks": []string{"127.0.0.0/8", "::1/128"},
				"trusted_role":     "admin",
			}})
			resp, err := http.Get(a.srv.URL + "/api/v1/movies")
			Expect(err).NotTo(HaveOccurred())
			resp.Body.Close()
			Expect(resp.StatusCode).To(Equal(http.StatusOK),
				"the address is not trusted, so this spec proves nothing")

			expectChallenge(a, nil)
		})

		It("does not take a signed-in session for one either", func() {
			a := newApp()
			u := a.user(entuser.RoleAdmin)
			token, err := a.auth.Login(
				a.ctx, u.Email, "password123", auth.SessionMeta{},
			)
			Expect(err).NotTo(HaveOccurred())
			expectChallenge(a, bearer(token))
			expectChallenge(a, http.Header{
				"Cookie": {auth.SessionCookie + "=" + token},
			})
		})

		It("issues tokens that are worth nothing on the API", func() {
			a := newApp()
			token := a.connect(a.user(entuser.RoleAdmin), apikey.ScopeFull)
			a.expectDone(token, "get_title")

			for _, header := range []http.Header{
				token,
				{"X-Api-Key": {token.Get("Authorization")[len("Bearer "):]}},
			} {
				req, err := http.NewRequest(
					http.MethodGet, a.srv.URL+"/api/v1/movies", nil,
				)
				Expect(err).NotTo(HaveOccurred())
				req.Header = header
				resp, _ := send(req)
				Expect(resp.StatusCode).To(Equal(http.StatusUnauthorized))
			}
		})

		It("takes an API key through either header", func() {
			a := newApp()
			key := a.key(a.user(entuser.RoleMember), apikey.ScopeRead)
			Expect(a.listed(key)).To(ConsistOf(readTools))
			a.expectDone(key, "get_title")

			raw := key.Get("X-API-Key")
			a.expectDone(bearer(raw), "get_title")
			a.expectDone(
				http.Header{"Authorization": {"bearer " + raw}}, "get_title",
			)
		})

		It("meters invalid API keys and not invalid access tokens", func() {
			a := newApp()
			for range 25 {
				expectChallenge(a, bearer("sla_nobody"))
			}
			for range 20 {
				expectChallenge(a, bearer("wrong"))
			}
			resp, _ := send(a.request(a.ctx, bearer("wrong"), "tools/list", nil))
			Expect(resp.StatusCode).To(Equal(http.StatusTooManyRequests))
			Expect(resp.Header.Get("Retry-After")).NotTo(BeEmpty())

			// The address is over its budget; a working key still is one.
			key := a.key(a.user(entuser.RoleMember), apikey.ScopeRead)
			a.expectDone(key, "get_title")
		})

		It("answers a failing store as unavailable, without its reason", func() {
			a := newApp()
			token := a.connect(a.user(entuser.RoleMember), apikey.ScopeRead)
			Expect(a.client.Close()).To(Succeed())
			resp, body := send(a.request(a.ctx, token, "tools/list", nil))
			Expect(resp.StatusCode).To(Equal(http.StatusServiceUnavailable))
			Expect(string(body)).To(Equal("service unavailable\n"))

			rr := httptest.NewRecorder()
			newHandler(http.NotFoundHandler(), failingKeys{}, nil, nil, nil).
				ServeHTTP(rr, a.request(a.ctx, bearer("key"), "tools/list", nil))
			Expect(rr.Code).To(Equal(http.StatusServiceUnavailable))
			Expect(rr.Body.String()).To(Equal("service unavailable\n"))
		})

		It("gives a tool the caller and not the credential", func() {
			a := newApp()
			u := a.user(entuser.RoleMember)
			raw := a.key(u, apikey.ScopeRead).Get("X-API-Key")

			var (
				claims  *auth.Claims
				headers http.Header
			)
			probe := toolDef{
				name: "probe",
				register: func(s *mcp.Server, _ Dispatcher) {
					mcp.AddTool(s, &mcp.Tool{Name: "probe"}, func(
						ctx context.Context, req *mcp.CallToolRequest, _ stubInput,
					) (*mcp.CallToolResult, stubOutput, error) {
						claims = auth.ClaimsFromContext(ctx)
						headers = req.GetExtra().Header
						return nil, stubOutput{}, nil
					})
				},
			}
			h := newHandler(
				http.NotFoundHandler(), a.auth, nil, nil, []toolDef{probe},
			)
			for _, name := range []string{"X-Api-Key", "Authorization"} {
				claims, headers = nil, nil
				credential := http.Header{
					name:     {raw},
					"Cookie": {auth.SessionCookie + "=" + raw},
				}
				if name == "Authorization" {
					credential.Set(name, "Bearer "+raw)
				}
				rr := httptest.NewRecorder()
				h.ServeHTTP(rr, a.request(
					a.ctx, credential, "tools/call",
					map[string]any{"name": "probe"},
				))
				Expect(rr.Code).To(Equal(http.StatusOK), rr.Body.String())
				Expect(claims).NotTo(BeNil())
				Expect(claims.UserID).To(Equal(u.ID))
				Expect(headers).NotTo(BeEmpty())
				for _, values := range headers {
					Expect(values).NotTo(ContainElement(ContainSubstring(raw)))
				}
			}
		})

		It("has nowhere to send a caller while OAuth is off", func() {
			a := newApp()
			rr := httptest.NewRecorder()
			newHandler(http.NotFoundHandler(), a.auth, nil, nil, nil).
				ServeHTTP(rr, a.request(a.ctx, bearer("sla_x"), "tools/list", nil))
			Expect(rr.Code).To(Equal(http.StatusUnauthorized))
			Expect(rr.Header().Get("WWW-Authenticate")).To(Equal("Bearer"))
		})
	})

	It("serves a public host name on a loopback connection", func() {
		a := newApp()
		req := a.request(
			a.ctx,
			a.connect(a.user(entuser.RoleMember), apikey.ScopeRead),
			"tools/list", nil,
		)
		req.Host = "media.example"
		resp, _ := send(req)
		Expect(resp.StatusCode).To(Equal(http.StatusOK))
	})

	It("speaks the protocol to a real client", func() {
		a := newApp()
		key := a.key(a.user(entuser.RoleMember), apikey.ScopeFull)
		client := mcp.NewClient(&mcp.Implementation{Name: "spec"}, nil)
		session, err := client.Connect(a.ctx, &mcp.StreamableClientTransport{
			Endpoint: a.srv.URL + "/mcp",
			HTTPClient: &http.Client{Transport: roundTripper(
				func(r *http.Request) (*http.Response, error) {
					r = r.Clone(r.Context())
					r.Header.Set("X-API-Key", key.Get("X-API-Key"))
					return http.DefaultTransport.RoundTrip(r)
				},
			)},
		}, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(session.Close)

		tools, err := session.ListTools(a.ctx, nil)
		Expect(err).NotTo(HaveOccurred())
		Expect(tools.Tools).To(HaveLen(len(memberTools)))
		Expect(tools.CacheScope).To(Equal("private"))
		res, err := session.CallTool(a.ctx, &mcp.CallToolParams{
			Name: "add_title", Arguments: stubInput{ID: 1},
		})
		Expect(err).NotTo(HaveOccurred())
		Expect(res.IsError).To(BeFalse())
	})

	Describe("tools", func() {
		It("lists what the caller's scope and role allow", func() {
			a := newApp()
			member := a.user(entuser.RoleMember)
			admin := a.user(entuser.RoleAdmin)
			requester := a.user(entuser.RoleRequestOnly)

			for _, u := range []*ent.User{member, admin, requester} {
				Expect(a.listed(a.connect(u, apikey.ScopeRead))).
					To(ConsistOf(readTools))
			}
			Expect(a.listed(a.connect(member, apikey.ScopeFull))).
				To(ConsistOf(memberTools))
			Expect(a.listed(a.connect(admin, apikey.ScopeFull))).
				To(ConsistOf(memberTools))
			Expect(a.listed(a.connect(requester, apikey.ScopeFull))).
				To(ConsistOf(requestTools))
		})

		It("marks a tool read-only by its audience, and none destructive", func() {
			a := newApp()
			key := a.key(a.user(entuser.RoleMember), apikey.ScopeFull)
			for _, t := range a.rpc(key, "tools/list", nil).Result.Tools {
				Expect(t.Annotations.ReadOnlyHint).
					To(Equal(t.Name != "add_title"), t.Name)
				Expect(t.Annotations.DestructiveHint).
					To(HaveValue(BeFalse()), t.Name)
			}
		})

		It("refuses a tool the caller was not listed, in words", func() {
			a := newApp()
			member := a.user(entuser.RoleMember)
			requester := a.user(entuser.RoleRequestOnly)

			a.expectRefused(
				a.connect(member, apikey.ScopeRead), "add_title", readOnly,
			)
			full := a.connect(member, apikey.ScopeFull)
			a.expectRefused(full, "request_title", addInstead)
			a.expectDone(full, "add_title")

			full = a.connect(requester, apikey.ScopeFull)
			a.expectRefused(full, "add_title", requestInstead)
			a.expectDone(full, "request_title")
		})

		It("reads only while the server's or the user's switch is off", func() {
			a := newApp()
			u := a.user(entuser.RoleMember)
			callers := []http.Header{
				a.connect(u, apikey.ScopeFull), a.key(u, apikey.ScopeFull),
			}
			expect := func(refusal string) {
				GinkgoHelper()
				for _, c := range callers {
					if refusal == "" {
						Expect(a.listed(c)).To(ConsistOf(memberTools))
						a.expectDone(c, "add_title")
						continue
					}
					Expect(a.listed(c)).To(ConsistOf(readTools))
					a.expectRefused(c, "add_title", refusal)
					a.expectDone(c, "get_title")
				}
			}
			setServer := func(writes bool) {
				GinkgoHelper()
				configtest.Setup(map[string]any{
					"auth": map[string]any{
						"session_secret": "test-secret-key-for-jwt",
					},
					"mcp": map[string]any{"enabled": true, "writes": writes},
				})
			}
			setUser := func(writes bool) {
				GinkgoHelper()
				Expect(a.client.User.UpdateOneID(u.ID).
					SetAssistantWrites(writes).
					Exec(a.ctx)).To(Succeed())
			}

			expect("")
			setServer(false)
			expect(serverOff)
			setServer(true)
			setUser(false)
			expect(userOff)
			setUser(true)
			expect("")
		})

		It("acts with the role the user has now", func() {
			a := newApp()
			u := a.user(entuser.RoleMember)
			token := a.connect(u, apikey.ScopeFull)
			a.expectDone(token, "add_title")

			Expect(a.client.User.UpdateOneID(u.ID).
				SetRole(entuser.RoleRequestOnly).
				Exec(a.ctx)).To(Succeed())
			a.expectRefused(token, "add_title", requestInstead)

			Expect(a.client.User.DeleteOneID(u.ID).Exec(a.ctx)).To(Succeed())
			resp, _ := send(a.request(a.ctx, token, "tools/list", nil))
			Expect(resp.StatusCode).To(Equal(http.StatusUnauthorized))
		})

		It("calls the API as the user, under the request's id", func() {
			a := newApp()
			u := a.user(entuser.RoleMember)
			req := a.request(
				a.ctx, a.connect(u, apikey.ScopeFull),
				"tools/call", map[string]any{"name": "add_title"},
			)
			req.Header.Set("X-Request-Id", "outer")
			send(req)
			Expect(a.apiCalls()).To(Equal([]apiCall{{
				method: http.MethodPost, path: "/api/v1/movies",
				requestID: "outer", userID: u.ID,
			}}))
		})

		It("leaves an unknown tool to the protocol", func() {
			a := newApp()
			key := a.key(a.user(entuser.RoleMember), apikey.ScopeFull)
			Expect(a.call(key, "delete_everything").Error.Message).
				To(ContainSubstring("unknown tool"))
		})

		It("survives a tool that panics", func() {
			a := newApp()
			key := a.key(a.user(entuser.RoleMember), apikey.ScopeRead)
			answer := a.call(key, "broken")
			Expect(answer.Error).NotTo(BeNil())
			Expect(answer.Error.Message).To(Equal("internal error"))
			a.expectDone(key, "get_title")
		})

		It("stops working for a client that hung up", func() {
			a := newApp()
			key := a.key(a.user(entuser.RoleMember), apikey.ScopeRead)
			ctx, hangUp := context.WithCancel(a.ctx)
			DeferCleanup(hangUp)
			req := a.request(
				ctx, key, "tools/call", map[string]any{"name": "slow"},
			)
			go func() {
				defer GinkgoRecover()
				resp, err := http.DefaultClient.Do(req)
				if err == nil {
					resp.Body.Close()
				}
			}()
			Eventually(a.reached).Should(BeClosed())
			hangUp()
			Eventually(a.abandoned).Should(BeClosed())
		})

		It("logs each call with what came of it", func() {
			logs := gbytes.NewBuffer()
			GinkgoWriter.TeeTo(logs)
			DeferCleanup(GinkgoWriter.ClearTeeWriters)

			a := newApp()
			token := a.connect(a.user(entuser.RoleMember), apikey.ScopeFull)
			a.call(token, "get_title")
			Expect(logs).To(gbytes.Say("tool=get_title outcome=success"))
			a.call(token, "request_title")
			Expect(logs).To(gbytes.Say("tool=request_title outcome=refused"))
			a.call(token, "broken")
			Expect(logs).To(gbytes.Say("tool=broken outcome=error"))
		})
	})
})

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}
