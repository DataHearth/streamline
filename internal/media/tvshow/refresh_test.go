package tvshow

import (
	"context"
	"net/http"
	"net/http/httptest"

	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("RefreshOne on a database", Label("unit", "series"), func() {
	It("clears a stored IMDb id when TVDB only has a malformed one", func() {
		ctx := context.Background()
		mux := http.NewServeMux()
		answer := func(path, body string) {
			mux.HandleFunc(path, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(body))
			})
		}
		answer("/login", `{"data":{"token":"t"}}`)
		answer("/series/123/extended", `{"data":{"id":123,"name":"Example",`+
			`"remoteIds":[{"id":"nm7654321","sourceName":"IMDB"}]}}`)
		answer("/series/123/episodes/default/eng", `{"data":{"episodes":[]}}`)
		srv := httptest.NewServer(mux)
		// Before the suite's check for goroutines still running.
		defer srv.Close()
		configtest.Setup(map[string]any{"metadata": map[string]any{
			"tvdb_api_key": "k",
			"tvdb":         map[string]any{"base_url": srv.URL},
		}})

		client := dbtest.SetupTestDB(ctx)
		DeferCleanup(client.Close)
		events.Register(client)
		id := client.TVShow.Create().
			SetTitle("Old title").
			SetOriginalTitle("Old title").
			SetYear(2020).
			SetTvdbID(123).
			SetImdbID("nm7654321").
			SaveX(ctx).ID

		svc := stopAfterSpec(
			NewService(db.New(client), metadata.NewTVDB(), nil, nil, nil, nil),
		)
		_, err := svc.RefreshOne(ctx, id)
		Expect(err).NotTo(HaveOccurred())

		got := client.TVShow.GetX(ctx, id)
		Expect(got.Title).To(Equal("Example"))
		Expect(got.ImdbID).To(BeEmpty())
	})
})
