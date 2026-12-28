package middleware

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	g "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/auth"
	mocks "github.com/datahearth/streamline/internal/server/middleware/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/utils/httputil"
)

// keyOf is an API key row as ValidateAPIKey returns it: owner loaded.
func keyOf(u *ent.User, scope apikey.Scope) *ent.ApiKey {
	return &ent.ApiKey{
		ID: 9, Name: "tv", Scope: scope, Edges: ent.ApiKeyEdges{Owner: u},
	}
}

var _ = g.Describe("authenticateAPI", g.Label("unit"), func() {
	const (
		sessionToken = "session.cookie.value"
		bearerToken  = "bearer.jwt.token"
		apiKey       = "test-api-key"
		jti          = "session-jti"
	)
	var (
		svc    *mocks.MockAuthenticator
		next   http.Handler
		claims *auth.Claims
		user   *ent.User
	)

	g.BeforeEach(func() {
		svc = mocks.NewMockAuthenticator(g.GinkgoT())
		claims = &auth.Claims{
			UserID: 1,
			Email:  "u@example.com",
			Role:   "admin",
			JTI:    jti,
		}
		user = &ent.User{
			ID:    1,
			Email: "u@example.com",
			Role:  entuser.Role("admin"),
		}
		next = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
	})

	g.Context("session cookie on /api/v1", func() {
		g.It("accepts a valid cookie when Sec-Fetch-Site is same-origin", func() {
			svc.EXPECT().ValidateToken(sessionToken).Return(claims, nil).Once()
			svc.EXPECT().ValidateSession(mock.Anything, jti).Return(nil).Once()
			svc.EXPECT().TouchSessionAsync(jti).Return().Once()

			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			req.AddCookie(
				&http.Cookie{Name: auth.SessionCookie, Value: sessionToken},
			)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusOK))
		})

		g.It("rejects a cookie when Sec-Fetch-Site is cross-site", func() {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/movies", nil)
			req.AddCookie(
				&http.Cookie{Name: auth.SessionCookie, Value: sessionToken},
			)
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusUnauthorized))
		})

		g.It(
			"rejects a POST cookie when Sec-Fetch-Site and Origin are absent",
			func() {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/movies", nil)
				req.AddCookie(
					&http.Cookie{Name: auth.SessionCookie, Value: sessionToken},
				)
				rr := httptest.NewRecorder()

				authenticateAPI(svc, nil, next, rr, req)

				Expect(rr.Code).To(Equal(http.StatusUnauthorized))
			},
		)

		// A plain-http LAN install gets no Sec-Fetch-*, and Fetch omits Origin
		// on a same-origin GET, so the SPA's every read arrives with only a
		// Referer to prove where it came from.
		g.It("accepts a GET cookie on a same-origin Referer alone", func() {
			svc.EXPECT().ValidateToken(sessionToken).Return(claims, nil).Once()
			svc.EXPECT().ValidateSession(mock.Anything, jti).Return(nil).Once()
			svc.EXPECT().TouchSessionAsync(jti).Return().Once()

			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			req.AddCookie(
				&http.Cookie{Name: auth.SessionCookie, Value: sessionToken},
			)
			req.Header.Set("Referer", "http://"+req.Host+"/movies")
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusOK))
		})

		g.It("rejects a GET cookie carrying a foreign Referer", func() {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			req.AddCookie(
				&http.Cookie{Name: auth.SessionCookie, Value: sessionToken},
			)
			req.Header.Set("Referer", "http://evil.example/movies")
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusUnauthorized))
		})

		g.It("rejects a POST cookie even with a same-origin Referer", func() {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/movies", nil)
			req.AddCookie(
				&http.Cookie{Name: auth.SessionCookie, Value: sessionToken},
			)
			req.Header.Set("Referer", "http://"+req.Host+"/movies")
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusUnauthorized))
		})

		g.It("keeps a present Sec-Fetch-Site authoritative over Referer", func() {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			req.AddCookie(
				&http.Cookie{Name: auth.SessionCookie, Value: sessionToken},
			)
			req.Header.Set("Sec-Fetch-Site", "cross-site")
			req.Header.Set("Referer", "http://"+req.Host+"/movies")
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusUnauthorized))
		})

		g.It("rejects a cookie whose session has been revoked", func() {
			svc.EXPECT().ValidateToken(sessionToken).Return(claims, nil).Once()
			svc.EXPECT().
				ValidateSession(mock.Anything, jti).
				Return(auth.ErrSessionRevoked).
				Once()

			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			req.AddCookie(
				&http.Cookie{Name: auth.SessionCookie, Value: sessionToken},
			)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusUnauthorized))
		})

		g.It("answers 503 when the session lookup itself failed", func() {
			// A DB failure is not a verdict about the credential. Answering
			// 401 here signs every user out for the duration of the outage
			// and the re-login storm lands on the same database.
			svc.EXPECT().ValidateToken(sessionToken).Return(claims, nil).Once()
			svc.EXPECT().
				ValidateSession(mock.Anything, jti).
				Return(errors.New("query session: database is locked")).
				Once()

			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			req.AddCookie(
				&http.Cookie{Name: auth.SessionCookie, Value: sessionToken},
			)
			req.Header.Set("Sec-Fetch-Site", "same-origin")
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusServiceUnavailable))
		})

		g.It("answers 503 on a bearer token whose session lookup failed", func() {
			svc.EXPECT().ValidateToken(bearerToken).Return(claims, nil).Once()
			svc.EXPECT().
				ValidateSession(mock.Anything, jti).
				Return(errors.New("query session: database is locked")).
				Once()

			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			req.Header.Set("Authorization", "Bearer "+bearerToken)
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusServiceUnavailable))
		})
	})

	g.Context("existing auth transports stay intact", func() {
		g.It("accepts a Bearer token regardless of Sec-Fetch-Site", func() {
			svc.EXPECT().ValidateToken(bearerToken).Return(claims, nil).Once()
			svc.EXPECT().ValidateSession(mock.Anything, jti).Return(nil).Once()
			svc.EXPECT().TouchSessionAsync(jti).Return().Once()

			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			req.Header.Set("Authorization", "Bearer "+bearerToken)
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusOK))
		})

		g.It("accepts an X-API-Key regardless of Sec-Fetch-Site", func() {
			svc.EXPECT().
				ValidateAPIKey(mock.Anything, apiKey).
				Return(keyOf(user, apikey.ScopeFull), nil).
				Once()

			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			req.Header.Set("X-API-Key", apiKey)
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusOK))
		})

		g.It("rejects an unauthenticated request with no credentials", func() {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusUnauthorized))
		})
	})

	g.Context("identity endpoints via API key", func() {
		keyed := func(method, path string) int {
			g.GinkgoHelper()
			svc.EXPECT().
				ValidateAPIKey(mock.Anything, apiKey).
				Return(keyOf(user, apikey.ScopeFull), nil).
				Once()
			req := httptest.NewRequest(method, path, nil)
			req.Header.Set("X-API-Key", apiKey)
			rr := httptest.NewRecorder()
			authenticateAPI(svc, nil, next, rr, req)
			return rr.Code
		}

		g.DescribeTable(
			"mutations are refused with 403",
			func(method, path string) {
				Expect(keyed(method, path)).To(Equal(http.StatusForbidden))
			},
			g.Entry("profile patch", http.MethodPatch, "/api/v1/auth/me"),
			g.Entry("key mint", http.MethodPost, "/api/v1/auth/me/api-keys"),
			g.Entry("key revoke", http.MethodDelete, "/api/v1/auth/me/api-keys/3"),
			g.Entry(
				"extension credential mint",
				http.MethodPost,
				"/api/v1/account/extensions/opds/credential",
			),
			g.Entry(
				"session revoke",
				http.MethodDelete,
				"/api/v1/auth/me/sessions/2",
			),
			g.Entry("oauth consent", http.MethodPost, "/api/v1/oauth/consent"),
			g.Entry("password change", http.MethodPost, "/api/v1/auth/password"),
			g.Entry("invite create", http.MethodPost, "/api/v1/auth/invites"),
			g.Entry("user admin", http.MethodPatch, "/api/v1/users/2"),
			g.Entry(
				"user extension card",
				http.MethodPut,
				"/api/v1/users/2/extensions/echo/cards/prefs",
			),
			g.Entry("jwt rotate", http.MethodPost, "/api/v1/auth/jwt/rotate"),
			g.Entry(
				"extension card token",
				http.MethodPost,
				"/api/v1/extensions/opds/cards/token",
			),
			g.Entry(
				"extension card token behind a dot segment",
				http.MethodPost,
				"/api/v1/extensions/opds/api/../cards/token",
			),
			g.Entry("extension add", http.MethodPost, "/api/v1/extensions"),
			g.Entry(
				"extension inspect",
				http.MethodPost,
				"/api/v1/extensions/inspect",
			),
			g.Entry(
				"extension approve",
				http.MethodPost,
				"/api/v1/extensions/opds/approve",
			),
			g.Entry(
				"extension delete",
				http.MethodDelete,
				"/api/v1/extensions/opds",
			),
			g.Entry("registration mode", http.MethodPatch, "/api/v1/config/auth"),
			g.Entry("oidc provider add", http.MethodPost, "/api/v1/config/oidc"),
			g.Entry(
				"oidc provider repoint",
				http.MethodPatch,
				"/api/v1/config/oidc/acme",
			),
		)

		g.DescribeTable(
			"reads and non-identity mutations pass through",
			func(method, path string) {
				Expect(keyed(method, path)).To(Equal(http.StatusOK))
			},
			g.Entry("whoami", http.MethodGet, "/api/v1/auth/me"),
			g.Entry("key list", http.MethodGet, "/api/v1/auth/me/api-keys"),
			g.Entry("user list", http.MethodGet, "/api/v1/users"),
			g.Entry("auth config read", http.MethodGet, "/api/v1/config/auth"),
			g.Entry(
				"library config patch",
				http.MethodPatch,
				"/api/v1/config/library",
			),
			g.Entry("media mutation", http.MethodPost, "/api/v1/movies"),
			g.Entry("prefix boundary", http.MethodPost, "/api/v1/userstats"),
			g.Entry(
				"extension card read",
				http.MethodGet,
				"/api/v1/extensions/opds/cards/token",
			),
			g.Entry(
				"extension api write",
				http.MethodPost,
				"/api/v1/extensions/opds/api/sync",
			),
			g.Entry(
				"extension prefix boundary",
				http.MethodPost,
				"/api/v1/extensionsx",
			),
		)

		g.DescribeTable(
			"no key reaches the backups, reads included",
			func(method, path string) {
				for _, scope := range []apikey.Scope{apikey.ScopeRead, apikey.ScopeFull} {
					svc.EXPECT().
						ValidateAPIKey(mock.Anything, apiKey).
						Return(keyOf(user, scope), nil).
						Once()
					req := httptest.NewRequest(method, path, nil)
					req.Header.Set("X-API-Key", apiKey)
					rr := httptest.NewRecorder()
					authenticateAPI(svc, nil, next, rr, req)
					Expect(rr.Code).To(Equal(http.StatusForbidden), string(scope))
				}
			},
			g.Entry("list", http.MethodGet, "/api/v1/backups"),
			g.Entry("list, HEAD", http.MethodHead, "/api/v1/backups"),
			g.Entry("trailing slash", http.MethodGet, "/api/v1/backups/"),
			g.Entry("doubled slash", http.MethodGet, "/api/v1//backups"),
			g.Entry("dot segment", http.MethodGet, "/api/v1/movies/../backups"),
			g.Entry("escaped letter", http.MethodGet, "/api/v1/%62ackups"),
			g.Entry("escaped slash", http.MethodGet, "/api/v1/backups%2Fx.db"),
			g.Entry("start", http.MethodPost, "/api/v1/backups"),
			g.Entry("download", http.MethodGet, "/api/v1/backups/x.db"),
			g.Entry("download, HEAD", http.MethodHead, "/api/v1/backups/x.db"),
			g.Entry("delete", http.MethodDelete, "/api/v1/backups/x.db"),
		)

		g.It("leaves a path that only starts alike to its key", func() {
			Expect(keyed(http.MethodGet, "/api/v1/backupsx")).
				To(Equal(http.StatusOK))
		})

		g.It("allows the same mutation over Bearer", func() {
			svc.EXPECT().ValidateToken(bearerToken).Return(claims, nil).Once()
			svc.EXPECT().ValidateSession(mock.Anything, jti).Return(nil).Once()
			svc.EXPECT().TouchSessionAsync(jti).Return().Once()

			req := httptest.NewRequest(
				http.MethodPost, "/api/v1/auth/me/api-keys", nil,
			)
			req.Header.Set("Authorization", "Bearer "+bearerToken)
			rr := httptest.NewRecorder()

			authenticateAPI(svc, nil, next, rr, req)

			Expect(rr.Code).To(Equal(http.StatusOK))
		})
	})
})

