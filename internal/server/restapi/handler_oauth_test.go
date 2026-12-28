package restapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
	"github.com/datahearth/streamline/ent/oauthgrant"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/oauth"
	"github.com/datahearth/streamline/internal/server/middleware"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
)

const (
	consentIssuer   = "https://media.example"
	consentRedirect = "https://claude.ai/api/mcp/auth_callback"
	consentPath     = "/api/v1/oauth/consent"
	appsPath        = "/api/v1/account/connected-apps"
)

// oauthApp is the API behind the real auth middleware, on a real store: who
// may consent is decided by the two together.
type oauthApp struct {
	ctx   context.Context
	store *db.DB
	auth  auth.Manager
	oauth *oauth.Service
	srv   *httptest.Server
	// clientID names the document of an app served for the specs, on
	// clientHost.
	clientID, clientHost string
}

type oauthAppOptions struct {
	config map[string]any
	// off leaves the server without an authorization server.
	off       bool
	redirects []string
}

func newOAuthApp(opts oauthAppOptions) *oauthApp {
	GinkgoHelper()
	cfg := map[string]any{
		"auth": map[string]any{"session_secret": "test-secret-key-for-jwt"},
		"mcp":  map[string]any{"enabled": true},
	}
	for section, values := range opts.config {
		maps.Copy(cfg[section].(map[string]any), values.(map[string]any))
	}
	configtest.Setup(cfg)
	GinkgoT().Setenv("STREAMLINE_PUBLIC_URL", consentIssuer)

	a := &oauthApp{ctx: context.Background()}
	client := dbtest.SetupTestDB(a.ctx)
	DeferCleanup(func() { Expect(client.Close()).To(Succeed()) })
	a.store = db.New(client)
	var err error
	a.auth, err = auth.New(a.store)
	Expect(err).NotTo(HaveOccurred())

	redirects := opts.redirects
	if redirects == nil {
		redirects = []string{consentRedirect}
	}
	docs := httptest.NewTLSServer(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			defer GinkgoRecover()
			if r.URL.Path != "/client.json" {
				http.NotFound(w, r)
				return
			}
			Expect(json.NewEncoder(w).Encode(map[string]any{
				"client_id":                  a.clientID,
				"client_name":                "Claude",
				"redirect_uris":              redirects,
				"token_endpoint_auth_method": "none",
			})).To(Succeed())
		},
	))
	DeferCleanup(docs.Close)
	a.clientID = docs.URL + "/client.json"
	a.clientHost = strings.TrimPrefix(docs.URL, "https://")

	deps := Deps{Auth: a.auth, Store: a.store}
	if !opts.off {
		a.oauth = oauth.NewService(
			a.store, oauth.NewClientResolver(docs.Client()),
		)
		deps.OAuth = a.oauth
	}
	r := chi.NewRouter()
	r.Use(middleware.NewAuth(a.auth, nil, nil, nil))
	Mount(r, New(deps))
	a.srv = httptest.NewServer(r)
	DeferCleanup(a.srv.Close)
	return a
}

func (a *oauthApp) user(email, role string) *ent.User {
	GinkgoHelper()
	u, err := a.auth.CreateUserDirect(a.ctx, email, "password123", role, "")
	Expect(err).NotTo(HaveOccurred())
	return u
}

// session signs the user in and returns the header that carries it.
func (a *oauthApp) session(u *ent.User) http.Header {
	GinkgoHelper()
	token, err := a.auth.Login(
		a.ctx, u.Email, "password123", auth.SessionMeta{},
	)
	Expect(err).NotTo(HaveOccurred())
	return http.Header{"Authorization": {"Bearer " + token}}
}

func (a *oauthApp) fullKey(u *ent.User) http.Header {
	GinkgoHelper()
	raw, _, err := a.auth.CreateAPIKey(
		a.ctx, u.ID, auth.APIKeySpec{Name: "key", Scope: apikey.ScopeFull},
	)
	Expect(err).NotTo(HaveOccurred())
	return http.Header{"X-Api-Key": {raw}}
}

