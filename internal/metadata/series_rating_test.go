package metadata

import (
	"context"
	"net/http"
	"net/http/httptest"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

type stubTV struct{ TVProvider }

func (stubTV) GetSeries(_ context.Context, id uint32) (*TVDetails, error) {
	return &TVDetails{TVDBID: id, Title: "Demo Series"}, nil
}

var _ = Describe("WithSeriesRatings", Label("unit", "metadata"), func() {
	DescribeTable("rates a TVDB series from TMDB",
		func(status int, body string, want float32) {
			ts := httptest.NewServer(
				http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					Expect(r.URL.Path).To(Equal("/3/find/123"))
					Expect(r.URL.Query().Get("external_source")).To(Equal("tvdb_id"))
					w.WriteHeader(status)
					_, _ = w.Write([]byte(body))
				}),
			)
			DeferCleanup(ts.Close)

			d, err := WithSeriesRatings(stubTV{}, newTestTMDB(ts.URL)).
				GetSeries(context.Background(), 123)

			Expect(err).NotTo(HaveOccurred())
			Expect(d.Title).To(Equal("Demo Series"))
			Expect(d.Rating).To(Equal(want))
		},
		Entry(
			"with its vote average",
			200,
			`{"movie_results":[],"tv_results":[{"id":9,"vote_average":8.5}]}`,
			float32(8.5),
		),
		Entry("as unrated when TMDB does not list it", 200,
			`{"tv_results":[]}`, float32(0)),
		Entry("as unrated when TMDB fails", 503, `{}`, float32(0)),
	)
})
