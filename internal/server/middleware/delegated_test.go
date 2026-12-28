package middleware

import (
	"context"
	"net/http"
	"net/http/httptest"

	g "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/auth"
	mocks "github.com/datahearth/streamline/internal/server/middleware/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = g.Describe("delegated requests", g.Label("unit"), func() {
	var (
		svc     *mocks.MockAuthenticator
		reached *auth.Claims
		next    http.Handler
	)

	// The mock has no expectation unless a spec sets one, so a delegated
	// request that consulted a credential would fail its spec.
	g.BeforeEach(func() {
		svc = mocks.NewMockAuthenticator(g.GinkgoT())
		reached = nil
		next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reached = auth.ClaimsFromContext(r.Context())
			w.WriteHeader(http.StatusOK)
		})
	})

	account := func(role entuser.Role) *ent.User {
		return &ent.User{
			ID: 7, Email: "ann@example.com", DisplayName: "Ann", Role: role,
		}
	}

	serve := func(req *http.Request, exclude ...string) *httptest.ResponseRecorder {
		g.GinkgoHelper()
		rr := httptest.NewRecorder()
		NewAuth(svc, nil, exclude, nil)(next).ServeHTTP(rr, req)
		return rr
	}

	delegate := func(req *http.Request, d Delegated) *http.Request {
		return req.WithContext(ContextWithDelegated(req.Context(), d))
	}

	g.Context("in mode full", func() {
		g.BeforeEach(func() { configtest.Setup() })

		g.It("acts as the user with the user's current role", func() {
			rr := serve(delegate(
				httptest.NewRequest(http.MethodPost, "/api/v1/movies", nil),
				Delegated{
					User:  account(entuser.RoleMember),
					Scope: apikey.ScopeFull,
				},
			))

			Expect(rr.Code).To(Equal(http.StatusOK))
			Expect(reached).To(Equal(&auth.Claims{
				UserID:      7,
				Email:       "ann@example.com",
				DisplayName: "Ann",
				Role:        "member",
			}))
		})

		g.It("names the API key behind the request", func() {
			u := account(entuser.RoleMember)
			rr := serve(delegate(
				httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil),
				Delegated{
					User: u, Scope: apikey.ScopeFull,
					Key: keyOf(u, apikey.ScopeFull),
				},
			))

			Expect(rr.Code).To(Equal(http.StatusOK))
			Expect(reached.APIKeyID).To(Equal(uint32(9)))
			Expect(reached.APIKeyName).To(Equal("tv"))
		})

		g.It("is held to the scope it carries, not to the key's", func() {
			u := account(entuser.RoleAdmin)
			rr := serve(delegate(
				httptest.NewRequest(http.MethodPost, "/api/v1/movies", nil),
				Delegated{
					User: u, Scope: apikey.ScopeRead,
					Key: keyOf(u, apikey.ScopeFull),
				},
			))

			Expect(rr.Code).To(Equal(http.StatusForbidden))
			Expect(reached).To(BeNil())
		})

		// The two branches must refuse the same requests with the same words, a
		// refusal added for keys later included.
		g.DescribeTable(
			"answers as an API key of the same admin does",
			func(method, path string, scope apikey.Scope, status int) {
				u := account(entuser.RoleAdmin)
				svc.EXPECT().
					ValidateAPIKey(mock.Anything, "key").
					Return(keyOf(u, scope), nil).
					Once()
				keyed := httptest.NewRequest(method, path, nil)
				keyed.Header.Set("X-API-Key", "key")
				byKey := serve(keyed)

				reached = nil
				delegated := serve(delegate(
					httptest.NewRequest(method, path, nil),
					Delegated{User: u, Scope: scope},
				))

				Expect(delegated.Code).To(Equal(status))
				Expect(delegated.Code).To(Equal(byKey.Code))
				Expect(delegated.Body.String()).To(Equal(byKey.Body.String()))
				Expect(reached != nil).To(Equal(status == http.StatusOK))
			},
			g.Entry("read scope, GET",
				http.MethodGet, "/api/v1/movies", apikey.ScopeRead, 200),
			g.Entry("read scope, POST",
				http.MethodPost, "/api/v1/movies", apikey.ScopeRead, 403),
			g.Entry("read scope, OPTIONS",
				http.MethodOptions, "/api/v1/movies", apikey.ScopeRead, 403),
			g.Entry("no scope, POST",
				http.MethodPost, "/api/v1/movies", apikey.Scope(""), 403),
			g.Entry("full scope, POST",
				http.MethodPost, "/api/v1/movies", apikey.ScopeFull, 200),
			g.Entry("backups",
				http.MethodGet, "/api/v1/backups", apikey.ScopeFull, 403),
			g.Entry("backups, trailing slash",
				http.MethodGet, "/api/v1/backups/", apikey.ScopeFull, 403),
			g.Entry("backups, dot segment",
				http.MethodGet, "/api/v1/movies/../backups", apikey.ScopeFull, 403),
			g.Entry("a backup, escaped slash",
				http.MethodGet, "/api/v1/backups%2Fx.db", apikey.ScopeFull, 403),
			g.Entry("profile patch, which holds the assistant switch",
				http.MethodPatch, "/api/v1/auth/me", apikey.ScopeFull, 403),
			g.Entry("profile read",
				http.MethodGet, "/api/v1/auth/me", apikey.ScopeFull, 200),
			g.Entry("key mint",
				http.MethodPost, "/api/v1/auth/me/api-keys", apikey.ScopeFull, 403),
			g.Entry("extension add",
				http.MethodPost, "/api/v1/extensions", apikey.ScopeFull, 403),
		)

		g.It("is decided before the exclude list", func() {
			req := delegate(
				httptest.NewRequest(http.MethodPost, "/api/v1/open", nil),
				Delegated{
					User:  account(entuser.RoleAdmin),
					Scope: apikey.ScopeRead,
				},
			)

			Expect(serve(req, "/api/v1/open").Code).
				To(Equal(http.StatusForbidden))
		})

		g.It("is decided before the headers of the request", func() {
			req := delegate(
				httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil),
				Delegated{
					User:  account(entuser.RoleMember),
					Scope: apikey.ScopeRead,
				},
			)
			req.Header.Set("X-API-Key", "someone-else")
			req.Header.Set("Authorization", "Bearer someone-else")

			Expect(serve(req).Code).To(Equal(http.StatusOK))
			Expect(reached.UserID).To(Equal(uint32(7)))
		})

		g.DescribeTable(
			"means nothing outside /api/v1/",
			func(path string) {
				rr := serve(delegate(
					httptest.NewRequest(http.MethodGet, path, nil),
					Delegated{
						User:  account(entuser.RoleAdmin),
						Scope: apikey.ScopeFull,
					},
				))

				Expect(rr.Code).To(Equal(http.StatusFound))
				Expect(reached).To(BeNil())
			},
			g.Entry("a page", "/movies"),
			g.Entry("an extension", "/extensions/player/"),
			g.Entry("a path that only starts alike", "/api/v1x/movies"),
		)

		g.It("cannot be claimed by a request from the network", func() {
			for _, h := range []string{
				"Delegated", "X-Delegated", "X-Delegated-User",
				"X-Forwarded-User", "Remote-User", "X-User-Id", "X-Scope",
			} {
				req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
				req.Header.Set(h, "7")

				Expect(serve(req).Code).
					To(Equal(http.StatusUnauthorized), h)
				Expect(reached).To(BeNil(), h)
			}
		})
	})

	g.It("keeps the user's role on a trusted network", func() {
		configtest.Setup(map[string]any{
			"auth": map[string]any{
				"mode":             "trusted-network",
				"trusted_networks": []string{"192.168.50.0/24"},
				"trusted_role":     "admin",
			},
		})
		req := httptest.NewRequest(http.MethodGet, "/api/v1/movies", nil)
		req.RemoteAddr = "192.168.50.9:4000"
		req.Host = "192.168.50.2:8080"

		// The same request without a delegated user is given the grant, so the
		// one below would be too if it were not decided first.
		Expect(serve(req.Clone(context.Background())).Code).
			To(Equal(http.StatusOK))
		Expect(reached.Role).To(Equal("admin"))

		rr := serve(delegate(req, Delegated{
			User:  account(entuser.RoleRequestOnly),
			Scope: apikey.ScopeFull,
		}))

		Expect(rr.Code).To(Equal(http.StatusOK))
		Expect(reached.UserID).To(Equal(uint32(7)))
		Expect(reached.Role).To(Equal("request_only"))
	})

	g.It("IsDelegated tells a delegated context from any other", func() {
		ctx := context.Background()
		Expect(IsDelegated(ctx)).To(BeFalse())
		Expect(IsDelegated(ContextWithDelegated(ctx, Delegated{}))).To(BeTrue())
	})
})