// call answers the status and decodes the body into out, unless out is nil.
func (a *oauthApp) call(
	method, path string,
	as http.Header,
	body, out any,
) int {
	GinkgoHelper()
	var sent io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		Expect(err).NotTo(HaveOccurred())
		sent = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, a.srv.URL+path, sent)
	Expect(err).NotTo(HaveOccurred())
	if as != nil {
		req.Header = as.Clone()
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	Expect(err).NotTo(HaveOccurred())
	defer resp.Body.Close()
	if out != nil {
		Expect(json.NewDecoder(resp.Body).Decode(out)).To(Succeed())
	}
	return resp.StatusCode
}

// request holds the parameters of a well-formed authorization request.
func (a *oauthApp) request() map[string]any {
	return map[string]any{
		"client_id":             a.clientID,
		"redirect_uri":          consentRedirect,
		"response_type":         "code",
		"state":                 "a state",
		"code_challenge":        "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM",
		"code_challenge_method": "S256",
		"resource":              consentIssuer + "/mcp",
	}
}

func with(request map[string]any, more map[string]any) map[string]any {
	maps.Copy(request, more)
	return request
}

func consentQuery(request map[string]any) string {
	q := url.Values{"scope": {"read full"}}
	for k, v := range request {
		q.Set(k, fmt.Sprint(v))
	}
	return consentPath + "?" + q.Encode()
}

func queryOf(uri string) url.Values {
	GinkgoHelper()
	u, err := url.Parse(uri)
	Expect(err).NotTo(HaveOccurred())
	return u.Query()
}

// connect stores a connected app of the user, n telling them apart.
func (a *oauthApp) connect(u *ent.User, n int) *ent.OAuthGrant {
	GinkgoHelper()
	g, err := a.store.UpsertOAuthGrant(a.ctx, db.UpsertOAuthGrantParams{
		OwnerID:           u.ID,
		OwnerPasswordHash: u.PasswordHash,
		ClientID:          fmt.Sprintf("https://app%d.example/client", n),
		ClientName:        fmt.Sprintf("App %d", n),
		ClientHost:        fmt.Sprintf("app%d.example", n),
		Scope:             oauthgrant.ScopeFull,
		AccessTokenHash:   fmt.Sprintf("access-%d-%d", u.ID, n),
		AccessExpiresAt:   time.Now().Add(time.Hour),
		RefreshTokenHash:  fmt.Sprintf("refresh-%d-%d", u.ID, n),
		RefreshFamilyHash: fmt.Sprintf("family-%d-%d", u.ID, n),
		RefreshExpiresAt:  time.Now().Add(24 * time.Hour),
	})
	Expect(err).NotTo(HaveOccurred())
	return g
}