var _ = g.Describe("read-scoped API key", g.Label("unit"), func() {
	const apiKey = "read-key"
	var (
		svc     *mocks.MockAuthenticator
		limiter auth.Limiter
		reached *auth.Claims
		next    http.Handler
		admin   *ent.User
	)

	g.BeforeEach(func() {
		svc = mocks.NewMockAuthenticator(g.GinkgoT())
		limiter = auth.NewLimiter(1, 15*time.Minute)
		reached = nil
		next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached = auth.ClaimsFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		})
		admin = &ent.User{ID: 1, Email: "a@example.com", Role: entuser.RoleAdmin}
	})

	send := func(method, path string) *httptest.ResponseRecorder {
		g.GinkgoHelper()
		svc.EXPECT().
			ValidateAPIKey(mock.Anything, apiKey).
			Return(keyOf(admin, apikey.ScopeRead), nil).
			Once()
		req := httptest.NewRequest(method, path, nil)
		req.Header.Set("X-API-Key", apiKey)
		req.RemoteAddr = "203.0.113.5:4000"
		rr := httptest.NewRecorder()
		authenticateAPI(svc, limiter, next, rr, req)
		return rr
	}

	g.DescribeTable(
		"reads pass with the owner's role",
		func(method, path string) {
			Expect(send(method, path).Code).To(Equal(http.StatusOK))
			Expect(reached).NotTo(BeNil())
			Expect(reached.UserID).To(Equal(uint32(1)))
			Expect(reached.Role).To(Equal("admin"))
			Expect(reached.APIKeyID).To(Equal(uint32(9)))
			Expect(reached.APIKeyName).To(Equal("tv"))
		},
		g.Entry("GET", http.MethodGet, "/api/v1/movies"),
		g.Entry("HEAD", http.MethodHead, "/api/v1/movies"),
		g.Entry("identity read", http.MethodGet, "/api/v1/users"),
	)

	g.DescribeTable(
		"every other method is refused with 403, whatever the owner's role",
		func(method, path string) {
			rr := send(method, path)
			Expect(rr.Code).To(Equal(http.StatusForbidden))
			Expect(rr.Body.String()).To(ContainSubstring("read-only"))
			Expect(reached).To(BeNil(), "the handler never runs")
		},
		g.Entry("POST", http.MethodPost, "/api/v1/movies"),
		g.Entry("PUT", http.MethodPut, "/api/v1/movies/3"),
		g.Entry("PATCH", http.MethodPatch, "/api/v1/config/library"),
		g.Entry("DELETE", http.MethodDelete, "/api/v1/movies/3"),
		g.Entry("OPTIONS", http.MethodOptions, "/api/v1/movies"),
		g.Entry("admin endpoint", http.MethodPost, "/api/v1/schedules/x/run"),
	)

	g.It(
		"is not metered: the refusal is authorization, not a bad credential",
		func() {
			for range 3 {
				Expect(send(http.MethodPost, "/api/v1/movies").Code).
					To(Equal(http.StatusForbidden))
			}
		},
	)

	g.It("fails closed on a scope it does not know", func() {
		svc.EXPECT().
			ValidateAPIKey(mock.Anything, apiKey).
			Return(keyOf(admin, apikey.Scope("write")), nil).
			Once()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/movies", nil)
		req.Header.Set("X-API-Key", apiKey)
		rr := httptest.NewRecorder()
		authenticateAPI(svc, nil, next, rr, req)
		Expect(rr.Code).To(Equal(http.StatusForbidden))
	})
})

