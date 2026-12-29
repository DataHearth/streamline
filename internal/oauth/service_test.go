package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/apikey"
	"github.com/datahearth/streamline/ent/oauthgrant"
	"github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/role"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
)

const (
	testIssuer   = "https://media.example"
	testClientID = "https://claude.ai/oauth/mcp-oauth-client-metadata"
	testRedirect = "https://claude.ai/api/mcp/auth_callback"
	testSession  = "session"
	testVerifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
)

type fixture struct {
	ctx     context.Context
	client  *ent.Client
	store   *db.DB
	service *Service
	userID  uint32
}

// newFixture builds a service on a real store whose clients are known without
// a fetch.
func newFixture(publicURL string, writes bool) *fixture {
	GinkgoHelper()
	configtest.Setup(map[string]any{
		"mcp": map[string]any{"enabled": true, "writes": writes},
	})
	GinkgoT().Setenv("STREAMLINE_PUBLIC_URL", publicURL)

	ctx := context.Background()
	client := dbtest.SetupTestDB(ctx)
	DeferCleanup(func() { Expect(client.Close()).To(Succeed()) })
	f := &fixture{ctx: ctx, client: client, store: db.New(client)}
	f.service = NewService(f.store, NewClientResolver(http.DefaultClient))
	f.knows(Client{
		ID:           testClientID,
		Name:         "Claude",
		Host:         "claude.ai",
		RedirectURIs: []string{testRedirect},
	})
	f.userID = f.createUser("owner@example.com")
	_, err := f.store.CreateSession(ctx, db.CreateSessionParams{
		JTI:       testSession,
		UserID:    f.userID,
		ExpiresAt: time.Now().Add(time.Hour),
	})
	Expect(err).NotTo(HaveOccurred())
	return f
}

func (f *fixture) knows(c Client) {
	f.service.clients.remember(c)
}

func (f *fixture) createUser(email string) uint32 {
	GinkgoHelper()
	u, err := f.store.CreateUser(f.ctx, db.CreateUserParams{
		Email:        email,
		PasswordHash: "hash",
		Role:         role.Seed(user.RoleMember),
		AuthMethod:   user.AuthMethodLocal,
	})
	Expect(err).NotTo(HaveOccurred())
	return u.ID
}

func authorizeRequest() AuthorizeRequest {
	sum := sha256.Sum256([]byte(testVerifier))
	return AuthorizeRequest{
		ClientID:            testClientID,
		RedirectURI:         testRedirect,
		State:               "a state",
		CodeChallenge:       base64.RawURLEncoding.EncodeToString(sum[:]),
		CodeChallengeMethod: "S256",
		Scope:               "read full offline_access",
		Resource:            testIssuer + "/mcp",
		ResponseType:        "code",
	}
}

// approve consents as the user and returns the code the client is sent.
func (f *fixture) approve(scope apikey.Scope) string {
	GinkgoHelper()
	to, err := f.service.Decide(
		f.ctx,
		f.userID,
		testSession,
		authorizeRequest(),
		true,
		scope,
	)
	Expect(err).NotTo(HaveOccurred())
	code := redirectQuery(to).Get("code")
	Expect(code).NotTo(BeEmpty())
	return code
}

func redirectQuery(uri string) url.Values {
	GinkgoHelper()
	u, err := url.Parse(uri)
	Expect(err).NotTo(HaveOccurred())
	return u.Query()
}

func codeForm(code string) url.Values {
	return url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {testClientID},
		"redirect_uri":  {testRedirect},
		"code_verifier": {testVerifier},
		"resource":      {testIssuer + "/mcp"},
	}
}

func refreshForm(token string) url.Values {
	return url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {token},
		"client_id":     {testClientID},
	}
}

func (f *fixture) connect(scope apikey.Scope) TokenResponse {
	GinkgoHelper()
	tokens, err := f.service.Exchange(f.ctx, codeForm(f.approve(scope)))
	Expect(err).NotTo(HaveOccurred())
	return tokens
}

type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r), nil
}

