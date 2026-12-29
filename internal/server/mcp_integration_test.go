package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/mock"
	"golang.org/x/oauth2"

	entuser "github.com/datahearth/streamline/ent/user"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/db"
	moviesvc "github.com/datahearth/streamline/internal/media/movie"
	"github.com/datahearth/streamline/internal/metadata"
	metadatamocks "github.com/datahearth/streamline/internal/metadata/mocks"
	"github.com/datahearth/streamline/internal/oauth"
	"github.com/datahearth/streamline/internal/server/middleware"
	"github.com/datahearth/streamline/internal/server/restapi"
	"github.com/datahearth/streamline/internal/testutil"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
)

const (
	assistantID       = "https://assistant.example/client.json"
	assistantRedirect = "https://assistant.example/callback"
)

// assistantDocument answers for assistant.example, which the real resolver
// would refuse to look for on this machine.
type assistantDocument struct{}

func (assistantDocument) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.String() != assistantID {
		return nil, fmt.Errorf("unexpected fetch of %s", r.URL)
	}
	body, err := json.Marshal(map[string]any{
		"client_id":                  assistantID,
		"client_name":                "Assistant",
		"redirect_uris":              []string{assistantRedirect},
		"token_endpoint_auth_method": "none",
	})
	if err != nil {
		return nil, err
	}
	return &http.Response{
		StatusCode: http.StatusOK,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(bytes.NewReader(body)),
		Request:    r,
	}, nil
}

// heldTokens is a token source whose tokens the spec can replace, as a client
// does with the pair a refresh gave it.
type heldTokens struct{ current *oauth2.Token }

func (h *heldTokens) Token() (*oauth2.Token, error) { return h.current, nil }