var _ = g.Describe("api credential throttling", g.Label("unit"), func() {
	const apiKey = "wrong-key"

	var (
		svc     *mocks.MockAuthenticator
		limiter auth.Limiter
		next    http.Handler
	)

	// attempt sends one X-API-Key request from addr and reports the status.
	attempt := func(addr, key string) *httptest.ResponseRecorder {
		g.GinkgoHelper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
		req.RemoteAddr = addr
		req.Header.Set("X-API-Key", key)
		rr := httptest.NewRecorder()
		authenticateAPI(svc, limiter, next, rr, req)
		return rr
	}

	g.BeforeEach(func() {
		svc = mocks.NewMockAuthenticator(g.GinkgoT())
		limiter = auth.NewLimiter(3, 15*time.Minute)
		next = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
	})

	g.It("answers 429 once an address has spent its failures", func() {
		// Four: the throttled request is still validated before rejectAPI
		// refuses it — the limiter sits at the rejection, not at the door.
		svc.EXPECT().
			ValidateAPIKey(mock.Anything, apiKey).
			Return(nil, errors.New("nope")).
			Times(4)

		for range 3 {
			Expect(attempt("203.0.113.5:4000", apiKey).Code).
				To(Equal(http.StatusUnauthorized))
		}

		rr := attempt("203.0.113.5:4000", apiKey)
		Expect(rr.Code).To(Equal(http.StatusTooManyRequests))
		Expect(rr.Header().Get("Retry-After")).To(Equal("900"))
	})

	g.It("charges the failing address only", func() {
		svc.EXPECT().
			ValidateAPIKey(mock.Anything, apiKey).
			Return(nil, errors.New("nope")).
			Times(4)

		for range 3 {
			attempt("203.0.113.5:4000", apiKey)
		}

		Expect(attempt("203.0.113.9:4000", apiKey).Code).
			To(Equal(http.StatusUnauthorized))
	})

	g.It("never charges a request that authenticates", func() {
		good := &ent.User{ID: 1, Email: "u@example.com", Role: entuser.Role("admin")}
		svc.EXPECT().
			ValidateAPIKey(mock.Anything, "good-key").
			Return(keyOf(good, apikey.ScopeFull), nil).
			Times(10)
		svc.EXPECT().
			ValidateAPIKey(mock.Anything, apiKey).
			Return(nil, errors.New("nope")).
			Once()

		for range 10 {
			Expect(attempt("203.0.113.5:4000", "good-key").Code).
				To(Equal(http.StatusOK))
		}

		Expect(attempt("203.0.113.5:4000", apiKey).Code).
			To(Equal(http.StatusUnauthorized))
	})

	g.It("leaves the web transport unmetered", func() {
		serve := func() int {
			req := httptest.NewRequest(http.MethodGet, "/movies", nil)
			req.RemoteAddr = "203.0.113.5:4000"
			rr := httptest.NewRecorder()
			authenticateWeb(svc, next, rr, req)
			return rr.Code
		}

		for range 5 {
			Expect(serve()).To(Equal(http.StatusFound))
		}
	})
})