var _ = Describe("Handler: OAuth", Label("unit", "server", "oauth"), func() {
	Describe("GET /api/v1/oauth/consent", func() {
		It("says who asks, and that this server lets no assistant write", func() {
			a := newOAuthApp(oauthAppOptions{})
			as := a.session(a.user("ann@example.com", roleRequestOnly))

			var got OAuthConsent
			Expect(a.call(
				http.MethodGet, consentQuery(a.request()), as, nil, &got,
			)).To(Equal(http.StatusOK))
			Expect(got).To(Equal(OAuthConsent{
				ClientName:   "Claude",
				ClientHost:   a.clientHost,
				RedirectHost: "claude.ai",
			}))
		})

		It("says when the server lets assistants write, and when the app only "+
			"listens on the user's machine", func() {
			a := newOAuthApp(oauthAppOptions{
				config:    map[string]any{"mcp": map[string]any{"writes": true}},
				redirects: []string{"http://localhost/callback"},
			})
			as := a.session(a.user("ann@example.com", roleMember))

			var got OAuthConsent
			Expect(a.call(http.MethodGet, consentQuery(with(
				a.request(),
				map[string]any{"redirect_uri": "http://localhost:51234/callback"},
			)), as, nil, &got)).To(Equal(http.StatusOK))
			Expect(got.ServerWrites).To(BeTrue())
			Expect(got.LoopbackOnly).To(BeTrue())
			Expect(got.RedirectHost).To(Equal("localhost"))
		})
	})

	Describe("POST /api/v1/oauth/consent", func() {
		It("sends the browser to the app's own redirect, with a code", func() {
			a := newOAuthApp(oauthAppOptions{})
			as := a.session(a.user("ann@example.com", roleRequestOnly))

			var got OAuthDecision
			Expect(a.call(http.MethodPost, consentPath, as, with(
				a.request(), map[string]any{"approve": true, "scope": "read"},
			), &got)).To(Equal(http.StatusOK))
			Expect(got.RedirectTo).To(HavePrefix(consentRedirect + "?"))
			q := queryOf(got.RedirectTo)
			Expect(q.Get("code")).NotTo(BeEmpty())
			Expect(q.Get("state")).To(Equal("a state"))
			Expect(q.Get("iss")).To(Equal(consentIssuer))
		})

		It("connects the app for as long as the session it was allowed from "+
			"lasts", func() {
			a := newOAuthApp(oauthAppOptions{})
			u := a.user("ann@example.com", roleMember)
			as := a.session(u)
			allow := func() url.Values {
				GinkgoHelper()
				var got OAuthDecision
				Expect(a.call(http.MethodPost, consentPath, as, with(
					a.request(), map[string]any{"approve": true, "scope": "read"},
				), &got)).To(Equal(http.StatusOK))
				return url.Values{
					"grant_type":    {"authorization_code"},
					"code":          {queryOf(got.RedirectTo).Get("code")},
					"client_id":     {a.clientID},
					"redirect_uri":  {consentRedirect},
					"code_verifier": {"dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"},
				}
			}

			_, err := a.oauth.Exchange(a.ctx, allow())
			Expect(err).NotTo(HaveOccurred())

			late := allow()
			Expect(a.store.RevokeAllUserSessions(
				a.ctx, u.ID, time.Now(),
			)).To(Succeed())
			_, err = a.oauth.Exchange(a.ctx, late)
			var refused *oauth.TokenError
			Expect(errors.As(err, &refused)).To(BeTrue(), "got %v", err)
			Expect(refused.Code).To(Equal("invalid_grant"))
		})

		It("tells the app when the user refuses, whose scope is then moot", func() {
			a := newOAuthApp(oauthAppOptions{})
			as := a.session(a.user("ann@example.com", roleMember))

			var got OAuthDecision
			Expect(a.call(http.MethodPost, consentPath, as, with(
				a.request(), map[string]any{"approve": false},
			), &got)).To(Equal(http.StatusOK))
			q := queryOf(got.RedirectTo)
			Expect(q.Get("error")).To(Equal("access_denied"))
			Expect(q.Has("code")).To(BeFalse())
		})

		It("connects with full access where the server allows it", func() {
			a := newOAuthApp(oauthAppOptions{
				config: map[string]any{"mcp": map[string]any{"writes": true}},
			})
			as := a.session(a.user("ann@example.com", roleMember))

			var got OAuthDecision
			Expect(a.call(http.MethodPost, consentPath, as, with(
				a.request(), map[string]any{"approve": true, "scope": "full"},
			), &got)).To(Equal(http.StatusOK))
			Expect(queryOf(got.RedirectTo).Get("code")).NotTo(BeEmpty())
		})

		It("refuses full access while the server lets no assistant write", func() {
			a := newOAuthApp(oauthAppOptions{})
			as := a.session(a.user("ann@example.com", roleAdmin))

			var got Error
			Expect(a.call(http.MethodPost, consentPath, as, with(
				a.request(), map[string]any{"approve": true, "scope": "full"},
			), &got)).To(Equal(http.StatusUnprocessableEntity))
			Expect(got.Code).To(HaveValue(Equal("assistant_writes_off")))
		})

		DescribeTable("refuses an approval that does not say for what",
			func(answer map[string]any) {
				a := newOAuthApp(oauthAppOptions{})
				as := a.session(a.user("ann@example.com", roleMember))
				var got Error
				Expect(a.call(
					http.MethodPost, consentPath, as,
					with(a.request(), answer), &got,
				)).To(Equal(http.StatusUnprocessableEntity))
				Expect(got.Code).To(BeNil())
			},
			Entry("no scope", map[string]any{"approve": true}),
			Entry("an unknown one", map[string]any{
				"approve": true, "scope": "admin",
			}),
		)

		It("refuses a 21st app", func() {
			a := newOAuthApp(oauthAppOptions{})
			u := a.user("ann@example.com", roleMember)
			for n := range 20 {
				a.connect(u, n)
			}

			var got Error
			Expect(a.call(http.MethodPost, consentPath, a.session(u), with(
				a.request(), map[string]any{"approve": true, "scope": "read"},
			), &got)).To(Equal(http.StatusUnprocessableEntity))
			Expect(got.Code).To(HaveValue(Equal("connected_app_quota")))
		})
	})

	// What the two operations answer alike.
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		Describe(method+" consent, as the other one", func() {
			ask := func(
				a *oauthApp, as http.Header, request map[string]any, out any,
			) int {
				GinkgoHelper()
				if method == http.MethodGet {
					return a.call(method, consentQuery(request), as, nil, out)
				}
				return a.call(method, consentPath, as, with(
					request, map[string]any{"approve": true, "scope": "read"},
				), out)
			}

			It("needs someone signed in, not a trusted network", func() {
				a := newOAuthApp(oauthAppOptions{config: map[string]any{
					"auth": map[string]any{
						"mode":             "trusted-network",
						"trusted_networks": []string{"127.0.0.0/8"},
						"trusted_role":     "admin",
					},
				}})
				var got Error
				Expect(ask(a, nil, a.request(), &got)).
					To(Equal(http.StatusUnauthorized))
				Expect(got.Code).To(HaveValue(Equal("login_required")))
			})

			It("answers 404 while OAuth is off", func() {
				a := newOAuthApp(oauthAppOptions{off: true})
				as := a.session(a.user("ann@example.com", roleMember))
				var got Error
				Expect(ask(a, as, a.request(), &got)).
					To(Equal(http.StatusNotFound))
				Expect(got.Code).To(HaveValue(Equal("oauth_disabled")))
			})

			DescribeTable("shows the user what may not be sent to the app",
				func(field string, value func(*oauthApp) string, code string) {
					a := newOAuthApp(oauthAppOptions{})
					as := a.session(a.user("ann@example.com", roleMember))
					var got map[string]any
					Expect(ask(a, as, with(
						a.request(), map[string]any{field: value(a)},
					), &got)).To(Equal(http.StatusUnprocessableEntity))
					Expect(got).To(HaveKeyWithValue("code", code))
					Expect(got).NotTo(HaveKey("redirect_to"))
				},
				Entry("an app without a document", "client_id",
					func(a *oauthApp) string {
						return "https://" + a.clientHost + "/missing.json"
					}, "invalid_client"),
				Entry("no app at all", "client_id",
					func(*oauthApp) string { return "" }, "invalid_client"),
				Entry("another site's redirect", "redirect_uri",
					func(*oauthApp) string { return "https://evil.example/cb" },
					"invalid_redirect"),
			)

			It("sends any other mistake back to the app", func() {
				a := newOAuthApp(oauthAppOptions{})
				as := a.session(a.user("ann@example.com", roleMember))
				var got struct {
					RedirectTo string `json:"redirect_to"`
				}
				Expect(ask(a, as, with(
					a.request(),
					map[string]any{"resource": "http://192.168.1.4:8080/mcp"},
				), &got)).To(Equal(http.StatusOK))
				Expect(got.RedirectTo).To(HavePrefix(consentRedirect + "?"))
				Expect(queryOf(got.RedirectTo).Get("error")).
					To(Equal("invalid_target"))
			})
		})
	}

	Describe("an API key", func() {
		It("cannot consent, nor read what a consent would show", func() {
			a := newOAuthApp(oauthAppOptions{})
			as := a.fullKey(a.user("ann@example.com", roleAdmin))

			Expect(a.call(http.MethodPost, consentPath, as, with(
				a.request(), map[string]any{"approve": true, "scope": "read"},
			), nil)).To(Equal(http.StatusForbidden))
			var got Error
			Expect(a.call(
				http.MethodGet, consentQuery(a.request()), as, nil, &got,
			)).To(Equal(http.StatusUnauthorized))
			Expect(got.Code).To(HaveValue(Equal("login_required")))
		})

		It("lists the apps and disconnects none", func() {
			a := newOAuthApp(oauthAppOptions{})
			u := a.user("ann@example.com", roleAdmin)
			g := a.connect(u, 1)
			as := a.fullKey(u)

			var got []ConnectedApp
			Expect(a.call(http.MethodGet, appsPath, as, nil, &got)).
				To(Equal(http.StatusOK))
			Expect(got).To(HaveLen(1))
			Expect(a.call(
				http.MethodDelete, fmt.Sprintf("%s/%d", appsPath, g.ID),
				as, nil, nil,
			)).To(Equal(http.StatusForbidden))
		})
	})

	Describe("connected apps", func() {
		var (
			a          *oauthApp
			ann, bob   *ent.User
			annsApp    *ent.OAuthGrant
			mine       func(*ent.OAuthGrant) string
			adminRoute func(*ent.User, *ent.OAuthGrant) string
		)

		BeforeEach(func() {
			a = newOAuthApp(oauthAppOptions{})
			ann = a.user("ann@example.com", roleRequestOnly)
			bob = a.user("bob@example.com", roleAdmin)
			annsApp = a.connect(ann, 1)
			mine = func(g *ent.OAuthGrant) string {
				return fmt.Sprintf("%s/%d", appsPath, g.ID)
			}
			adminRoute = func(u *ent.User, g *ent.OAuthGrant) string {
				return fmt.Sprintf(
					"/api/v1/users/%d/connected-apps/%d", u.ID, g.ID,
				)
			}
		})

		listed := func(u *ent.User) []string {
			GinkgoHelper()
			var got []ConnectedApp
			Expect(a.call(http.MethodGet, appsPath, a.session(u), nil, &got)).
				To(Equal(http.StatusOK))
			names := make([]string, 0, len(got))
			for _, app := range got {
				names = append(names, app.ClientName)
			}
			return names
		}

		It("are listed to their owner only", func() {
			a.connect(bob, 2)
			Expect(listed(ann)).To(ConsistOf("App 1"))
			Expect(listed(bob)).To(ConsistOf("App 2"))
		})

		It("carry their host, scope and last use, and no token", func() {
			used := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
			Expect(a.store.TouchOAuthGrant(a.ctx, annsApp.ID, used)).To(Succeed())

			var got []map[string]any
			Expect(a.call(http.MethodGet, appsPath, a.session(ann), nil, &got)).
				To(Equal(http.StatusOK))
			Expect(got).To(HaveLen(1))
			Expect(got[0]).To(HaveKeyWithValue("client_host", "app1.example"))
			Expect(got[0]).To(HaveKeyWithValue("scope", "full"))
			Expect(got[0]).To(
				HaveKeyWithValue("last_used_at", used.Format(time.RFC3339)),
			)
			Expect(got[0]).To(HaveKey("created_at"))
			Expect(got[0]).To(HaveLen(6))
		})

		It("are disconnected by their owner", func() {
			Expect(a.call(
				http.MethodDelete, mine(annsApp), a.session(ann), nil, nil,
			)).To(Equal(http.StatusNoContent))
			Expect(listed(ann)).To(BeEmpty())
		})

		It("are not found by anyone else, an admin included", func() {
			Expect(a.call(
				http.MethodDelete, mine(annsApp), a.session(bob), nil, nil,
			)).To(Equal(http.StatusNotFound))
			Expect(listed(ann)).To(ConsistOf("App 1"))
		})

		It("are shown to an admin with the account, and disconnected there", func() {
			as := a.session(bob)
			var detail UserDetail
			Expect(a.call(
				http.MethodGet, fmt.Sprintf("/api/v1/users/%d", ann.ID),
				as, nil, &detail,
			)).To(Equal(http.StatusOK))
			Expect(detail.ConnectedApps).To(HaveLen(1))

			Expect(a.call(
				http.MethodDelete, adminRoute(bob, annsApp), as, nil, nil,
			)).To(Equal(http.StatusNotFound))
			Expect(a.call(
				http.MethodDelete, adminRoute(ann, annsApp), as, nil, nil,
			)).To(Equal(http.StatusNoContent))
			Expect(listed(ann)).To(BeEmpty())
		})

		It("are not disconnected by a user on the admin route", func() {
			Expect(a.call(
				http.MethodDelete, adminRoute(ann, annsApp),
				a.session(ann), nil, nil,
			)).To(Equal(http.StatusForbidden))
			Expect(listed(ann)).To(ConsistOf("App 1"))
		})
	})

	It("lists no app and disconnects none while OAuth is off", func() {
		a := newOAuthApp(oauthAppOptions{off: true})
		u := a.user("ann@example.com", roleMember)
		g := a.connect(u, 1)
		as := a.session(u)

		var apps []ConnectedApp
		Expect(a.call(http.MethodGet, appsPath, as, nil, &apps)).
			To(Equal(http.StatusOK))
		Expect(apps).To(And(Not(BeNil()), BeEmpty()))
		var got Error
		Expect(a.call(
			http.MethodDelete, fmt.Sprintf("%s/%d", appsPath, g.ID),
			as, nil, &got,
		)).To(Equal(http.StatusNotFound))
		Expect(got.Code).To(HaveValue(Equal("oauth_disabled")))
	})

	Describe("the user's assistant switch", func() {
		const mePath = "/api/v1/auth/me"

		writes := func(a *oauthApp, as http.Header) bool {
			GinkgoHelper()
			var me User
			Expect(a.call(http.MethodGet, mePath, as, nil, &me)).
				To(Equal(http.StatusOK))
			Expect(me.Assistants).NotTo(BeNil())
			return me.Assistants.Writes
		}

		It("is on until the user turns it off, and stays off", func() {
			a := newOAuthApp(oauthAppOptions{})
			as := a.session(a.user("ann@example.com", roleRequestOnly))
			Expect(writes(a, as)).To(BeTrue())

			var me User
			Expect(a.call(http.MethodPatch, mePath, as,
				map[string]any{"assistant_writes": false}, &me,
			)).To(Equal(http.StatusOK))
			Expect(me.Assistants.Writes).To(BeFalse())

			Expect(a.call(http.MethodPatch, mePath, as,
				map[string]any{"display_name": "Ann"}, nil,
			)).To(Equal(http.StatusOK))
			Expect(writes(a, as)).To(BeFalse())
		})

		It("is out of an API key's reach", func() {
			a := newOAuthApp(oauthAppOptions{})
			u := a.user("ann@example.com", roleAdmin)
			as := a.session(u)
			Expect(a.call(http.MethodPatch, mePath, as,
				map[string]any{"assistant_writes": false}, nil,
			)).To(Equal(http.StatusOK))

			Expect(a.call(http.MethodPatch, mePath, a.fullKey(u),
				map[string]any{"assistant_writes": true}, nil,
			)).To(Equal(http.StatusForbidden))
			Expect(writes(a, as)).To(BeFalse())
		})
	})
})
