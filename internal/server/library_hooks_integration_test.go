package server

import (
	"context"
	"fmt"
	"net/http"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/extension"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var _ = Describe("startExtensions", Label("integration"), func() {
	It("delivers a title added while the extensions start", func() {
		ctx := context.Background()
		cfg := configtest.Setup()
		src, err := filepath.Abs("../extension/testdata/echo/echo-full.wasm")
		Expect(err).NotTo(HaveOccurred())
		cfg.Extensions = []config.ExtensionEntry{{
			Name: "echo", Source: src, Enabled: true,
			Grants: config.ExtensionGrants{
				Mounts: []string{"/", "/inner"},
				Views:  []string{"books"},
				Services: []string{
					"serve_file", "ffmpeg", "library_scan", "music_requests",
				},
				Folders: []string{"music", "artwork", "cache"},
			},
		}}
		corePath := filepath.Join(cfg.DataDir, "core.db")
		client, err := db.Open(ctx, corePath)
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(client.Close)
		mgr := extension.NewManager(cfg.DataDir, corePath, nil, nil, nil)
		DeferCleanup(func() { Expect(mgr.Close(ctx)).To(Succeed()) })

		startExtensions(ctx, client, mgr)
		movie := client.Movie.Create().SetTitle("M").SetOriginalTitle("M").
			SetYear(2024).SetTmdbID(1).SaveX(ctx)

		// A flush sends nothing until the first Reconcile has returned, so
		// the movie is delivered however long the module took to compile.
		Eventually(func(g Gomega) {
			mgr.FlushLibraryChanges(ctx)
			resp, running, err := mgr.Call(ctx, "echo", extension.Request{
				Method: http.MethodGet, Path: "/hooked",
			})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(running).To(BeTrue())
			g.Expect(string(resp.Body)).To(Equal(
				fmt.Sprintf(`[["{\"movies\":[%d]}"]]`, movie.ID),
			))
		}).WithTimeout(30 * time.Second).WithPolling(50 * time.Millisecond).
			Should(Succeed())
	})
})
