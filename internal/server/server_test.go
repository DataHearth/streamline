package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	authmocks "github.com/datahearth/streamline/internal/auth/mocks"
	"github.com/datahearth/streamline/internal/oauth"
	"github.com/datahearth/streamline/internal/server/middleware"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("Server", Label("unit", "server"), func() {
	var (
		srv *Server
		ts  *httptest.Server
	)

	BeforeEach(func() {
		srv = New(Config{})
		ts = httptest.NewServer(srv.Router())
		DeferCleanup(func() { ts.Close() })
	})

	Describe("GET /health", func() {
		It("should return healthy status without auth", func() {
			resp, err := http.Get(ts.URL + "/health")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()

			Expect(resp.StatusCode).To(Equal(http.StatusOK))

			var body map[string]string
			err = json.NewDecoder(resp.Body).Decode(&body)
			Expect(err).NotTo(HaveOccurred())
			Expect(body["status"]).To(Equal("healthy"))
		})
	})

	// /health is registered before the auth middleware and answers without a
	// session, so it proves the headers come from the chain rather than from
	// any one handler.
	Describe("security headers", func() {
		It("should stamp every response, including pre-auth routes", func() {
			resp, err := http.Get(ts.URL + "/health")
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()

			Expect(resp.Header.Get("Content-Security-Policy")).
				To(ContainSubstring("frame-ancestors 'none'"))
			Expect(resp.Header.Get("X-Frame-Options")).To(Equal("DENY"))
			Expect(resp.Header.Get("X-Content-Type-Options")).To(Equal("nosniff"))
			Expect(resp.Header.Get("Referrer-Policy")).To(Equal("same-origin"))
			Expect(resp.Header.Get("Strict-Transport-Security")).To(BeEmpty())
		})
	})
})

var _ = Describe("MCP mounts", Label("unit", "server", "mcp"), func() {
	const issuer = "https://media.example"

	// start serves the whole router behind the real auth middleware. publicURL
	// decides whether there is an authorization server, as at boot.
	start := func(enabled bool, publicURL string) *httptest.Server {
		GinkgoHelper()
		configtest.Setup(map[string]any{
			"auth": map[string]any{"mode": "full"},
			"mcp":  map[string]any{"enabled": enabled},
			"server": map[string]any{
				"cors_origins": []string{"https://app.example"},
			},
		})
		GinkgoT().Setenv("STREAMLINE_PUBLIC_URL", publicURL)
		svc := authmocks.NewMockManager(GinkgoT())
		var signIn *oauth.Service
		if _, on := oauth.Issuer(); on {
			signIn = oauth.NewService(nil, nil)
		}
		ts := httptest.NewServer(New(Config{
			Auth:           svc,
			OAuth:          signIn,
			AuthMiddleware: middleware.NewAuth(svc, nil, authExcludePaths, nil),
		}).Router())
		DeferCleanup(ts.Close)
		return ts
	}

	call := func(ts *httptest.Server, method, path string) *http.Response {
		GinkgoHelper()
		req, err := http.NewRequest(method, ts.URL+path, nil)
		Expect(err).NotTo(HaveOccurred())
		resp, err := (&http.Client{
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}).Do(req)
		Expect(err).NotTo(HaveOccurred())
		resp.Body.Close()
		return resp
	}

	expectNotFound := func(ts *httptest.Server, method, path string) {
		GinkgoHelper()
		resp := call(ts, method, path)
		Expect(resp.StatusCode).To(Equal(http.StatusNotFound), path)
		Expect(resp.Header).NotTo(HaveKey("Location"), path)
	}

	It("answers 404 on every one of its paths while it is off", func() {
		ts := start(false, issuer)
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			expectNotFound(ts, method, "/mcp")
			expectNotFound(ts, method, "/oauth/token")
			expectNotFound(ts, method, "/.well-known/openid-configuration")
			expectNotFound(ts, method, "/.well-known/oauth-protected-resource/mcp")
		}
	})

	It("serves the endpoint and what signs an app in to it", func() {
		ts := start(true, issuer)
		resp := call(ts, http.MethodPost, "/mcp")
		Expect(resp.StatusCode).To(Equal(http.StatusUnauthorized))
		Expect(resp.Header.Get("WWW-Authenticate")).To(Equal(
			`Bearer resource_metadata="` + issuer +
				`/.well-known/oauth-protected-resource/mcp"`,
		))

		for _, path := range []string{
			"/.well-known/oauth-protected-resource",
			"/.well-known/oauth-protected-resource/mcp",
			"/.well-known/oauth-authorization-server",
		} {
			Expect(call(ts, http.MethodGet, path).StatusCode).
				To(Equal(http.StatusOK), path)
		}
		// No form in the body: refused by the endpoint, not by the router.
		Expect(call(ts, http.MethodPost, "/oauth/token").StatusCode).
			To(Equal(http.StatusBadRequest))

		expectNotFound(ts, http.MethodGet, "/.well-known/openid-configuration")
		expectNotFound(ts, http.MethodGet, "/.well-known/")
	})

	It("takes API keys only without an https public URL", func() {
		ts := start(true, "http://192.168.1.10:8080")
		resp := call(ts, http.MethodPost, "/mcp")
		Expect(resp.StatusCode).To(Equal(http.StatusUnauthorized))
		Expect(resp.Header.Get("WWW-Authenticate")).To(Equal("Bearer"))
		expectNotFound(ts, http.MethodPost, "/oauth/token")
		expectNotFound(ts, http.MethodGet, "/.well-known/oauth-authorization-server")
	})

	It("lets a listed origin's page call it", func() {
		ts := start(true, issuer)
		req, err := http.NewRequest(http.MethodOptions, ts.URL+"/mcp", nil)
		Expect(err).NotTo(HaveOccurred())
		req.Header.Set("Origin", "https://app.example")
		req.Header.Set("Access-Control-Request-Method", http.MethodPost)
		resp, err := http.DefaultClient.Do(req)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusNoContent))
		Expect(resp.Header.Get("Access-Control-Allow-Headers")).To(And(
			ContainSubstring("Mcp-Protocol-Version"),
			ContainSubstring("Mcp-Method"),
			ContainSubstring("Mcp-Name"),
		))
	})
})
