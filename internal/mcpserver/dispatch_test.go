package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent/apikey"
	entuser "github.com/datahearth/streamline/ent/user"
)

var _ = Describe("Dispatcher", Label("unit", "mcp"), func() {
	ctx := context.Background()

	It("sends the query and the body, and reads the answer", func() {
		var got struct {
			method, path, query, contentType, body string
		}
		d := Dispatcher{Root: http.HandlerFunc(
			func(w http.ResponseWriter, r *http.Request) {
				defer GinkgoRecover()
				body, err := io.ReadAll(r.Body)
				Expect(err).NotTo(HaveOccurred())
				got.method, got.path = r.Method, r.URL.Path
				got.query, got.body = r.URL.RawQuery, string(body)
				got.contentType = r.Header.Get("Content-Type")
				w.WriteHeader(http.StatusCreated)
				Expect(json.NewEncoder(w).Encode(stubOutput{Title: "Alien"})).
					To(Succeed())
			},
		)}

		var out stubOutput
		Expect(d.Do(
			ctx, Caller{}, http.MethodPost, "/api/v1/movies?x=1 2",
			url.Values{"limit": {"10"}}, stubInput{ID: 3}, &out,
		)).To(Succeed())
		Expect(out.Title).To(Equal("Alien"))
		Expect(got.method).To(Equal(http.MethodPost))
		Expect(got.path).To(Equal("/api/v1/movies?x=1 2"))
		Expect(got.query).To(Equal("limit=10"))
		Expect(got.contentType).To(Equal("application/json"))
		Expect(got.body).To(MatchJSON(`{"id":3}`))
	})

	DescribeTable(
		"passes a refusal on in the API's words",
		func(status int, body, code, message string) {
			d := Dispatcher{Root: http.HandlerFunc(
				func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(status)
					_, err := io.WriteString(w, body)
					Expect(err).NotTo(HaveOccurred())
				},
			)}
			var out stubOutput
			err := d.Do(
				ctx, Caller{}, http.MethodGet, "/api/v1/movies", nil, nil, &out,
			)
			Expect(err).To(Equal(
				&APIError{Status: status, Code: code, Message: message},
			))
			Expect(err).To(MatchError(message))
		},
		Entry("a handler's", http.StatusUnprocessableEntity,
			`{"message":"no release  matched","code":"grab_rejected"}`,
			"grab_rejected", "no release  matched"),
		Entry("the auth middleware's", http.StatusForbidden,
			"this API key is read-only\n", "", "this API key is read-only"),
		Entry("one without words", http.StatusInternalServerError,
			"", "", "Internal Server Error"),
		Entry("a redirect", http.StatusFound, "", "", "Found"),
	)

	It("reports an answer that is not what was asked for", func() {
		d := Dispatcher{Root: http.HandlerFunc(
			func(w http.ResponseWriter, _ *http.Request) {
				_, err := io.WriteString(w, "<!doctype html>")
				Expect(err).NotTo(HaveOccurred())
			},
		)}
		var out stubOutput
		Expect(d.Do(
			ctx, Caller{}, http.MethodGet, "/api/v1/movies", nil, nil, &out,
		)).To(MatchError(ContainSubstring("decode GET /api/v1/movies")))
	})

	It("sends nothing once the caller has gone", func() {
		d := Dispatcher{Root: http.HandlerFunc(
			func(http.ResponseWriter, *http.Request) {
				defer GinkgoRecover()
				Fail("a cancelled call reached the API")
			},
		)}
		gone, cancel := context.WithCancel(ctx)
		cancel()
		Expect(d.Do(
			gone, Caller{}, http.MethodGet, "/api/v1/movies", nil, nil, nil,
		)).To(MatchError(context.Canceled))
	})

	It("is held to what an API key of the user may do", func() {
		a := newApp()
		d := Dispatcher{Root: a.srv.Config.Handler}
		admin := Caller{User: a.user(entuser.RoleAdmin), Scope: apikey.ScopeFull}

		var refused *APIError
		Expect(errors.As(d.Do(
			ctx, admin, http.MethodGet, "/api/v1/backups", nil, nil, nil,
		), &refused)).To(BeTrue())
		Expect(refused.Status).To(Equal(http.StatusForbidden))

		read := Caller{User: admin.User, Scope: apikey.ScopeRead}
		err := d.Do(
			ctx, read, http.MethodPost, "/api/v1/movies", nil, stubInput{}, nil,
		)
		Expect(err).To(MatchError("this API key is read-only"))
		Expect(a.apiCalls()).To(BeEmpty())
	})
})