func (f *fixture) grants() []*ent.OAuthGrant {
	GinkgoHelper()
	grants, err := f.service.List(f.ctx, f.userID)
	Expect(err).NotTo(HaveOccurred())
	return grants
}

func expectTokenError(err error, code string) {
	GinkgoHelper()
	var refused *TokenError
	Expect(errors.As(err, &refused)).To(BeTrue(), "got %v", err)
	Expect(refused.Code).To(Equal(code))
}

var _ = Describe("Service", Label("unit", "oauth"), func() {
	var f *fixture

	BeforeEach(func() { f = newFixture(testIssuer, true) })

	It("takes a consent to a token that names its owner", func() {
		tokens := f.connect(apikey.ScopeRead)
		Expect(tokens.Scope).To(Equal("read"))
		Expect(tokens.TokenType).To(Equal("Bearer"))
		Expect(tokens.ExpiresIn).To(Equal(3600))
		Expect(tokens.AccessToken).To(HavePrefix("sla_"))
		Expect(tokens.RefreshToken).To(HavePrefix("slr_"))

		g, err := f.service.Authenticate(f.ctx, tokens.AccessToken)
		Expect(err).NotTo(HaveOccurred())
		Expect(g.Edges.Owner.ID).To(Equal(f.userID))
		Expect(g.Scope).To(Equal(oauthgrant.ScopeRead))
		Expect(g.ClientHost).To(Equal("claude.ai"))
		Expect(g.ClientName).To(Equal("Claude"))
		Expect(g.AccessExpiresAt).To(
			BeTemporally("~", time.Now().Add(time.Hour), time.Minute),
		)
		Expect(g.RefreshExpiresAt).To(
			BeTemporally("~", time.Now().Add(30*24*time.Hour), time.Minute),
		)
	})

	It("stores no token in clear", func() {
		tokens := f.connect(apikey.ScopeFull)
		g := f.grants()[0]
		for _, stored := range []string{g.AccessTokenHash, g.RefreshTokenHash} {
			Expect(stored).To(MatchRegexp("^[0-9a-f]{64}$"))
		}
		Expect(tokens.Scope).To(Equal("full"))
	})

	Describe("Inspect", func() {
		redirectError := func(req AuthorizeRequest) url.Values {
			GinkgoHelper()
			_, err := f.service.Inspect(f.ctx, req)
			var back *RedirectError
			Expect(errors.As(err, &back)).To(BeTrue(), "got %v", err)
			Expect(back.URI).To(HavePrefix(testRedirect + "?"))
			q := redirectQuery(back.URI)
			Expect(q.Get("iss")).To(Equal(testIssuer))
			Expect(q.Get("state")).To(Equal("a state"))
			Expect(q.Has("code")).To(BeFalse())
			return q
		}

		It("says who is asking, whatever scope they ask for", func() {
			req := authorizeRequest()
			req.Scope = "read full offline_access something"
			info, err := f.service.Inspect(f.ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Client.Host).To(Equal("claude.ai"))
			Expect(info.RedirectHost).To(Equal("claude.ai"))
			Expect(info.LoopbackOnly).To(BeFalse())
		})

		It("names the loopback host a local app is sent back to", func() {
			f.knows(Client{
				ID:           "https://claude.ai/oauth/claude-code-client-metadata",
				RedirectURIs: []string{"http://localhost/callback"},
			})
			req := authorizeRequest()
			req.ClientID = "https://claude.ai/oauth/claude-code-client-metadata"
			req.RedirectURI = "http://localhost:53123/callback"
			info, err := f.service.Inspect(f.ctx, req)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.RedirectHost).To(Equal("localhost"))
			Expect(info.LoopbackOnly).To(BeTrue())
		})

		It("takes a request naming no resource as one for /mcp", func() {
			req := authorizeRequest()
			req.Resource = ""
			_, err := f.service.Inspect(f.ctx, req)
			Expect(err).NotTo(HaveOccurred())
		})

		It("sends the client back when it names another address", func() {
			req := authorizeRequest()
			req.Resource = "https://192.168.1.10:8080/mcp"
			Expect(redirectError(req).Get("error")).To(Equal("invalid_target"))
		})

		It("sends the client back when it asks for anything but a code", func() {
			req := authorizeRequest()
			req.ResponseType = "token"
			Expect(redirectError(req).Get("error")).
				To(Equal("unsupported_response_type"))
		})

		DescribeTable("requires an S256 challenge",
			func(change func(*AuthorizeRequest)) {
				req := authorizeRequest()
				change(&req)
				Expect(redirectError(req).Get("error")).To(Equal("invalid_request"))
			},
			Entry("none", func(r *AuthorizeRequest) {
				r.CodeChallenge, r.CodeChallengeMethod = "", ""
			}),
			Entry("no method, which means plain", func(r *AuthorizeRequest) {
				r.CodeChallengeMethod = ""
			}),
			Entry("plain", func(r *AuthorizeRequest) {
				r.CodeChallengeMethod = "plain"
			}),
			Entry("not a digest", func(r *AuthorizeRequest) {
				r.CodeChallenge = "short"
			}),
		)

		It("never sends anyone to a redirect the client does not list", func() {
			req := authorizeRequest()
			req.RedirectURI = "https://evil.example/callback"
			req.ResponseType = "token"
			_, err := f.service.Inspect(f.ctx, req)
			Expect(err).To(MatchError(ErrInvalidRedirect))
		})

		It("refuses a client it cannot read", func() {
			req := authorizeRequest()
			req.ClientID = "http://claude.ai/client"
			_, err := f.service.Inspect(f.ctx, req)
			Expect(err).To(MatchError(ErrInvalidClient))
		})
	})

	Describe("Decide", func() {
		It("sends the code back with the state and the issuer", func() {
			to, err := f.service.Decide(
				f.ctx,
				f.userID,
				testSession,
				authorizeRequest(),
				true,
				apikey.ScopeRead,
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(to).To(HavePrefix(testRedirect + "?"))
			q := redirectQuery(to)
			Expect(q.Get("code")).NotTo(BeEmpty())
			Expect(q.Get("state")).To(Equal("a state"))
			Expect(q.Get("iss")).To(Equal(testIssuer))
		})

		It("keeps the redirect's own query", func() {
			f.knows(Client{
				ID:           testClientID,
				RedirectURIs: []string{testRedirect + "?b=2&a=1"},
			})
			req := authorizeRequest()
			req.RedirectURI = testRedirect + "?b=2&a=1"
			to, err := f.service.Decide(
				f.ctx, f.userID, testSession, req, true, apikey.ScopeRead,
			)
			Expect(err).NotTo(HaveOccurred())
			Expect(to).To(HavePrefix(testRedirect + "?b=2&a=1&"))
			Expect(redirectQuery(to).Get("code")).NotTo(BeEmpty())
		})

		It("reports a refusal without a code", func() {
			to, err := f.service.Decide(
				f.ctx,
				f.userID,
				testSession,
				authorizeRequest(),
				false,
				apikey.ScopeRead,
			)
			Expect(err).NotTo(HaveOccurred())
			q := redirectQuery(to)
			Expect(q.Get("error")).To(Equal("access_denied"))
			Expect(q.Get("state")).To(Equal("a state"))
			Expect(q.Get("iss")).To(Equal(testIssuer))
			Expect(q.Has("code")).To(BeFalse())
		})

		It("checks the request again", func() {
			req := authorizeRequest()
			req.RedirectURI = "https://evil.example/callback"
			_, err := f.service.Decide(
				f.ctx,
				f.userID,
				testSession,
				req,
				true,
				apikey.ScopeRead,
			)
			Expect(err).To(MatchError(ErrInvalidRedirect))
		})

		It("refuses a scope that is not one", func() {
			_, err := f.service.Decide(
				f.ctx,
				f.userID,
				testSession,
				authorizeRequest(),
				true,
				apikey.Scope("admin"),
			)
			Expect(err).To(HaveOccurred())
		})

		It("grants no writes while the server allows none", func() {
			f = newFixture(testIssuer, false)
			_, err := f.service.Decide(
				f.ctx,
				f.userID,
				testSession,
				authorizeRequest(),
				true,
				apikey.ScopeFull,
			)
			Expect(err).To(MatchError(ErrWritesOff))
			_, err = f.service.Decide(
				f.ctx,
				f.userID,
				testSession,
				authorizeRequest(),
				true,
				apikey.ScopeRead,
			)
			Expect(err).NotTo(HaveOccurred())
		})

		Describe("at twenty connected apps", func() {
			clientID := func(i int) string {
				return fmt.Sprintf("https://app%d.example/client", i)
			}
			var pending string

			BeforeEach(func() {
				pending = f.approve(apikey.ScopeRead)
				for i := range 20 {
					_, err := f.store.UpsertOAuthGrant(
						f.ctx, db.UpsertOAuthGrantParams{
							OwnerID:           f.userID,
							OwnerPasswordHash: "hash",
							ClientID:          clientID(i),
							ClientHost:        "app.example",
							Scope:             oauthgrant.ScopeRead,
							AccessTokenHash:   fmt.Sprintf("a%d", i),
							AccessExpiresAt:   time.Now().Add(time.Hour),
							RefreshTokenHash:  fmt.Sprintf("r%d", i),
							RefreshFamilyHash: fmt.Sprintf("f%d", i),
							RefreshExpiresAt:  time.Now().Add(time.Hour),
						},
					)
					Expect(err).NotTo(HaveOccurred())
				}
			})

			It("refuses another one", func() {
				_, err := f.service.Decide(
					f.ctx,
					f.userID,
					testSession,
					authorizeRequest(),
					true,
					apikey.ScopeRead,
				)
				Expect(err).To(MatchError(ErrQuota))
			})

			It("refuses a code allowed before the cap was reached", func() {
				_, err := f.service.Exchange(f.ctx, codeForm(pending))
				expectTokenError(err, "invalid_grant")
				Expect(f.grants()).To(HaveLen(20))
			})

			It("lets one of them connect again", func() {
				f.knows(Client{
					ID:           clientID(3),
					Host:         "app.example",
					RedirectURIs: []string{testRedirect},
				})
				req := authorizeRequest()
				req.ClientID = clientID(3)
				to, err := f.service.Decide(
					f.ctx, f.userID, testSession, req, true, apikey.ScopeFull,
				)
				Expect(err).NotTo(HaveOccurred())
				form := codeForm(redirectQuery(to).Get("code"))
				form.Set("client_id", clientID(3))
				_, err = f.service.Exchange(f.ctx, form)
				Expect(err).NotTo(HaveOccurred())
				Expect(f.grants()).To(HaveLen(20))
			})
		})
	})

	Describe("exchanging a code", func() {
		It("works once", func() {
			code := f.approve(apikey.ScopeRead)
			_, err := f.service.Exchange(f.ctx, codeForm(code))
			Expect(err).NotTo(HaveOccurred())
			_, err = f.service.Exchange(f.ctx, codeForm(code))
			expectTokenError(err, "invalid_grant")
		})

		It("ends after a minute", func() {
			code := f.approve(apikey.ScopeRead)
			for hash, c := range f.service.codes.pending {
				c.issuedAt = time.Now().Add(-61 * time.Second)
				f.service.codes.pending[hash] = c
			}
			_, err := f.service.Exchange(f.ctx, codeForm(code))
			expectTokenError(err, "invalid_grant")
		})

		DescribeTable("refuses a form that does not match the consent",
			func(field, value, code string) {
				form := codeForm(f.approve(apikey.ScopeRead))
				form.Set(field, value)
				_, err := f.service.Exchange(f.ctx, form)
				expectTokenError(err, code)
				Expect(f.grants()).To(BeEmpty())
			},
			Entry("a wrong verifier",
				"code_verifier", strings.Repeat("x", 43), "invalid_grant"),
			Entry("no verifier", "code_verifier", "", "invalid_grant"),
			Entry("another client",
				"client_id", "https://evil.example/client", "invalid_grant"),
			Entry("no client", "client_id", "", "invalid_request"),
			Entry("another redirect",
				"redirect_uri", "https://claude.ai/other", "invalid_grant"),
			Entry("another resource",
				"resource", "https://other.example/mcp", "invalid_target"),
			Entry("an unknown code", "code", "nope", "invalid_grant"),
			Entry("no code", "code", "", "invalid_request"),
			Entry("no grant type", "grant_type", "", "invalid_request"),
			Entry("another grant type",
				"grant_type", "client_credentials", "unsupported_grant_type"),
		)

		It("refuses a code from before the password changed", func() {
			code := f.approve(apikey.ScopeFull)
			Expect(f.store.UpdateUserPassword(f.ctx, f.userID, "new")).To(Succeed())
			_, err := f.service.Exchange(f.ctx, codeForm(code))
			expectTokenError(err, "invalid_grant")
			Expect(f.grants()).To(BeEmpty())
		})

		Describe("allowed while the app's document was on its way", func() {
			// consentWhile approves an app whose document answers only once
			// meanwhile has run, and returns what its code is exchanged for.
			consentWhile := func(meanwhile func()) error {
				GinkgoHelper()
				const id = "https://slow.example/client"
				f.service.clients = NewClientResolver(&http.Client{
					Transport: roundTrip(func(*http.Request) *http.Response {
						meanwhile()
						rec := httptest.NewRecorder()
						Expect(json.NewEncoder(rec).Encode(clientDocument{
							ClientID: id, RedirectURIs: []string{testRedirect},
						})).To(Succeed())
						return rec.Result()
					}),
				})
				req := authorizeRequest()
				req.ClientID = id
				to, err := f.service.Decide(
					f.ctx, f.userID, testSession, req, true, apikey.ScopeFull,
				)
				Expect(err).NotTo(HaveOccurred())
				form := codeForm(redirectQuery(to).Get("code"))
				form.Set("client_id", id)
				_, err = f.service.Exchange(f.ctx, form)
				return err
			}

			It("connects when nothing happened meanwhile", func() {
				Expect(consentWhile(func() {})).To(Succeed())
			})

			It("is refused when the password changed meanwhile", func() {
				expectTokenError(consentWhile(func() {
					Expect(f.store.UpdateUserPassword(f.ctx, f.userID, "new")).
						To(Succeed())
				}), "invalid_grant")
				Expect(f.grants()).To(BeEmpty())
			})

			It("is refused when the session ended meanwhile", func() {
				expectTokenError(consentWhile(func() {
					Expect(f.store.RevokeAllUserSessions(
						f.ctx, f.userID, time.Now(),
					)).To(Succeed())
				}), "invalid_grant")
				Expect(f.grants()).To(BeEmpty())
			})
		})

		DescribeTable("refuses the code of a session that has ended since",
			func(end func() error) {
				code := f.approve(apikey.ScopeFull)
				Expect(end()).To(Succeed())
				_, err := f.service.Exchange(f.ctx, codeForm(code))
				expectTokenError(err, "invalid_grant")
				Expect(f.grants()).To(BeEmpty())
			},
			Entry("revoked", func() error {
				return f.store.RevokeSessionByJTI(f.ctx, testSession, time.Now())
			}),
			Entry("expired", func() error {
				return f.client.Session.Update().
					SetExpiresAt(time.Now().Add(-time.Second)).Exec(f.ctx)
			}),
			Entry("gone", func() error {
				_, err := f.client.Session.Delete().Exec(f.ctx)
				return err
			}),
		)

		It("refuses the code of a deleted account", func() {
			code := f.approve(apikey.ScopeRead)
			Expect(f.client.User.DeleteOneID(f.userID).Exec(f.ctx)).To(Succeed())
			_, err := f.service.Exchange(f.ctx, codeForm(code))
			expectTokenError(err, "invalid_grant")
		})

		It("replaces what the app held before", func() {
			first := f.connect(apikey.ScopeFull)
			second := f.connect(apikey.ScopeRead)
			Expect(f.grants()).To(HaveLen(1))
			_, err := f.service.Authenticate(f.ctx, first.AccessToken)
			Expect(err).To(MatchError(ErrInvalidToken))
			_, err = f.service.Exchange(f.ctx, refreshForm(first.RefreshToken))
			expectTokenError(err, "invalid_grant")
			g, err := f.service.Authenticate(f.ctx, second.AccessToken)
			Expect(err).NotTo(HaveOccurred())
			Expect(g.Scope).To(Equal(oauthgrant.ScopeRead))
		})
	})

	Describe("exchanging a refresh token", func() {
		var first TokenResponse

		BeforeEach(func() { first = f.connect(apikey.ScopeFull) })

		refresh := func(token string) (TokenResponse, error) {
			return f.service.Exchange(f.ctx, refreshForm(token))
		}

		// age moves the last rotation into the past, in memory and in the row.
		age := func(by time.Duration) {
			GinkgoHelper()
			at := time.Now().Add(-by)
			for hash, e := range f.service.rotations.recent {
				e.at = at
				f.service.rotations.recent[hash] = e
			}
			Expect(f.client.OAuthGrant.Update().SetRotatedAt(at).Exec(f.ctx)).
				To(Succeed())
		}

		It("replaces both tokens and keeps the scope", func() {
			second, err := refresh(first.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
			Expect(second.Scope).To(Equal("full"))
			Expect(second.AccessToken).NotTo(Equal(first.AccessToken))
			Expect(second.RefreshToken).NotTo(Equal(first.RefreshToken))
			_, err = f.service.Authenticate(f.ctx, first.AccessToken)
			Expect(err).To(MatchError(ErrInvalidToken))
			_, err = f.service.Authenticate(f.ctx, second.AccessToken)
			Expect(err).NotTo(HaveOccurred())
			_, err = refresh(second.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
		})

		It("answers the same tokens to the retired one for a minute", func() {
			second, err := refresh(first.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
			age(59 * time.Second)
			again, err := refresh(first.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
			Expect(again).To(Equal(second))
			_, err = f.service.Authenticate(f.ctx, again.AccessToken)
			Expect(err).NotTo(HaveOccurred())
		})

		It("disconnects the app when the retired one comes back later", func() {
			second, err := refresh(first.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
			age(61 * time.Second)
			_, err = refresh(first.RefreshToken)
			expectTokenError(err, "invalid_grant")
			Expect(f.grants()).To(BeEmpty())
			_, err = f.service.Authenticate(f.ctx, second.AccessToken)
			Expect(err).To(MatchError(ErrInvalidToken))
		})

		It("disconnects the app when one retired two rotations ago comes back",
			func() {
				second, err := refresh(first.RefreshToken)
				Expect(err).NotTo(HaveOccurred())
				third, err := refresh(second.RefreshToken)
				Expect(err).NotTo(HaveOccurred())
				age(61 * time.Second)
				_, err = refresh(first.RefreshToken)
				expectTokenError(err, "invalid_grant")
				Expect(f.grants()).To(BeEmpty())
				_, err = f.service.Authenticate(f.ctx, third.AccessToken)
				Expect(err).To(MatchError(ErrInvalidToken))
			})

		It("disconnects the app of a thief who never stops refreshing", func() {
			last, err := refresh(first.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
			age(61 * time.Second)
			for range 2 {
				last, err = refresh(last.RefreshToken)
				Expect(err).NotTo(HaveOccurred())
			}
			_, err = refresh(first.RefreshToken)
			expectTokenError(err, "invalid_grant")
			Expect(f.grants()).To(BeEmpty())
		})

		It("brings a client two rotations behind up to date for a minute",
			func() {
				second, err := refresh(first.RefreshToken)
				Expect(err).NotTo(HaveOccurred())
				third, err := refresh(second.RefreshToken)
				Expect(err).NotTo(HaveOccurred())
				again, err := refresh(first.RefreshToken)
				Expect(err).NotTo(HaveOccurred())
				Expect(again).To(Equal(third))
				Expect(f.grants()).To(HaveLen(1))
			})

		It("keeps the app when a restart lost the answer", func() {
			second, err := refresh(first.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
			clear(f.service.rotations.recent)
			_, err = refresh(first.RefreshToken)
			expectTokenError(err, "invalid_grant")
			Expect(f.grants()).To(HaveLen(1))
			_, err = refresh(second.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
		})

		It("disconnects the app when the retired one comes back after a restart",
			func() {
				_, err := refresh(first.RefreshToken)
				Expect(err).NotTo(HaveOccurred())
				age(61 * time.Second)
				clear(f.service.rotations.recent)
				_, err = refresh(first.RefreshToken)
				expectTokenError(err, "invalid_grant")
				Expect(f.grants()).To(BeEmpty())
			})

		It("rotates once for ten requests at the same instant", func() {
			var (
				wg      sync.WaitGroup
				start   = make(chan struct{})
				answers [10]TokenResponse
				errs    [10]error
			)
			for i := range answers {
				wg.Go(func() {
					<-start
					answers[i], errs[i] = refresh(first.RefreshToken)
				})
			}
			close(start)
			wg.Wait()

			for i := range answers {
				Expect(errs[i]).NotTo(HaveOccurred())
				Expect(answers[i]).To(Equal(answers[0]))
			}
			Expect(f.service.rotations.recent).To(HaveLen(1))
			g := f.grants()
			Expect(g).To(HaveLen(1))
			Expect(g[0].AccessTokenHash).To(Equal(hashToken(answers[0].AccessToken)))
			Expect(g[0].RefreshTokenHash).
				To(Equal(hashToken(answers[0].RefreshToken)))
			Expect(g[0].PreviousRefreshHash).
				To(Equal(hashToken(first.RefreshToken)))
		})

		It("finishes for a client that hung up", func() {
			gone, cancel := context.WithCancel(f.ctx)
			cancel()
			second, err := f.service.Exchange(gone, refreshForm(first.RefreshToken))
			Expect(err).NotTo(HaveOccurred())
			again, err := refresh(first.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
			Expect(again).To(Equal(second))
		})

		It("refuses another client, and leaves the grant alone", func() {
			form := refreshForm(first.RefreshToken)
			form.Set("client_id", "https://evil.example/client")
			_, err := f.service.Exchange(f.ctx, form)
			expectTokenError(err, "invalid_grant")

			_, err = refresh(first.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
			_, err = f.service.Exchange(f.ctx, form)
			expectTokenError(err, "invalid_grant")
			age(61 * time.Second)
			_, err = f.service.Exchange(f.ctx, form)
			expectTokenError(err, "invalid_grant")
			Expect(f.grants()).To(HaveLen(1))
		})

		It("refuses an expired one, an unknown one and an access token", func() {
			_, err := refresh("slr_unknown")
			expectTokenError(err, "invalid_grant")
			_, err = refresh(first.AccessToken)
			expectTokenError(err, "invalid_grant")
			_, err = refresh("")
			expectTokenError(err, "invalid_request")

			Expect(f.client.OAuthGrant.Update().
				SetRefreshExpiresAt(time.Now().Add(-time.Second)).
				Exec(f.ctx)).To(Succeed())
			_, err = refresh(first.RefreshToken)
			expectTokenError(err, "invalid_grant")
		})

		It("forgets the tokens it remembered once their minute is over", func() {
			second, err := refresh(first.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
			age(61 * time.Second)
			_, err = refresh(second.RefreshToken)
			Expect(err).NotTo(HaveOccurred())
			Expect(f.service.rotations.recent).To(HaveLen(1))
			Expect(f.service.rotations.recent).
				To(HaveKey(hashToken(second.RefreshToken)))
		})
	})

	Describe("Authenticate", func() {
		It("refuses an expired token, an unknown one and a refresh token", func() {
			tokens := f.connect(apikey.ScopeRead)
			for _, token := range []string{"", "sla_unknown", tokens.RefreshToken} {
				_, err := f.service.Authenticate(f.ctx, token)
				Expect(err).To(MatchError(ErrInvalidToken))
			}
			Expect(f.client.OAuthGrant.Update().
				SetAccessExpiresAt(time.Now().Add(-time.Second)).
				Exec(f.ctx)).To(Succeed())
			_, err := f.service.Authenticate(f.ctx, tokens.AccessToken)
			Expect(err).To(MatchError(ErrInvalidToken))
		})

		It("tells a store failure from a bad token", func() {
			tokens := f.connect(apikey.ScopeRead)
			gone, cancel := context.WithCancel(f.ctx)
			cancel()
			_, err := f.service.Authenticate(gone, tokens.AccessToken)
			Expect(err).To(HaveOccurred())
			Expect(err).NotTo(MatchError(ErrInvalidToken))
		})

		It("stamps the last use every five minutes at most", func() {
			tokens := f.connect(apikey.ScopeRead)
			use := func() time.Time {
				GinkgoHelper()
				_, err := f.service.Authenticate(f.ctx, tokens.AccessToken)
				Expect(err).NotTo(HaveOccurred())
				return *f.grants()[0].LastUsedAt
			}
			stamp := func(at time.Time) {
				GinkgoHelper()
				Expect(f.client.OAuthGrant.Update().SetLastUsedAt(at).
					Exec(f.ctx)).To(Succeed())
			}
			Expect(use()).To(BeTemporally("~", time.Now(), time.Minute))

			recent := time.Now().Add(-4 * time.Minute)
			stamp(recent)
			Expect(use()).To(BeTemporally("~", recent, time.Second))

			stamp(time.Now().Add(-6 * time.Minute))
			Expect(use()).To(BeTemporally("~", time.Now(), time.Minute))
		})
	})

	Describe("Revoke", func() {
		It("ends the owner's app and nobody else's", func() {
			tokens := f.connect(apikey.ScopeRead)
			id := f.grants()[0].ID
			other := f.createUser("other@example.com")

			Expect(f.service.Revoke(f.ctx, other, id)).
				To(MatchError(ErrGrantNotFound))
			Expect(f.service.Revoke(f.ctx, f.userID, id)).To(Succeed())
			_, err := f.service.Authenticate(f.ctx, tokens.AccessToken)
			Expect(err).To(MatchError(ErrInvalidToken))
			_, err = f.service.Exchange(f.ctx, refreshForm(tokens.RefreshToken))
			expectTokenError(err, "invalid_grant")
		})
	})

	Describe("Purge", func() {
		It("drops the grants whose refresh token expired before", func() {
			f.connect(apikey.ScopeRead)
			n, err := f.service.Purge(f.ctx, time.Now())
			Expect(err).NotTo(HaveOccurred())
			Expect(n).To(BeZero())
			n, err = f.service.Purge(f.ctx, time.Now().Add(31*24*time.Hour))
			Expect(err).NotTo(HaveOccurred())
			Expect(n).To(Equal(1))
		})
	})
})

var _ = Describe("Issuer", Label("unit", "oauth"), func() {
	DescribeTable("is the public URL when that can be one",
		func(publicURL string, enabled bool, issuer string) {
			configtest.Setup(map[string]any{
				"mcp": map[string]any{"enabled": enabled},
			})
			GinkgoT().Setenv("STREAMLINE_PUBLIC_URL", publicURL)
			got, on := Issuer()
			Expect(got).To(Equal(issuer))
			Expect(on).To(Equal(issuer != ""))
		},
		Entry("https", "https://media.example", true, "https://media.example"),
		Entry("a trailing slash",
			"https://media.example/", true, "https://media.example"),
		Entry("a port",
			"https://media.example:8443", true, "https://media.example:8443"),
		Entry("mcp off", "https://media.example", false, ""),
		Entry("plain http", "http://media.example", true, ""),
		Entry("none configured", "", true, ""),
		Entry("a path", "https://media.example/streamline", true, ""),
		Entry("a query", "https://media.example?x=1", true, ""),
		Entry("userinfo", "https://user:pass@media.example", true, ""),
		Entry("no host", "https://", true, ""),
	)
})
