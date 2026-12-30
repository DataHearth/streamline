package metadata

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("ListenBrainz provider", Label("unit", "metadata"), func() {
	const (
		tagsPath       = "/1/lb-radio/tags"
		recordingsPath = "/1/metadata/recording/"
		popularityPath = "/1/popularity/release-group"
	)

	var (
		lb  *ListenBrainz
		ctx context.Context

		// answers holds the body each path answers with; asked and sent are the
		// paths called, in order, and the last body each received.
		answers map[string]string
		asked   []string
		sent    map[string]string

		// status and headers go on every answer.
		status  int
		headers map[string]string
	)

	BeforeEach(func() {
		ctx = context.Background()
		configtest.Setup(map[string]any{"metadata": map[string]any{
			"listenbrainz_token": " t0ken ",
		}})
		var err error
		lb, err = NewListenBrainz()
		Expect(err).NotTo(HaveOccurred())
		lb.interval = 0
		answers, asked, sent = map[string]string{}, nil, map[string]string{}
		status, headers = http.StatusOK, nil
		lb.client.Transport = mbRoundTripper(
			func(r *http.Request) (*http.Response, error) {
				Expect(r.URL.Host).To(Equal("api.listenbrainz.org"))
				Expect(r.Header.Get("User-Agent")).To(Equal(
					"streamline/dev (https://github.com/datahearth/streamline)",
				))
				Expect(r.Header.Get("Authorization")).To(Equal("Token t0ken"))
				asked = append(asked, r.Method+" "+r.URL.Path)
				if r.Body != nil {
					Expect(
						r.Header.Get("Content-Type"),
					).To(Equal("application/json"))
					b, err := io.ReadAll(r.Body)
					Expect(err).NotTo(HaveOccurred())
					sent[r.URL.Path] = string(b)
				} else {
					sent[r.URL.Path] = r.URL.RawQuery
				}
				body, ok := answers[r.URL.Path]
				if !ok {
					return jsonResponse(500, `{"code":500}`), nil
				}
				resp := jsonResponse(status, body)
				for k, v := range headers {
					resp.Header.Set(k, v)
				}
				return resp, nil
			},
		)
	})

	It("ranks the genre's release groups by listeners, each once", func() {
		answers[tagsPath] = `[
			{"recording_mbid":"r-1","percent":85.4,"source":"release-group","tag_count":41},
			{"recording_mbid":"r-2","percent":60,"source":"recording","tag_count":1},
			{"recording_mbid":"r-3","percent":60,"source":"artist","tag_count":1},
			{"recording_mbid":"r-4","percent":60,"source":"artist","tag_count":1},
			{"recording_mbid":"r-5","percent":60,"source":"artist","tag_count":1},
			{"recording_mbid":"r-6","percent":60,"source":"artist","tag_count":1}]`
		answers[recordingsPath] = `{
			"r-1":{"recording":{"name":"A"},"release":{"release_group_mbid":"rg-few"}},
			"r-2":{"release":{"release_group_mbid":"rg-many"}},
			"r-3":{"release":{"release_group_mbid":"rg-few"}},
			"r-4":{"release":{"name":"no group"}},
			"r-5":{"release":{"release_group_mbid":"rg-unknown"}}}`
		answers[popularityPath] = `[
			{"release_group_mbid":"rg-few","total_listen_count":18900,"total_user_count":12},
			{"release_group_mbid":"rg-unknown","total_listen_count":null,"total_user_count":null},
			{"release_group_mbid":"rg-many","total_listen_count":20,"total_user_count":1261}]`

		Expect(lb.PopularReleaseGroups(ctx, "Hip Hop")).
			To(Equal([]PopularReleaseGroup{
				{MBID: "rg-many", Listeners: 1261},
				{MBID: "rg-few", Listeners: 12},
				{MBID: "rg-unknown"},
			}))

		Expect(asked).To(Equal([]string{
			"GET " + tagsPath, "POST " + recordingsPath, "POST " + popularityPath,
		}))
		Expect(sent[tagsPath]).To(Equal(
			"count=500&operator=or&pop_begin=50&pop_end=100&tag=hip+hop",
		))
		Expect(sent[recordingsPath]).To(MatchJSON(`{
			"recording_mbids":["r-1","r-2","r-3","r-4","r-5","r-6"],"inc":"release"}`))
		Expect(sent[popularityPath]).To(MatchJSON(
			`{"release_group_mbids":["rg-few","rg-many","rg-unknown"]}`))
	})

	It("stops after one call for a tag nobody uses", func() {
		answers[tagsPath] = `[]`
		Expect(lb.PopularReleaseGroups(ctx, "nope")).To(BeEmpty())
		Expect(asked).To(HaveLen(1))
	})

	It("never asks the popularity of no release group", func() {
		answers[tagsPath] = `[{"recording_mbid":"r-1"}]`
		answers[recordingsPath] = `{}`
		Expect(lb.PopularReleaseGroups(ctx, "ambient")).To(BeEmpty())
		Expect(asked).To(HaveLen(2))
	})

	DescribeTable("is an error when a call is refused",
		func(answered ...string) {
			bodies := map[string]string{
				tagsPath:       `[{"recording_mbid":"r-1"}]`,
				recordingsPath: `{"r-1":{"release":{"release_group_mbid":"rg-1"}}}`,
			}
			for _, p := range answered {
				answers[p] = bodies[p]
			}
			_, err := lb.PopularReleaseGroups(ctx, "ambient")
			Expect(err).To(MatchError(ContainSubstring("returned 500")))
			Expect(asked).To(HaveLen(len(answered) + 1))
		},
		Entry("the tag's recordings"),
		Entry("their release groups", tagsPath),
		Entry("the popularity", tagsPath, recordingsPath),
	)

	It("names a browser check for what it is and asks no further", func() {
		answers[tagsPath] = "\n<!DOCTYPE html><title>Verifying your browser</title>"
		_, err := lb.PopularReleaseGroups(ctx, "ambient")
		Expect(err).To(MatchError(ErrListenBrainzChallenge))
		Expect(err).To(MatchError(ErrUnavailable))
		Expect(err).To(MatchError(HavePrefix("listenbrainz: /lb-radio/tags: ")))
		Expect(asked).To(HaveLen(1))
	})

	It("names the call whose answer is not JSON", func() {
		answers[tagsPath] = `oops`
		_, err := lb.PopularReleaseGroups(ctx, "ambient")
		Expect(err).To(MatchError(HavePrefix("listenbrainz: /lb-radio/tags: ")))
		Expect(err).NotTo(MatchError(ErrListenBrainzChallenge))
	})

	It("names a refused token without showing it", func() {
		answers[tagsPath], status = `{"code":401}`, http.StatusUnauthorized
		_, err := lb.PopularReleaseGroups(ctx, "ambient")
		Expect(err).To(MatchError(ErrListenBrainzUnauthorized))
		Expect(err.Error()).NotTo(ContainSubstring("t0ken"))
	})

	It("never follows a redirect, which would carry the token along", func() {
		answers[tagsPath], status = ``, http.StatusFound
		headers = map[string]string{"Location": "https://api.listenbrainz.org/other"}
		_, err := lb.PopularReleaseGroups(ctx, "ambient")
		Expect(err).To(MatchError(ContainSubstring("returned 302")))
		Expect(asked).To(HaveLen(1))
	})

	DescribeTable("leaves ListenBrainz alone for as long as it asks",
		func(code int, h map[string]string, wait time.Duration) {
			answers[tagsPath], status, headers = `[]`, code, h
			_, err := lb.PopularReleaseGroups(ctx, "ambient")
			if code == http.StatusOK {
				Expect(err).NotTo(HaveOccurred())
			} else {
				Expect(err).To(MatchError(ErrRateLimited))
			}

			ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			_, err = lb.PopularReleaseGroups(ctx, "ambient")

			var limited *RateLimitedError
			Expect(errors.As(err, &limited)).To(BeTrue())
			Expect(limited.RetryAfter).To(BeNumerically("~", wait, time.Second))
			Expect(asked).To(HaveLen(1))
		},
		Entry("a spent window", http.StatusOK, map[string]string{
			"X-RateLimit-Remaining": "0", "X-RateLimit-Reset-In": "9",
		}, 9*time.Second),
		Entry("a refusal", http.StatusTooManyRequests, map[string]string{
			"X-RateLimit-Remaining": "0", "X-RateLimit-Reset-In": "7",
		}, 7*time.Second),
		Entry("a refusal that does not say how long",
			http.StatusTooManyRequests, nil, 10*time.Second),
	)

	It("goes on while the window has calls left", func() {
		answers[tagsPath] = `[]`
		headers = map[string]string{
			"X-RateLimit-Remaining": "3", "X-RateLimit-Reset-In": "9",
		}
		for range 2 {
			Expect(lb.PopularReleaseGroups(ctx, "ambient")).To(BeEmpty())
		}
		Expect(asked).To(HaveLen(2))
	})

	It("spaces its calls, a genre's own included", func() {
		answers[tagsPath] = `[{"recording_mbid":"r-1"}]`
		answers[recordingsPath] = `{"r-1":{"release":{"release_group_mbid":"rg-1"}}}`
		answers[popularityPath] = `[{"release_group_mbid":"rg-1"}]`
		lb.interval = 40 * time.Millisecond

		started := time.Now()
		Expect(lb.PopularReleaseGroups(ctx, "ambient")).To(HaveLen(1))

		Expect(asked).To(HaveLen(3))
		Expect(time.Since(started)).To(BeNumerically(">=", 80*time.Millisecond))
	})

	It("stops waiting for its turn when the caller leaves", func() {
		answers[tagsPath] = `[]`
		lb.interval = time.Hour
		Expect(lb.PopularReleaseGroups(ctx, "ambient")).To(BeEmpty())

		ctx, cancel := context.WithCancel(ctx)
		cancel()
		_, err := lb.PopularReleaseGroups(ctx, "ambient")
		Expect(err).To(MatchError(context.Canceled))
	})
})

var _ = Describe("NewListenBrainz", Label("unit", "metadata"), func() {
	It("asks for one call a second, as ListenBrainz does", func() {
		configtest.Setup(map[string]any{"metadata": map[string]any{
			"listenbrainz_token": "t",
		}})
		lb, err := NewListenBrainz()
		Expect(err).NotTo(HaveOccurred())
		Expect(lb.interval).To(Equal(time.Second))
	})

	It("reads the token from its file", func() {
		path := filepath.Join(GinkgoT().TempDir(), "token")
		Expect(os.WriteFile(path, []byte("from-file\n"), 0o600)).To(Succeed())
		configtest.Setup(map[string]any{"metadata": map[string]any{
			"listenbrainz_token_file": path,
		}})
		lb, err := NewListenBrainz()
		Expect(err).NotTo(HaveOccurred())
		Expect(lb.token).To(Equal("from-file"))
		Expect(config.Get().Metadata.ListenBrainzToken).To(BeEmpty())
	})

	It("is refused without a token", func() {
		configtest.Setup()
		_, err := NewListenBrainz()
		Expect(err).To(MatchError(ErrListenBrainzTokenMissing))
	})
})