var _ = g.Describe("NewAuth with authentication disabled", g.Label("unit"), func() {
	serve := func(req *http.Request) (int, *auth.Claims) {
		g.GinkgoHelper()
		configtest.Setup(map[string]any{"auth": map[string]any{"mode": "disabled"}})
		var got *auth.Claims
		h := NewAuth(mocks.NewMockAuthenticator(g.GinkgoT()), nil, nil, nil)(
			http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
				got = auth.ClaimsFromContext(r.Context())
			}),
		)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code, got
	}

	// Without claims every /api/v1 operation is refused by the RBAC guard.
	g.It("lets every request through as an admin with no account", func() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/movies", nil)
		req.Host = "localhost:8080"

		code, claims := serve(req)
		Expect(code).To(Equal(http.StatusOK))
		Expect(claims).To(HaveValue(Equal(auth.Claims{Role: "admin"})))
	})

	g.It("still refuses a write another site sends through the browser", func() {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/movies", nil)
		req.Host = "localhost:8080"
		req.Header.Set("Sec-Fetch-Site", "cross-site")

		code, claims := serve(req)
		Expect(code).To(Equal(http.StatusUnauthorized))
		Expect(claims).To(BeNil())
	})
})

var _ = g.Describe("NewAuth in trusted-network mode", g.Label("unit"), func() {
	const roleHeader = "X-Test-Role"

	// serve wires the client-IP resolver ahead of the auth middleware, exactly
	// as the server does, and reports the role the request was granted.
	serveReq := func(trustedProxies []string, req *http.Request) (int, string) {
		g.GinkgoHelper()
		configtest.Setup(map[string]any{
			"server": map[string]any{"trusted_proxies": trustedProxies},
			"auth": map[string]any{
				"mode":             "trusted-network",
				"trusted_networks": []string{"192.168.50.0/24"},
				"trusted_role":     "admin",
			},
		})

		inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if c := auth.ClaimsFromContext(r.Context()); c != nil {
				w.Header().Set(roleHeader, c.Role)
			}
			w.WriteHeader(http.StatusOK)
		})
		h := httputil.ClientIPResolver()(
			NewAuth(mocks.NewMockAuthenticator(g.GinkgoT()), nil, nil, nil)(inner),
		)

		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, req)
		return rr.Code, rr.Header().Get(roleHeader)
	}

	serve := func(trustedProxies []string, remoteAddr, xff string) (int, string) {
		g.GinkgoHelper()
		req := httptest.NewRequest(http.MethodGet, "/movies", nil)
		req.Host = "streamline.lan"
		req.RemoteAddr = remoteAddr
		if xff != "" {
			req.Header.Set("X-Forwarded-For", xff)
		}
		return serveReq(trustedProxies, req)
	}

	post := func(header, value string) (int, string) {
		g.GinkgoHelper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/movies",
			strings.NewReader("{}"))
		req.Host = "streamline.lan:8080"
		req.RemoteAddr = "192.168.50.7:4000"
		if header != "" {
			req.Header.Set(header, value)
		}
		return serveReq(nil, req)
	}

	g.DescribeTable("grants the trusted role only on a host rebinding cannot forge",
		func(host string, granted bool) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
			req.Host = host
			req.RemoteAddr = "192.168.50.7:4000"
			code, role := serveReq(nil, req)
			if granted {
				Expect(code).To(Equal(http.StatusOK))
				Expect(role).To(Equal("admin"))
				return
			}
			Expect(code).To(Equal(http.StatusUnauthorized))
			Expect(role).To(BeEmpty())
		},
		g.Entry("an IPv4 literal", "192.168.50.2:8080", true),
		g.Entry("an IPv6 literal", "[fd00::2]:8080", true),
		g.Entry("localhost", "localhost:8080", true),
		g.Entry("a single-label LAN name", "nas:8080", true),
		g.Entry("a private suffix", "streamline.home.arpa", true),
		g.Entry("a public domain", "rebind.attacker.example:8080", false),
		g.Entry("no host at all", "", false),
	)

	g.It("grants the trusted role on the operator's public_url host", func() {
		g.GinkgoT().Setenv("STREAMLINE_PUBLIC_URL", "https://media.example.com")
		req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
		req.Host = "media.example.com"
		req.RemoteAddr = "192.168.50.7:4000"
		code, role := serveReq(nil, req)
		Expect(code).To(Equal(http.StatusOK))
		Expect(role).To(Equal("admin"))
	})

	g.DescribeTable("withholds the trusted role from a cross-site write",
		func(header, value string) {
			code, role := post(header, value)
			Expect(code).To(Equal(http.StatusUnauthorized))
			Expect(role).To(BeEmpty())
		},
		g.Entry("foreign Origin", "Origin", "http://evil.example"),
		g.Entry("opaque Origin", "Origin", "null"),
		g.Entry("cross-site fetch metadata", "Sec-Fetch-Site", "cross-site"),
		g.Entry("same-site fetch metadata", "Sec-Fetch-Site", "same-site"),
	)

	g.DescribeTable("grants the trusted role to a same-origin or non-browser write",
		func(header, value string) {
			code, role := post(header, value)
			Expect(code).To(Equal(http.StatusOK))
			Expect(role).To(Equal("admin"))
		},
		g.Entry("matching Origin", "Origin", "http://streamline.lan:8080"),
		g.Entry("same-origin fetch metadata", "Sec-Fetch-Site", "same-origin"),
		g.Entry("no browser headers", "", ""),
	)

	// The grant is a role with no account: handed to someone who is signed
	// in, it would replace their own identity on every request.
	g.DescribeTable("judges a presented credential in place of the grant",
		func(present func(*http.Request), path string, refused int) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Host = "streamline.lan"
			req.RemoteAddr = "192.168.50.7:4000"
			present(req)

			configtest.Setup(map[string]any{"auth": map[string]any{
				"mode":             "trusted-network",
				"trusted_networks": []string{"192.168.50.0/24"},
				"trusted_role":     "admin",
			}})
			svc := mocks.NewMockAuthenticator(g.GinkgoT())
			svc.EXPECT().ValidateToken("stale").
				Return(nil, errors.New("signature is invalid")).Maybe()
			svc.EXPECT().ValidateAPIKey(mock.Anything, "stale").
				Return(nil, errors.New("unknown key")).Maybe()
			reached := false
			h := httputil.ClientIPResolver()(NewAuth(svc, nil, nil, nil)(
				http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
					reached = true
				}),
			))
			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, req)

			Expect(reached).To(BeFalse(), "the grant outranked the credential")
			Expect(rr.Code).To(Equal(refused))
		},
		g.Entry("a session cookie on a page",
			func(r *http.Request) {
				r.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "stale"})
			}, "/movies", http.StatusFound),
		g.Entry("a bearer token on the API",
			func(r *http.Request) { r.Header.Set("Authorization", "Bearer stale") },
			"/api/v1/movies", http.StatusUnauthorized),
		g.Entry("an API key",
			func(r *http.Request) { r.Header.Set("X-API-Key", "stale") },
			"/api/v1/movies", http.StatusUnauthorized),
	)

	g.It("expires a session cookie that signs nobody in", func() {
		configtest.Setup(nil)
		svc := mocks.NewMockAuthenticator(g.GinkgoT())
		svc.EXPECT().ValidateToken("stale").
			Return(nil, errors.New("signature is invalid")).Once()
		req := httptest.NewRequest(http.MethodGet, "/movies", nil)
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: "stale"})
		rr := httptest.NewRecorder()
		NewAuth(svc, nil, nil, nil)(http.NotFoundHandler()).ServeHTTP(rr, req)

		Expect(rr.Code).To(Equal(http.StatusFound))
		Expect(rr.Header().Get("Set-Cookie")).
			To(And(ContainSubstring(auth.SessionCookie+"="), ContainSubstring("Max-Age=0")))
	})

	g.It("grants the trusted role to a peer inside the network", func() {
		code, role := serve(nil, "192.168.50.7:4000", "")
		Expect(code).To(Equal(http.StatusOK))
		Expect(role).To(Equal("admin"))
	})

	g.It("ignores a forged X-Forwarded-For from a direct client", func() {
		code, role := serve(nil, "203.0.113.9:4000", "192.168.50.7")
		Expect(code).To(Equal(http.StatusFound))
		Expect(role).To(BeEmpty())
	})

	g.It("honours X-Forwarded-For from a configured proxy", func() {
		code, role := serve(
			[]string{"10.1.0.0/16"}, "10.1.0.5:9000", "192.168.50.7",
		)
		Expect(code).To(Equal(http.StatusOK))
		Expect(role).To(Equal("admin"))
	})
})

