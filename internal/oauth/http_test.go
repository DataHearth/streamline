package oauth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent/apikey"
)

var _ = Describe("Routes", Label("unit", "oauth"), func() {
	var f *fixture

	BeforeEach(func() { f = newFixture(testIssuer+"/", true) })

	do := func(method, path, contentType, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		rec := httptest.NewRecorder()
		f.service.Routes().ServeHTTP(rec, req)
		return rec
	}
	const form = "application/x-www-form-urlencoded"

	It("describes the protected resource at both paths", func() {
		for _, path := range []string{
			"/.well-known/oauth-protected-resource",
			"/.well-known/oauth-protected-resource/mcp",
		} {
			rec := do(http.MethodGet, path, "", "")
			Expect(rec.Code).To(Equal(http.StatusOK))
			Expect(rec.Header().Get("Content-Type")).To(Equal("application/json"))
			Expect(rec.Body.String()).To(MatchJSON(`{
				"resource": "https://media.example/mcp",
				"authorization_servers": ["https://media.example"],
				"scopes_supported": ["read", "full"],
				"bearer_methods_supported": ["header"]
			}`))
		}
	})

	It("describes the authorization server", func() {
		rec := do(
			http.MethodGet, "/.well-known/oauth-authorization-server", "", "",
		)
		Expect(rec.Code).To(Equal(http.StatusOK))
		Expect(rec.Body.String()).To(MatchJSON(`{
			"issuer": "https://media.example",
			"authorization_endpoint": "https://media.example/oauth/authorize",
			"token_endpoint": "https://media.example/oauth/token",
			"response_types_supported": ["code"],
			"grant_types_supported": ["authorization_code", "refresh_token"],
			"scopes_supported": ["read", "full", "offline_access"],
			"token_endpoint_auth_methods_supported": ["none"],
			"code_challenge_methods_supported": ["S256"],
			"client_id_metadata_document_supported": true,
			"authorization_response_iss_parameter_supported": true
		}`))
	})

	It("names one issuer in the redirect and in its metadata", func() {
		rec := do(
			http.MethodGet, "/.well-known/oauth-authorization-server", "", "",
		)
		var metadata struct{ Issuer string }
		Expect(json.Unmarshal(rec.Body.Bytes(), &metadata)).To(Succeed())
		to, err := f.service.Decide(
			f.ctx, f.userID, testSession, authorizeRequest(), true, apikey.ScopeRead,
		)
		Expect(err).NotTo(HaveOccurred())
		Expect(redirectQuery(to).Get("iss")).To(Equal(metadata.Issuer))
	})

	It("answers 404 for a document it does not serve", func() {
		rec := do(http.MethodGet, "/.well-known/openid-configuration", "", "")
		Expect(rec.Code).To(Equal(http.StatusNotFound))
	})

	It("serves the same under another router", func() {
		outer := chi.NewRouter()
		outer.Handle("/.well-known/*", f.service.Routes())
		rec := httptest.NewRecorder()
		outer.ServeHTTP(rec, httptest.NewRequest(
			http.MethodGet, "/.well-known/oauth-protected-resource/mcp", nil,
		))
		Expect(rec.Code).To(Equal(http.StatusOK))
	})

	Describe("the token endpoint", func() {
		refused := func(rec *httptest.ResponseRecorder, code string) {
			GinkgoHelper()
			Expect(rec.Code).To(Equal(http.StatusBadRequest))
			Expect(rec.Header().Get("Cache-Control")).To(Equal("no-store"))
			Expect(rec.Body.String()).To(MatchJSON(`{"error":"` + code + `"}`))
		}

		It("answers the tokens, never to be cached", func() {
			rec := do(http.MethodPost, "/oauth/token", form+"; charset=utf-8",
				codeForm(f.approve(apikey.ScopeRead)).Encode())
			Expect(rec.Code).To(Equal(http.StatusOK))
			Expect(rec.Header().Get("Cache-Control")).To(Equal("no-store"))
			Expect(rec.Header().Get("Content-Type")).To(Equal("application/json"))
			var body map[string]any
			Expect(json.Unmarshal(rec.Body.Bytes(), &body)).To(Succeed())
			Expect(body).To(SatisfyAll(
				HaveLen(5),
				HaveKeyWithValue("access_token", HavePrefix("sla_")),
				HaveKeyWithValue("refresh_token", HavePrefix("slr_")),
				HaveKeyWithValue("token_type", "Bearer"),
				HaveKeyWithValue("expires_in", BeEquivalentTo(3600)),
				HaveKeyWithValue("scope", "read"),
			))
		})

		It("answers a retired refresh token byte for byte the same", func() {
			tokens := f.connect(apikey.ScopeRead)
			body := refreshForm(tokens.RefreshToken).Encode()
			first := do(http.MethodPost, "/oauth/token", form, body)
			second := do(http.MethodPost, "/oauth/token", form, body)
			Expect(first.Code).To(Equal(http.StatusOK))
			Expect(second.Code).To(Equal(http.StatusOK))
			Expect(second.Body.Bytes()).To(Equal(first.Body.Bytes()))
		})

		It("refuses a body that is not a form", func() {
			refused(do(http.MethodPost, "/oauth/token", "application/json",
				`{"grant_type":"refresh_token"}`), "invalid_request")
		})

		It("reads nothing from the address", func() {
			code := f.approve(apikey.ScopeRead)
			refused(do(http.MethodPost,
				"/oauth/token?"+codeForm(code).Encode(), form, ""),
				"invalid_request")
		})

		It("refuses a body no token request needs", func() {
			body := url.Values{"code": {strings.Repeat("x", 65<<10)}}
			refused(do(http.MethodPost, "/oauth/token", form, body.Encode()),
				"invalid_request")
		})

		It("names the refusal", func() {
			refused(do(http.MethodPost, "/oauth/token", form,
				refreshForm("slr_unknown").Encode()), "invalid_grant")
		})

		It("answers 500 for a failure of its own, without the reason", func() {
			Expect(f.client.Close()).To(Succeed())
			rec := do(http.MethodPost, "/oauth/token", form,
				refreshForm("slr_unknown").Encode())
			Expect(rec.Code).To(Equal(http.StatusInternalServerError))
			Expect(rec.Header().Get("Cache-Control")).To(Equal("no-store"))
			Expect(rec.Body.String()).To(MatchJSON(`{"error":"server_error"}`))
		})
	})
})
