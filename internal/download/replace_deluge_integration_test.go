package download

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
)

// Deluge has no mark for streamline's torrents, so the record is all that says
// one may be removed. These go through the real Deluge client.
var _ = Describe("Replacing a stalled download in Deluge",
	Label("integration", "downloads"), func() {
		var (
			stalledHash = strings.Repeat("a", 40)
			otherHash   = strings.Repeat("c", 40)
			newHash     = strings.Repeat("b", 40)

			ctx   context.Context
			ec    *ent.Client
			store db.Store
			mgr   *download
			rec   *ent.DownloadRecord

			mu     sync.Mutex
			daemon map[string]map[string]any
			calls  []string
		)

		status := func(name, state string, done int64) map[string]any {
			return map[string]any{
				"name": name, "state": state, "is_finished": state == "Seeding",
				"progress": 40.0, "total_size": 1000, "total_done": done,
				"save_path": "/downloads", "eta": 0, "download_payload_rate": 0,
			}
		}
		set := func(hash, key string, value any) {
			mu.Lock()
			defer mu.Unlock()
			daemon[hash][key] = value
		}
		str := func(raw json.RawMessage) (s string) {
			GinkgoHelper()
			Expect(json.Unmarshal(raw, &s)).To(Succeed())
			return s
		}

		BeforeEach(func() {
			ctx = context.Background()
			calls = nil
			daemon = map[string]map[string]any{
				stalledHash: status("Old", "Downloading", 400),
				otherHash:   status("Somebody's", "Downloading", 10),
			}
			srv := delugeServer(
				func(method string, p []json.RawMessage) (any, string) {
					mu.Lock()
					defer mu.Unlock()
					switch method {
					case "core.get_enabled_plugins":
						return []string{}, ""
					case "core.get_free_space":
						return int64(1 << 40), ""
					case "core.get_torrents_status":
						return daemon, ""
					case "core.get_torrent_status":
						if st := daemon[str(p[0])]; st != nil {
							return st, ""
						}
						return map[string]any{}, ""
					case "core.add_torrent_magnet":
						hash := extractBtihFromMagnet(str(p[0]))
						if daemon[hash] != nil {
							return nil, "Torrent already in session"
						}
						daemon[hash] = status("New", "Downloading", 0)
						calls = append(calls, "add "+hash[:1])
						return hash, ""
					case "core.remove_torrent":
						hash := str(p[0])
						calls = append(
							calls,
							fmt.Sprintf("remove %s files=%s", hash[:1], p[1]),
						)
						delete(daemon, hash)
						return true, ""
					}
					return nil, "unexpected " + method
				},
			)
			DeferCleanup(srv.Close)
			host, port := splitHostPort(srv.URL)
			configtest.Setup(map[string]any{
				"download_clients": []map[string]any{{
					"name": "deluge", "client_type": "deluge", "enabled": true,
					"host": host, "port": port, "auth_method": "password",
					"password": "pw",
				}},
				"download": map[string]any{
					"stall_timeout": "6h", "space_reserve_gb": 0,
				},
			})

			ec = dbtest.SetupTestDB(ctx)
			DeferCleanup(ec.Close)
			events.Register(ec)
			store = db.New(ec)
			mgr = New(store, nil).(*download)
			m := ec.Movie.Create().SetTitle("The Glass Harbour").
				SetOriginalTitle("The Glass Harbour").SetYear(2025).SetTmdbID(1).
				SaveX(ctx)
			created, err := store.CreateDownloadRecord(
				ctx,
				db.CreateDownloadRecordParams{
					Title: "Old", TorrentHash: stalledHash, MovieID: m.ID,
					DownloadClientName: "deluge", Automatic: true,
					Status: downloadrecord.StatusDownloading,
				},
			)
			Expect(err).NotTo(HaveOccurred())
			rec, err = store.FindStallableRecord(ctx, created.ID)
			Expect(err).NotTo(HaveOccurred())
			now := time.Now()
			mgr.idle.m = map[uint32]*idleState{rec.ID: {
				highest: 400, size: 1000, idle: 7 * time.Hour, running: true,
				settled: true, seenAt: now, steadySince: now.Add(-time.Hour),
			}}
		})

		due := func() int {
			GinkgoHelper()
			out, err := mgr.DueStalled(ctx)
			Expect(err).NotTo(HaveOccurred())
			return len(out)
		}
		replace := func() error {
			_, err := mgr.ReplaceStalled(ctx, rec, indexer.SearchResult{
				Title: "New", Size: 500,
				Download: "magnet:?xt=urn:btih:" + newHash + "&dn=New",
			}, false)
			return err
		}

		It("replaces the record's own torrent and touches no other", func() {
			Expect(due()).To(Equal(1))
			Expect(replace()).To(Succeed())
			Expect(calls).To(Equal([]string{"add b", "remove a files=true"}))
			Expect(daemon).To(HaveKey(otherHash))
		})

		It("leaves a torrent no automatic search picked", func() {
			ec.DownloadRecord.UpdateOneID(rec.ID).SetAutomatic(false).ExecX(ctx)
			Expect(due()).To(BeZero())
			Expect(calls).To(BeEmpty())
		})

		DescribeTable("leaves a torrent that is no longer trying to finish",
			func(state string) {
				set(stalledHash, "state", state)
				set(stalledHash, "is_finished", state == "Seeding")
				Expect(due()).To(BeZero())
				Expect(replace()).To(MatchError(ErrStillDownloading))
				Expect(daemon).To(HaveKey(stalledHash))
				Expect(daemon).NotTo(HaveKey(newHash))
				Expect(ec.DownloadRecord.GetX(ctx, rec.ID).Rejected).To(BeFalse())
			},
			Entry("finished", "Seeding"),
			Entry("paused", "Paused"),
			Entry("queued", "Queued"),
			Entry("being checked", "Checking"),
		)

		It("leaves a torrent another live record is about", func() {
			ec.DownloadRecord.Create().SetTitle("Same torrent").
				SetTorrentHash(stalledHash).SetDownloadClientName("deluge").
				SaveX(events.SuppressDownloadStatus(ctx))
			Expect(replace()).To(Succeed())
			Expect(calls).To(Equal([]string{"add b"}))
			Expect(daemon).To(HaveKey(stalledHash))
		})

		It("never takes back a torrent the daemon already held", func() {
			daemon[newHash] = status("Mine", "Seeding", 1000)
			Expect(replace()).To(MatchError(ErrTorrentAlreadyExists))
			Expect(calls).To(BeEmpty())
			Expect(daemon).To(HaveKey(newHash))
		})
	})