var _ = g.Describe("redirectToLogin", g.Label("unit"), func() {
	// The SPA reads next back through URLSearchParams (which percent-decodes)
	// and hands it to window.location.assign, so a next that resolves off-site
	// is an open redirect however it was spelled on the way in.
	g.DescribeTable("never sends an off-site next to the login page",
		func(target string) {
			g.GinkgoHelper()
			req := httptest.NewRequest(http.MethodGet, target, nil)
			rr := httptest.NewRecorder()

			redirectToLogin(rr, req)

			Expect(rr.Code).To(Equal(http.StatusFound))
			loc, err := url.Parse(rr.Header().Get("Location"))
			Expect(err).NotTo(HaveOccurred())

			next := loc.Query().Get("next")
			resolved, err := url.Parse("http://victim.local/login")
			Expect(err).NotTo(HaveOccurred())
			ref, err := url.Parse(strings.ReplaceAll(next, `\`, "/"))
			Expect(err).NotTo(HaveOccurred())

			Expect(resolved.ResolveReference(ref).Host).To(Equal("victim.local"))
		},
		g.Entry("an ordinary path", "/movies"),
		g.Entry("a backslash after the root", `/\evil.example`),
		g.Entry("an encoded backslash", "/%5Cevil.example"),
		g.Entry("a double backslash", `/\\evil.example`),
		g.Entry("a backslash after a valid path", `/movies\evil.example`),
		g.Entry("an encoded double slash", "/%2f%2fevil.example"),
	)
})

var _ = g.Describe("NewAuth self-authenticated paths", g.Label("unit"), func() {
	g.BeforeEach(func() {
		configtest.Setup(map[string]any{"auth": map[string]any{"mode": "full"}})
	})

	serve := func(selfAuth func(string) bool, path string) (int, bool) {
		g.GinkgoHelper()
		reached := false
		inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			reached = true
		})
		h := NewAuth(
			mocks.NewMockAuthenticator(g.GinkgoT()),
			nil,
			nil,
			selfAuth,
		)(inner)
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		return rr.Code, reached
	}

	g.It("skips authentication for a path the hook claims", func() {
		code, reached := serve(
			func(p string) bool { return p == "/opds/x" },
			"/opds/x",
		)
		Expect(reached).To(BeTrue())
		Expect(code).To(Equal(http.StatusOK))
	})

	g.It("still authenticates every other path", func() {
		code, reached := serve(
			func(p string) bool { return p == "/opds/x" },
			"/movies",
		)
		Expect(reached).To(BeFalse())
		Expect(code).To(Equal(http.StatusFound))
	})
})