// The assistant here is the SDK's own client: it finds the authorization
// server, signs in and exchanges the code by itself, so nothing in this spec
// repeats Streamline's reading of those protocols.
var _ = Describe("An assistant", Label("integration", "server", "mcp"), func() {
	It("signs in, acts within the user's switch, and is disconnected", func() {
		ctx := context.Background()

		By("starting the server under an https address")
		configtest.Setup(map[string]any{
			"auth": map[string]any{
				"mode": "full", "session_secret": "test-secret-key-for-jwt",
			},
			"mcp":      map[string]any{"enabled": true, "writes": true},
			"metadata": map[string]any{"tmdb_region": ""},
			"quality_profiles": []map[string]any{{
				"name": "HD", "preferred_resolution": "1080p",
				"min_resolution": "720p",
			}},
			"movie_quality_default_profile":  "HD",
			"series_quality_default_profile": "HD",
		})
		ts := httptest.NewUnstartedServer(nil)
		issuer := "https://" + ts.Listener.Addr().String()
		GinkgoT().Setenv("STREAMLINE_PUBLIC_URL", issuer)

		client := dbtest.SetupTestDB(ctx)
		DeferCleanup(func() { Expect(client.Close()).To(Succeed()) })
		store := db.New(client)
		authSvc, err := auth.New(store)
		Expect(err).NotTo(HaveOccurred())
		catalog := metadatamocks.NewMockProvider(GinkgoT())
		movies := moviesvc.NewService(store, catalog, nil, nil, nil, nil)
		DeferCleanup(func() {
			testutil.StopBackground([]*moviesvc.Service{movies})
		})
		ts.Config.Handler = New(Config{
			DB:       store,
			Ent:      client,
			Movies:   movies,
			Metadata: catalog,
			Auth:     authSvc,
			OAuth: oauth.NewService(store, oauth.NewClientResolver(
				&http.Client{Transport: assistantDocument{}},
			)),
			AuthMiddleware: middleware.NewAuth(authSvc, nil, authExcludePaths, nil),
		}).Router()
		ts.StartTLS()
		DeferCleanup(ts.Close)

		By("signing the user in on the web")
		_, err = authSvc.CreateUserDirect(
			ctx, "member@example.com", "password123",
			string(entuser.RoleMember), "",
		)
		Expect(err).NotTo(HaveOccurred())
		login, err := authSvc.Login(
			ctx, "member@example.com", "password123", auth.SessionMeta{},
		)
		Expect(err).NotTo(HaveOccurred())

		// browser calls the API as the user's own page does.
		browser := func(method, path string, in, out any) int {
			GinkgoHelper()
			var body io.Reader = http.NoBody
			if in != nil {
				raw, err := json.Marshal(in)
				Expect(err).NotTo(HaveOccurred())
				body = bytes.NewReader(raw)
			}
			req, err := http.NewRequest(method, issuer+"/api/v1"+path, body)
			Expect(err).NotTo(HaveOccurred())
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+login)
			resp, err := ts.Client().Do(req)
			Expect(err).NotTo(HaveOccurred())
			defer resp.Body.Close()
			if out != nil {
				Expect(json.NewDecoder(resp.Body).Decode(out)).To(Succeed())
			}
			return resp.StatusCode
		}

		// approve is the user reading the consent page and allowing changes.
		approve := func(
			_ context.Context, args *mcpauth.AuthorizationArgs,
		) (*mcpauth.AuthorizationResult, error) {
			defer GinkgoRecover()
			asked, err := url.Parse(args.URL)
			Expect(err).NotTo(HaveOccurred())
			Expect(asked.Path).To(Equal("/oauth/authorize"))

			var consent restapi.OAuthConsent
			Expect(browser(
				http.MethodGet, "/oauth/consent?"+asked.RawQuery, nil, &consent,
			)).To(Equal(http.StatusOK))
			Expect(consent.RedirectTo).To(BeNil())
			Expect(consent.ClientHost).To(Equal("assistant.example"))
			Expect(consent.ServerWrites).To(BeTrue())

			q := asked.Query()
			var decided restapi.OAuthDecision
			Expect(browser(
				http.MethodPost, "/oauth/consent", restapi.OAuthDecisionRequest{
					Approve:             true,
					Scope:               new(restapi.ApiKeyScopeFull),
					ClientId:            q.Get("client_id"),
					RedirectUri:         q.Get("redirect_uri"),
					ResponseType:        new(q.Get("response_type")),
					State:               new(q.Get("state")),
					CodeChallenge:       new(q.Get("code_challenge")),
					CodeChallengeMethod: new(q.Get("code_challenge_method")),
					Resource:            new(q.Get("resource")),
				}, &decided,
			)).To(Equal(http.StatusOK))
			Expect(decided.RedirectTo).To(HavePrefix(assistantRedirect + "?"))
			back, err := url.Parse(decided.RedirectTo)
			Expect(err).NotTo(HaveOccurred())
			return &mcpauth.AuthorizationResult{
				Code:  back.Query().Get("code"),
				State: back.Query().Get("state"),
				Iss:   back.Query().Get("iss"),
			}, nil
		}

		By("connecting: the 401 leads to the sign-in, the sign-in to a token")
		var (
			tokens  = &heldTokens{}
			refresh func() (*oauth2.Token, error)
		)
		signIn, err := mcpauth.NewAuthorizationCodeHandler(
			&mcpauth.AuthorizationCodeHandlerConfig{
				ClientIDMetadataDocumentConfig: &mcpauth.
					ClientIDMetadataDocumentConfig{URL: assistantID},
				RedirectURL:              assistantRedirect,
				AuthorizationCodeFetcher: approve,
				RequestRefreshToken:      true,
				Client:                   ts.Client(),
				NewTokenSource: func(
					ctx context.Context, cfg *oauth2.Config, tok *oauth2.Token,
				) (oauth2.TokenSource, error) {
					tokens.current = tok
					refresh = func() (*oauth2.Token, error) {
						stale := *tokens.current
						stale.Expiry = time.Now().Add(-time.Hour)
						return cfg.TokenSource(ctx, &stale).Token()
					}
					return tokens, nil
				},
			},
		)
		Expect(err).NotTo(HaveOccurred())
		session, err := mcp.NewClient(
			&mcp.Implementation{Name: "assistant"}, nil,
		).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:             issuer + "/mcp",
			HTTPClient:           ts.Client(),
			OAuthHandler:         signIn,
			DisableStandaloneSSE: true,
		}, nil)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(session.Close)
		Expect(tokens.current.RefreshToken).NotTo(BeEmpty())

		call := func(tool string, args map[string]any) *mcp.CallToolResult {
			GinkgoHelper()
			res, err := session.CallTool(
				ctx, &mcp.CallToolParams{Name: tool, Arguments: args},
			)
			Expect(err).NotTo(HaveOccurred())
			return res
		}
		text := func(res *mcp.CallToolResult) string {
			GinkgoHelper()
			Expect(res.Content).To(HaveLen(1))
			return res.Content[0].(*mcp.TextContent).Text
		}
		film := func(id string) map[string]any {
			return map[string]any{
				"kind": "movie", "external_id": id, "monitor": "yes",
			}
		}
		movieCount := func() int {
			GinkgoHelper()
			return client.Movie.Query().CountX(ctx)
		}

		By("reading the library")
		client.Movie.Create().SetTitle("Alien").SetOriginalTitle("Alien").
			SetYear(1979).SetTmdbID(348).SaveX(ctx)
		read := call("library_summary", nil)
		Expect(read.IsError).To(BeFalse(), text(read))
		var summary restapi.LibrarySummary
		Expect(json.Unmarshal([]byte(text(read)), &summary)).To(Succeed())
		Expect(summary.Movies.Total).To(BeEquivalentTo(1))

		By("adding a title")
		catalog.EXPECT().GetMovie(mock.Anything, uint32(550)).
			Return(&metadata.MovieDetails{
				TMDBID: 550, Title: "Fight Club", OriginalTitle: "Fight Club",
				Year: 1999,
			}, nil).Once()
		done := call("add_title", film("550"))
		Expect(done.IsError).To(BeFalse(), text(done))
		Expect(movieCount()).To(Equal(2))

		By("being refused once the user turned changes off")
		Expect(browser(
			http.MethodPatch, "/auth/me",
			map[string]any{"assistant_writes": false}, nil,
		)).To(Equal(http.StatusOK))
		refused := call("add_title", film("680"))
		Expect(refused.IsError).To(BeTrue())
		Expect(text(refused)).To(ContainSubstring("turned off on your Streamline"))
		Expect(movieCount()).To(Equal(2))

		By("renewing its token")
		before := tokens.current.AccessToken
		renewed, err := refresh()
		Expect(err).NotTo(HaveOccurred())
		Expect(renewed.AccessToken).NotTo(Equal(before))
		tokens.current = renewed
		Expect(call("library_summary", nil).IsError).To(BeFalse())

		By("being disconnected by the user")
		var apps []restapi.ConnectedApp
		Expect(browser(
			http.MethodGet, "/account/connected-apps", nil, &apps,
		)).To(Equal(http.StatusOK))
		Expect(apps).To(HaveLen(1))
		Expect(apps[0].Scope).To(Equal(restapi.ApiKeyScopeFull))
		Expect(browser(
			http.MethodDelete,
			fmt.Sprintf("/account/connected-apps/%d", apps[0].Id), nil, nil,
		)).To(Equal(http.StatusNoContent))

		req, err := http.NewRequest(http.MethodPost, issuer+"/mcp",
			strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`))
		Expect(err).NotTo(HaveOccurred())
		req.Header.Set("Authorization", "Bearer "+renewed.AccessToken)
		resp, err := ts.Client().Do(req)
		Expect(err).NotTo(HaveOccurred())
		defer resp.Body.Close()
		Expect(resp.StatusCode).To(Equal(http.StatusUnauthorized))
		_, err = refresh()
		var gone *oauth2.RetrieveError
		Expect(err).To(BeAssignableToTypeOf(gone))
	})
})
