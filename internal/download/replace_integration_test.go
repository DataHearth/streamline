package download

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/ent/hook"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/events"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/testutil/configtest"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
)

// swarmClient is a download client that holds torrents, and records what is
// asked of it in order.
type swarmClient struct {
	stubClient

	torrents []Torrent
	log      []string
	free     int64
	limit    error // what an add answers
	down     error // what everything answers
	noRemove error // what a removal answers
	onAdd    func()
	partial  bool // ListTorrents leaves out what is not streamline's
	old      bool // too old to keep the mark
}

func (c *swarmClient) FreeSpace(context.Context) (int64, error) {
	return c.free, c.down
}

func (c *swarmClient) find(hash string) *Torrent {
	for i := range c.torrents {
		if c.torrents[i].Hash == hash {
			return &c.torrents[i]
		}
	}
	return nil
}

func (c *swarmClient) AddTorrent(
	_ context.Context, src TorrentSource,
) (string, error) {
	if c.limit != nil {
		return "", c.limit
	}
	hash := localInfoHash(src)
	c.log = append(c.log, "add "+hash[:1])
	c.torrents = append(c.torrents, Torrent{
		Hash: hash, Name: torrentName(src), Status: StatusDownloading, Size: 1000,
	})
	if c.onAdd != nil {
		c.onAdd()
	}
	return hash, nil
}

func (c *swarmClient) GetTorrent(
	_ context.Context, hash string,
) (*Torrent, error) {
	if c.down != nil {
		return nil, c.down
	}
	if t := c.find(hash); t != nil {
		return t, nil
	}
	return nil, ErrTorrentNotFound
}

func (c *swarmClient) ListAllTorrents(context.Context) ([]Torrent, error) {
	return slices.Clone(c.torrents), c.down
}

func (c *swarmClient) ListTorrents(context.Context) ([]Torrent, error) {
	out := slices.Clone(c.torrents)
	if c.partial {
		out = slices.DeleteFunc(out, func(t Torrent) bool { return t.Foreign })
	}
	return out, c.down
}

func (c *swarmClient) IgnoresMark(context.Context) (bool, error) {
	return c.old, c.down
}

func (c *swarmClient) RemoveTorrent(
	_ context.Context, hash string, files bool,
) error {
	if c.noRemove != nil {
		return c.noRemove
	}
	c.log = append(c.log, fmt.Sprintf("remove %s files=%v", hash[:1], files))
	c.torrents = slices.DeleteFunc(c.torrents,
		func(t Torrent) bool { return t.Hash == hash })
	return nil
}

var _ = Describe("Replacing a stalled download",
	Label("integration", "downloads"), func() {
		var (
			hashA = strings.Repeat("a", 40)
			hashB = strings.Repeat("b", 40)

			ctx       context.Context
			ec        *ent.Client
			store     db.Store
			client    *swarmClient
			mgr       *download
			m         *ent.Movie
			downloads string
		)

		configure := func(clientType, stall string) {
			GinkgoHelper()
			entry := map[string]any{
				"name": "embedded", "client_type": clientType,
				"download_dir": downloads, "enabled": true,
			}
			configtest.Setup(map[string]any{
				"download_clients": []map[string]any{entry},
				"library": map[string]any{
					"download_path": downloads, "no_match_cooldown": "8h",
				},
				"download": map[string]any{
					"stall_timeout": stall, "space_reserve_gb": 0,
				},
			})
		}
		release := func(title, hash, name string) indexer.SearchResult {
			return indexer.SearchResult{
				Title: title, Size: 500, Indexer: "Indexer A",
				Download: "magnet:?xt=urn:btih:" + hash + "&dn=" + name,
			}
		}
		other := func() indexer.SearchResult { return release("New", hashB, "New") }

		// stalled files a record for m whose torrent the client holds, idle for
		// that long and watched closely enough to act on.
		stalled := func(
			idle time.Duration,
			with func(*ent.DownloadRecordCreate),
		) *ent.DownloadRecord {
			GinkgoHelper()
			q := ec.DownloadRecord.Create().
				SetTitle("Old").SetTorrentHash(hashA).
				SetDownloadClientName("embedded").
				SetStatus(downloadrecord.StatusDownloading).
				SetAutomatic(true).SetSavePath("/x")
			if with == nil {
				q.SetMovie(m)
			} else {
				with(q)
			}
			id := q.SaveX(events.SuppressDownloadStatus(ctx)).ID
			now := time.Now()
			mgr.idle.m = map[uint32]*idleState{id: {
				highest: 400, size: 1000, idle: idle, running: true, settled: true,
				seenAt: now, steadySince: now.Add(-time.Hour),
			}}
			rec, err := store.FindStallableRecord(ctx, id)
			Expect(err).NotTo(HaveOccurred())
			return rec
		}
		get := func(id uint32) *ent.DownloadRecord {
			GinkgoHelper()
			return ec.DownloadRecord.GetX(ctx, id)
		}
		// untouched is what every failed replacement must leave behind.
		untouched := func(id uint32) {
			GinkgoHelper()
			rec := get(id)
			Expect(rec.Status).NotTo(Equal(downloadrecord.StatusFailed))
			Expect(rec.Rejected).To(BeFalse())
			Expect(ec.TitleTorrentRemoval.Query().CountX(ctx)).To(BeZero())
			Expect(client.find(hashA)).NotTo(BeNil())
			Expect(client.find(hashB)).To(BeNil())
			Expect(ec.DownloadRecord.Query().
				Where(downloadrecord.TorrentHash(hashB)).CountX(ctx)).To(BeZero())
			Expect(ec.MediaEvent.Query().CountX(ctx)).To(BeZero())
		}

		BeforeEach(func() {
			ctx = context.Background()
			downloads = GinkgoT().TempDir()
			ec = dbtest.SetupTestDB(ctx)
			DeferCleanup(ec.Close)
			events.Register(ec)
			store = db.New(ec)
			client = &swarmClient{
				free: 1 << 40,
				torrents: []Torrent{{
					Hash: hashA, Name: "Old", Status: StatusDownloading,
					Size: 1000, Done: 400, Progress: .4,
				}},
			}
			mgr = New(store, client).(*download)
			configure("builtin", "6h")
			m = ec.Movie.Create().SetTitle("The Glass Harbour").
				SetOriginalTitle("The Glass Harbour").SetYear(2025).SetTmdbID(1).
				SetStatus(movie.StatusDownloading).
				SaveX(events.SuppressDownloadStatus(ctx))
			ec.MediaEvent.Delete().ExecX(ctx)
			Expect(os.WriteFile(filepath.Join(downloads, "Old"), nil, 0o600)).
				To(Succeed())
		})

		Describe("ReplaceStalled", func() {
			It("adds the new torrent before it refuses and removes the old", func() {
				rec := stalled(7*time.Hour, func(q *ent.DownloadRecordCreate) {
					q.SetMovie(m).SetReplacements(1).
						SetReplaceMode(downloadrecord.ReplaceModeUpgrades)
				})
				client.onAdd = func() {
					Expect(get(rec.ID).Status).
						To(Equal(downloadrecord.StatusDownloading))
					Expect(get(rec.ID).Rejected).To(BeFalse())
					Expect(client.find(hashA)).NotTo(BeNil())
				}

				created, err := mgr.ReplaceStalled(ctx, rec, other(), false)
				Expect(err).NotTo(HaveOccurred())

				Expect(
					client.log,
				).To(Equal([]string{"add b", "remove a files=true"}))
				now := get(created.ID)
				Expect(now.Status).To(Equal(downloadrecord.StatusDownloading))
				Expect(now.Automatic).To(BeTrue())
				Expect(now.Replacements).To(BeEquivalentTo(2))
				Expect(now.ReplaceMode).To(Equal(downloadrecord.ReplaceModeUpgrades))
				old := get(rec.ID)
				Expect(old.Status).To(Equal(downloadrecord.StatusFailed))
				Expect(old.Rejected).To(BeTrue())
				Expect(
					old.RejectedReason,
				).To(Equal(downloadrecord.RejectedReasonStalled))
				Expect(old.RejectedAt).NotTo(BeNil())
				Expect(old.ReplacedBy).To(Equal("New"))
				Expect(old.IdleSeconds).To(BeEquivalentTo(7 * 3600))
				Expect(old.SavePath).To(BeEmpty())
				Expect(old.FailureReason).To(ContainSubstring("stalled"))
				Expect(ec.Movie.GetX(ctx, m.ID).Status).
					To(Equal(movie.StatusDownloading))
				Expect(ec.TitleTorrentRemoval.Query().CountX(ctx)).To(BeZero())

				By("filing one event, not a grab beside a failure")
				evs := ec.MediaEvent.Query().AllX(ctx)
				Expect(evs).To(HaveLen(1))
				Expect(string(evs[0].Type)).To(Equal("download_replaced"))
				Expect(evs[0].Payload).To(HaveKeyWithValue("release_title", "New"))
				Expect(evs[0].Payload).To(HaveKeyWithValue("replaced_title", "Old"))
			})

			DescribeTable(
				"leaves the download alone when the client refuses the new one",
				func(refusal error, next bool) {
					rec := stalled(7*time.Hour, nil)
					client.limit = refusal
					_, err := mgr.ReplaceStalled(ctx, rec, other(), false)
					Expect(err).To(MatchError(refusal))
					Expect(TryNextRelease(err)).To(Equal(next))
					Expect(client.log).To(BeEmpty())
					untouched(rec.ID)
				},
				Entry("full, with nothing to rotate out", ErrClientFull, false),
				Entry("down", ErrUnreachable, false),
				Entry("holding the torrent already", ErrTorrentAlreadyExists, true),
				Entry("refusing its name", ErrUnsafeTorrentName, true),
			)

			It("leaves the download alone when the client stops answering", func() {
				rec := stalled(7*time.Hour, nil)
				client.down = ErrUnreachable
				_, err := mgr.ReplaceStalled(ctx, rec, other(), false)
				Expect(err).To(MatchError(ErrUnreachable))
				client.down = nil
				untouched(rec.ID)
			})

			It("leaves the download alone when there is no space", func() {
				rec := stalled(7*time.Hour, nil)
				client.free = 499
				_, err := mgr.ReplaceStalled(ctx, rec, other(), false)
				Expect(err).To(MatchError(ErrNoSpace))
				Expect(TryNextRelease(err)).To(BeFalse())
				untouched(rec.ID)
			})

			It(
				"does not wait for the room the stalled torrent will not use",
				func() {
					rec := stalled(7*time.Hour, nil)
					// 600 bytes are left of the old one: 500 fits only without them.
					client.free = 550
					_, err := mgr.ReplaceStalled(ctx, rec, other(), false)
					Expect(err).NotTo(HaveOccurred())
				},
			)

			It("takes the new torrent back when the database fails", func() {
				rec := stalled(7*time.Hour, nil)
				ec.DownloadRecord.Use(hook.On(
					hook.Reject(ent.OpUpdateOne), ent.OpUpdateOne))
				_, err := mgr.ReplaceStalled(ctx, rec, other(), false)
				Expect(err).To(HaveOccurred())
				Expect(
					client.log,
				).To(Equal([]string{"add b", "remove b files=true"}))
				untouched(rec.ID)
			})

			It(
				"retries taking the new torrent back when the client drops out",
				func() {
					rec := stalled(7*time.Hour, nil)
					client.onAdd = func() {
						client.down = ErrUnreachable
						client.noRemove = ErrUnreachable
					}
					_, err := mgr.ReplaceStalled(ctx, rec, other(), false)
					Expect(err).To(MatchError(ErrUnreachable))
					Expect(get(rec.ID).Rejected).To(BeFalse())
					Expect(client.find(hashB)).NotTo(BeNil())

					client.down, client.noRemove = nil, nil
					Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())
					Expect(
						client.log,
					).To(Equal([]string{"add b", "remove b files=true"}))
					untouched(rec.ID)
				},
			)

			It("still owes the old torrent when the process dies before removing it",
				func() {
					rec := stalled(7*time.Hour, nil)
					client.noRemove = ErrUnreachable
					_, err := mgr.ReplaceStalled(ctx, rec, other(), false)
					Expect(err).NotTo(HaveOccurred())
					Expect(client.find(hashA)).NotTo(BeNil())
					Expect(ec.TitleTorrentRemoval.Query().CountX(ctx)).To(Equal(1))

					client.noRemove = nil
					Expect(New(store, client).RemoveOwedTorrents(ctx)).To(Succeed())
					Expect(client.find(hashA)).To(BeNil())
					Expect(client.find(hashB)).NotTo(BeNil())
					Expect(ec.TitleTorrentRemoval.Query().CountX(ctx)).To(BeZero())
				})

			DescribeTable("calls it off when the download moved on meanwhile",
				func(byHand bool, change func(id uint32), want error) {
					rec := stalled(7*time.Hour, nil)
					client.onAdd = func() { change(rec.ID) }
					_, err := mgr.ReplaceStalled(ctx, rec, other(), byHand)
					Expect(err).To(MatchError(want))
					Expect(
						client.log,
					).To(Equal([]string{"add b", "remove b files=true"}))
					untouched(rec.ID)
				},
				Entry("data arrived", false, func(uint32) {
					client.find(hashA).Done++
				}, ErrStillDownloading),
				Entry("it finished", false, func(uint32) {
					client.find(hashA).Status = StatusSeeding
				}, ErrStillDownloading),
				Entry("it finished, by hand", true, func(uint32) {
					client.find(hashA).Status = StatusCompleted
				}, ErrStillDownloading),
				Entry("the monitor sent it to the importer", true, func(id uint32) {
					ec.DownloadRecord.UpdateOneID(id).
						SetStatus(downloadrecord.StatusImporting).
						ExecX(events.SuppressDownloadStatus(ctx))
				}, db.ErrNotDownloading),
				Entry("it was paused", false, func(uint32) {
					client.find(hashA).Halted = true
				}, ErrStillDownloading),
				Entry("its torrent lost the mark", false, func(uint32) {
					client.find(hashA).Foreign = true
				}, ErrNotOurs),
			)

			DescribeTable(
				"adds nothing when the download moved on during the search",
				func(change func(id uint32)) {
					rec := stalled(7*time.Hour, nil)
					due, err := mgr.DueStalled(ctx)
					Expect(err).NotTo(HaveOccurred())
					Expect(due).To(HaveLen(1))

					change(rec.ID)
					_, err = mgr.ReplaceStalled(ctx, due[0].Record, other(), false)
					Expect(err).To(MatchError(ErrStillDownloading))
					Expect(client.log).To(BeEmpty())
					untouched(rec.ID)
				},
				Entry("data arrived", func(uint32) {
					client.find(hashA).Done++
				}),
				Entry("data arrived, and the monitor saw it first", func(id uint32) {
					client.find(hashA).Done++
					rec := get(id)
					mgr.idle.observe(rec, client.find(hashA), false, time.Now())
				}),
				Entry("it was paused", func(uint32) {
					client.find(hashA).Halted = true
				}),
				Entry("it finished", func(uint32) {
					client.find(hashA).Status = StatusSeeding
				}),
				Entry("it was paused and resumed", func(id uint32) {
					t := *client.find(hashA)
					t.Halted = true
					mgr.idle.observe(get(id), &t, false, time.Now())
				}),
				Entry("the setting was turned off", func(uint32) {
					configure("builtin", "off")
				}),
			)

			Describe("with another download of the title", func() {
				grabOther := func(uint32) {
					ec.DownloadRecord.Create().SetTitle("Third").SetMovie(m).
						SetTorrentHash(strings.Repeat("c", 40)).
						SaveX(events.SuppressDownloadStatus(ctx))
				}

				It("calls it off", func() {
					rec := stalled(7*time.Hour, nil)
					client.onAdd = func() { grabOther(rec.ID) }
					_, err := mgr.ReplaceStalled(ctx, rec, other(), false)
					Expect(err).To(MatchError(db.ErrTitleCovered))
					untouched(rec.ID)
				})

				It("goes on when a person asked", func() {
					rec := stalled(7*time.Hour, nil)
					client.onAdd = func() { grabOther(rec.ID) }
					created, err := mgr.ReplaceStalled(ctx, rec, other(), true)
					Expect(err).NotTo(HaveOccurred())
					Expect(created.Replacements).To(BeZero())
				})
			})

			It("goes on through a trickle of data when a person asked", func() {
				rec := stalled(time.Minute, func(q *ent.DownloadRecordCreate) {
					q.SetMovie(m).SetAutomatic(false).SetReplacements(3)
				})
				client.onAdd = func() { client.find(hashA).Done++ }
				created, err := mgr.ReplaceStalled(ctx, rec, other(), true)
				Expect(err).NotTo(HaveOccurred())
				Expect(created.Automatic).To(BeTrue())
				Expect(created.Replacements).To(BeZero())

				By("not calling it stalled in the history")
				old := get(rec.ID)
				Expect(old.Status).To(Equal(downloadrecord.StatusFailed))
				Expect(old.Rejected).To(BeTrue())
				Expect(
					old.RejectedReason,
				).To(Equal(downloadrecord.RejectedReasonByHand))
				Expect(old.FailureReason).To(Equal("replaced by hand"))
				Expect(old.ReplacedBy).To(Equal("New"))
				Expect(old.IdleSeconds).To(BeZero())
			})

			DescribeTable("never adds a release that could cost another its files",
				func(prepare func(), r func() indexer.SearchResult) {
					rec := stalled(7*time.Hour, nil)
					prepare()
					_, err := mgr.ReplaceStalled(ctx, rec, r(), false)
					Expect(TryNextRelease(err)).To(BeTrue(), "%v", err)
					Expect(client.log).To(BeEmpty())
					Expect(get(rec.ID).Rejected).To(BeFalse())
				},
				Entry(
					"the same torrent",
					func() {},
					func() indexer.SearchResult { return release("New", hashA, "New") },
				),
				Entry(
					"one named like the stalled one",
					func() {},
					func() indexer.SearchResult { return release("New", hashB, "Old") },
				),
				Entry("one named like another torrent of the client", func() {
					client.torrents = append(client.torrents, Torrent{
						Hash: strings.Repeat(
							"c",
							40,
						),
						Name:   "New",
						Status: StatusSeeding,
					})
				}, other),
				Entry("one the client holds already", func() {
					client.torrents = append(client.torrents,
						Torrent{Hash: hashB, Name: "Else", Status: StatusSeeding})
				}, other),
				Entry("one another record is about", func() {
					ec.DownloadRecord.Create().SetTitle("x").SetTorrentHash(hashB).
						SetStatus(downloadrecord.StatusCompleted).SaveX(ctx)
				}, other),
				Entry("one whose hash is not known", func() {},
					func() indexer.SearchResult {
						return release("New", "nothash", "New")
					}),
			)

			Describe("a torrent without streamline's mark", func() {
				BeforeEach(func() { client.torrents[0].Foreign = true })

				It("is not replaced on its own", func() {
					rec := stalled(7*time.Hour, nil)
					_, err := mgr.ReplaceStalled(ctx, rec, other(), false)
					Expect(err).To(MatchError(ErrNotOurs))
					Expect(client.log).To(BeEmpty())
					untouched(rec.ID)
				})

				It("is replaced, and removed, when a person asks", func() {
					rec := stalled(7*time.Hour, nil)
					Expect(mgr.CheckStalled(ctx, rec)).To(Succeed())
					_, err := mgr.ReplaceStalled(ctx, rec, other(), true)
					Expect(err).NotTo(HaveOccurred())
					Expect(client.log).
						To(Equal([]string{"add b", "remove a files=true"}))
				})
			})

			It("refuses a release named like a torrent that is not streamline's",
				func() {
					rec := stalled(7*time.Hour, nil)
					client.torrents = append(client.torrents, Torrent{
						Hash: strings.Repeat("c", 40), Name: "New", Foreign: true,
					})
					client.partial = true
					_, err := mgr.ReplaceStalled(ctx, rec, other(), true)
					Expect(err).To(MatchError(errSameName))
					Expect(client.log).To(BeEmpty())
				})
		})

		Describe("the owed removal", func() {
			owe := func() {
				ec.TitleTorrentRemoval.Create().SetClient("embedded").
					SetHash(hashA).SetStalled(true).ExecX(ctx)
				ec.DownloadRecord.Create().SetTitle("Old").SetTorrentHash(hashA).
					SetMovie(m).SetStatus(downloadrecord.StatusFailed).
					SetRejected(true).SaveX(events.SuppressDownloadStatus(ctx))
			}

			It("goes ahead though the title still names the torrent", func() {
				owe()
				Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())
				Expect(client.log).To(Equal([]string{"remove a files=true"}))
			})

			DescribeTable("spares the torrent of a record that needs it",
				func(status downloadrecord.Status) {
					owe()
					ec.DownloadRecord.Create().SetTitle("Shared").
						SetTorrentHash(hashA).SetStatus(status).
						SaveX(events.SuppressDownloadStatus(ctx))
					Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())
					Expect(client.log).To(BeEmpty())
					Expect(ec.TitleTorrentRemoval.Query().CountX(ctx)).To(BeZero())
				},
				Entry("downloading", downloadrecord.StatusDownloading),
				Entry("importing", downloadrecord.StatusImporting),
				Entry("held", downloadrecord.StatusHeld),
				Entry("pending", downloadrecord.StatusPending),
				Entry("imported", downloadrecord.StatusCompleted),
				Entry("failed, to be retried", downloadrecord.StatusFailed),
			)

			It("leaves a torrent no longer marked as streamline's", func() {
				owe()
				client.torrents[0].Foreign = true
				Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())
				Expect(client.log).To(BeEmpty())
				Expect(ec.TitleTorrentRemoval.Query().CountX(ctx)).To(BeZero())
			})

			It("removes it all the same when a person asked", func() {
				owe()
				ec.TitleTorrentRemoval.Update().SetByHand(true).ExecX(ctx)
				client.torrents[0].Foreign = true
				Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())
				Expect(client.log).To(Equal([]string{"remove a files=true"}))
			})

			It("keeps a torrent that finished before it could be removed", func() {
				owe()
				client.torrents[0].Status = StatusSeeding
				Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())
				Expect(client.log).To(BeEmpty())
				Expect(ec.TitleTorrentRemoval.Query().CountX(ctx)).To(BeZero())
			})

			It("keeps the files another torrent of the same name uses", func() {
				owe()
				client.torrents = append(client.torrents,
					Torrent{Hash: hashB, Name: "Old"})
				Expect(mgr.RemoveOwedTorrents(ctx)).To(Succeed())
				Expect(client.log).To(Equal([]string{"remove a files=false"}))
			})
		})

		Describe("RefuseStalled", func() {
			It(
				"gives an upgraded movie back its status and searches nothing",
				func() {
					ec.MediaFile.Create().SetMovie(m).SetPath("/m.mkv").SetSize(1).
						SaveX(ctx)
					rec := stalled(7*time.Hour, nil)
					due, err := mgr.DueStalled(ctx)
					Expect(err).NotTo(HaveOccurred())
					Expect(due).To(HaveLen(1))
					Expect(due[0].Upgrade).To(BeTrue())

					Expect(mgr.RefuseStalled(ctx, rec)).To(Succeed())

					old := get(rec.ID)
					Expect(
						old.RejectedReason,
					).To(Equal(downloadrecord.RejectedReasonStalled))
					Expect(old.ReplacedBy).To(BeEmpty())
					Expect(old.IdleSeconds).To(BeEquivalentTo(7 * 3600))
					Expect(ec.Movie.GetX(ctx, m.ID).Status).
						To(Equal(movie.StatusAvailable))
					Expect(client.log).To(Equal([]string{"remove a files=true"}))
				},
			)

			DescribeTable("refuses nothing once the upgrade came back to life",
				func(change func(), want error) {
					ec.MediaFile.Create().SetMovie(m).SetPath("/m.mkv").SetSize(1).
						SaveX(ctx)
					rec := stalled(7*time.Hour, nil)
					due, err := mgr.DueStalled(ctx)
					Expect(err).NotTo(HaveOccurred())
					Expect(due).To(HaveLen(1))

					change()
					Expect(
						mgr.RefuseStalled(ctx, due[0].Record),
					).To(MatchError(want))
					Expect(client.log).To(BeEmpty())
					Expect(get(rec.ID).Status).
						To(Equal(downloadrecord.StatusDownloading))
					Expect(get(rec.ID).Rejected).To(BeFalse())
					Expect(ec.TitleTorrentRemoval.Query().CountX(ctx)).To(BeZero())
					Expect(ec.Movie.GetX(ctx, m.ID).Status).
						To(Equal(movie.StatusDownloading))
				},
				Entry("resumed", func() {
					client.find(hashA).Done++
				}, ErrStillDownloading),
				Entry("finished", func() {
					client.find(hashA).Status = StatusSeeding
				}, ErrStillDownloading),
				Entry("paused", func() {
					client.find(hashA).Halted = true
				}, ErrStillDownloading),
				Entry("no longer marked as streamline's", func() {
					client.find(hashA).Foreign = true
				}, ErrNotOurs),
				Entry("gone from its client", func() {
					client.torrents = nil
				}, ErrTorrentNotFound),
			)

			It("leaves a record that moved on", func() {
				rec := stalled(7*time.Hour, nil)
				ec.DownloadRecord.UpdateOneID(rec.ID).
					SetStatus(downloadrecord.StatusImporting).
					ExecX(events.SuppressDownloadStatus(ctx))
				Expect(mgr.RefuseStalled(ctx, rec)).
					To(MatchError(db.ErrNotDownloading))
				Expect(client.log).To(BeEmpty())
				Expect(ec.TitleTorrentRemoval.Query().CountX(ctx)).To(BeZero())
			})

			It("gives an upgraded album back its status", func() {
				artist := ec.Artist.Create().SetName("Velvet Cartographers").
					SetSortName("Velvet Cartographers").SetMbid("m1").SaveX(ctx)
				a := ec.Album.Create().SetTitle("Low Rooms").SetMbid("m2").
					SetArtist(artist).SetStatus(album.StatusDownloading).SaveX(ctx)
				t := ec.Track.Create().SetTitle("One").SetAlbum(a).SetPosition(1).
					SetMbid("m3").SaveX(ctx)
				ec.MediaFile.Create().SetTrack(t).SetPath("/1.flac").SetSize(1).
					SaveX(ctx)
				rec := stalled(7*time.Hour, func(q *ent.DownloadRecordCreate) {
					q.SetAlbum(a)
				})
				holds, err := store.RecordTitleHoldsFile(ctx, rec)
				Expect(err).NotTo(HaveOccurred())
				Expect(holds).To(BeTrue())
				Expect(mgr.RefuseStalled(ctx, rec)).To(Succeed())
				Expect(ec.Album.GetX(ctx, a.ID).Status).
					To(Equal(album.StatusAvailable))
			})
		})

		Describe("a season pack", func() {
			It("keeps its episodes, and is an upgrade only once all have files",
				func() {
					show := ec.TVShow.Create().SetTitle("Northlight Station").
						SetOriginalTitle("Northlight Station").SetYear(2024).
						SetTvdbID(9).SaveX(ctx)
					se := ec.Season.Create().SetNumber(2).SetTvShow(show).SaveX(ctx)
					eps := make([]*ent.Episode, 0, 2)
					for n := range uint16(2) {
						eps = append(eps, ec.Episode.Create().SetNumber(n+1).
							SetTitle("e").SetSeason(se).
							SetStatus(episode.StatusDownloading).SaveX(ctx))
					}
					ec.MediaFile.Create().SetEpisode(eps[0]).SetPath("/e1.mkv").
						SetSize(1).SaveX(ctx)
					rec := stalled(7*time.Hour, func(q *ent.DownloadRecordCreate) {
						q.SetAnchorEpisode(eps[0]).AddEpisodes(eps...).
							SetScope(downloadrecord.ScopeSeason)
					})
					holds, err := store.RecordTitleHoldsFile(ctx, rec)
					Expect(err).NotTo(HaveOccurred())
					Expect(holds).To(BeFalse())

					created, err := mgr.ReplaceStalled(ctx, rec, other(), false)
					Expect(err).NotTo(HaveOccurred())
					Expect(created.Scope).To(Equal(downloadrecord.ScopeSeason))
					Expect(created.QueryEpisodes().CountX(ctx)).To(Equal(2))
					Expect(ec.Episode.GetX(ctx, eps[1].ID).Status).
						To(Equal(episode.StatusDownloading))

					ec.MediaFile.Create().SetEpisode(eps[1]).SetPath("/e2.mkv").
						SetSize(1).SaveX(ctx)
					holds, err = store.RecordTitleHoldsFile(ctx, rec)
					Expect(err).NotTo(HaveOccurred())
					Expect(holds).To(BeTrue())
				})
		})

		Describe("DueStalled", func() {
			due := func() int {
				GinkgoHelper()
				out, err := mgr.DueStalled(ctx)
				Expect(err).NotTo(HaveOccurred())
				return len(out)
			}

			It("lists a download whose time is up", func() {
				stalled(6*time.Hour, nil)
				Expect(due()).To(Equal(1))
			})

			DescribeTable(
				"leaves out",
				func(idle time.Duration, with func(*ent.DownloadRecordCreate), then func(id uint32)) {
					rec := stalled(idle, func(q *ent.DownloadRecordCreate) {
						q.SetMovie(m)
						if with != nil {
							with(q)
						}
					})
					if then != nil {
						then(rec.ID)
					}
					Expect(due()).To(BeZero())
				},
				Entry("one whose time is not up", 6*time.Hour-time.Second, nil, nil),
				Entry(
					"one a person picked",
					7*time.Hour,
					func(q *ent.DownloadRecordCreate) { q.SetAutomatic(false) },
					nil,
				),
				Entry("one that follows three stalled ones", 7*time.Hour,
					func(q *ent.DownloadRecordCreate) { q.SetReplacements(3) }, nil),
				Entry("one searched for less than the cooldown ago", 9*time.Hour,
					func(q *ent.DownloadRecordCreate) {
						q.SetReplaceSearchedAt(time.Now().Add(-7 * time.Hour))
					}, nil),
				Entry("one watched for less than half an hour", 7*time.Hour, nil,
					func(id uint32) {
						mgr.idle.m[id].steadySince = time.Now().
							Add(-29 * time.Minute)
					}),
				Entry("one not seen lately", 7*time.Hour, nil, func(id uint32) {
					mgr.idle.m[id].seenAt = time.Now().Add(-3 * time.Minute)
				}),
				Entry("one not seen since the start", 7*time.Hour, nil,
					func(uint32) { mgr.idle.m = nil }),
				Entry("one halted since", 7*time.Hour, nil, func(uint32) {
					client.find(hashA).Halted = true
				}),
				Entry("one that finished", 7*time.Hour, nil, func(uint32) {
					client.find(hashA).Status = StatusSeeding
				}),
				Entry("one the client no longer has", 7*time.Hour, nil,
					func(uint32) { client.torrents = nil }),
				Entry("one no longer marked as streamline's", 7*time.Hour, nil,
					func(uint32) { client.find(hashA).Foreign = true }),
				Entry("one of a client that does not answer", 7*time.Hour, nil,
					func(uint32) { client.down = errors.New("down") }),
				Entry("everything once the setting is off", 7*time.Hour, nil,
					func(uint32) { configure("builtin", "off") }),
			)

			It("lists it again once the cooldown is over", func() {
				stalled(20*time.Hour, func(q *ent.DownloadRecordCreate) {
					q.SetMovie(m).
						SetReplaceSearchedAt(time.Now().Add(-9 * time.Hour))
				})
				Expect(due()).To(Equal(1))
			})

			It("does not hold a search from an earlier stall against it", func() {
				stalled(6*time.Hour, func(q *ent.DownloadRecordCreate) {
					q.SetMovie(m).
						SetReplaceSearchedAt(time.Now().Add(-7 * time.Hour))
				})
				Expect(due()).To(Equal(1))
			})

			DescribeTable(
				"starts the clock again when no release would do better",
				func(change func()) {
					rec := stalled(7*time.Hour, nil)
					change()
					Expect(due()).To(BeZero())
					Expect(mgr.idle.get(rec)).To(BeZero())
					Expect(get(rec.ID).Rejected).To(BeFalse())
				},
				Entry(
					"the rest does not fit on the disk",
					func() { client.free = 599 },
				),
				Entry("its partial files are gone", func() {
					Expect(os.Remove(filepath.Join(downloads, "Old"))).To(Succeed())
				}),
			)

			Describe("while a replacement has received nothing", func() {
				var unproven uint32

				BeforeEach(func() {
					stalled(7*time.Hour, nil)
					unproven = ec.DownloadRecord.Create().SetTitle("Second").
						SetMovie(m).SetTorrentHash(hashB).SetAutomatic(true).
						SetReplacements(1).SetDownloadClientName("embedded").
						SetCreateTime(time.Now().Add(-time.Hour)).
						SaveX(events.SuppressDownloadStatus(ctx)).ID
				})

				It("replaces no other download of that client", func() {
					Expect(due()).To(BeZero())
				})

				It("goes on once the replacement received data", func() {
					mgr.idle.m[unproven] = &idleState{highest: 1}
					Expect(due()).To(Equal(1))
				})

				It("goes on once another download shows the client works", func() {
					third := ec.DownloadRecord.Create().SetTitle("Third").
						SetMovie(m).SetTorrentHash(strings.Repeat("c", 40)).
						SetDownloadClientName("embedded").
						SaveX(events.SuppressDownloadStatus(ctx))
					mgr.idle.observe(third, &Torrent{Size: 9, Done: 1}, false,
						time.Now())
					// The proof outlives the download that gave it.
					mgr.idle.forget(third.ID)
					Expect(due()).To(Equal(1))
				})

				DescribeTable("takes a finished download as proof",
					func(age time.Duration, indexer string, want int) {
						ec.DownloadRecord.Create().SetTitle("Third").SetMovie(m).
							SetTorrentHash(strings.Repeat("c", 40)).
							SetDownloadClientName("embedded").
							SetIndexerName(indexer).
							SetStatus(downloadrecord.StatusCompleted).
							SetCreateTime(time.Now().Add(-age)).
							SaveX(events.SuppressDownloadStatus(ctx))
						Expect(due()).To(Equal(want))
					},
					Entry("grabbed since", time.Minute, "Indexer A", 1),
					Entry("not one grabbed before", 2*time.Hour, "Indexer A", 0),
					Entry("nor an adopted one", time.Minute, "", 0),
				)

				It("still holds when the replacement is the last allowed", func() {
					ec.DownloadRecord.UpdateOneID(unproven).SetReplacements(3).
						ExecX(ctx)
					Expect(due()).To(BeZero())
				})

				It("is over once a person replaced or cancelled it", func() {
					ec.DownloadRecord.DeleteOneID(unproven).ExecX(ctx)
					Expect(due()).To(Equal(1))
				})
			})
		})

		DescribeTable(
			"what the queue says will happen",
			func(with func(*ent.DownloadRecordCreate), want NextStep, in time.Duration) {
				rec := stalled(5*time.Hour, func(q *ent.DownloadRecordCreate) {
					q.SetMovie(m)
					if with != nil {
						with(q)
					}
				})
				snap, err := mgr.Queue(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(snap.Items).To(HaveLen(1))
				e := snap.Items[0]
				Expect(e.RecordID).To(Equal(rec.ID))
				Expect(e.Status).To(Equal("stalled"))
				Expect(e.Replaceable).To(BeTrue())
				Expect(e.NextStep).To(Equal(want))
				if in == 0 {
					Expect(e.NextStepAt).To(BeZero())
					return
				}
				Expect(e.NextStepAt).
					To(BeTemporally("~", time.Now().Add(in), time.Minute))
			},
			Entry("replaced", nil, NextReplace, time.Hour),
			Entry("refused, the movie having its file",
				func(q *ent.DownloadRecordCreate) {
					ec.MediaFile.Create().SetMovie(m).SetPath("/m.mkv").SetSize(1).
						SetSource(mediafile.SourceAuto).SaveX(ctx)
				}, NextRefuse, time.Hour),
			Entry("searched again",
				func(q *ent.DownloadRecordCreate) {
					q.SetReplaceSearchedAt(time.Now().Add(-time.Hour))
				}, NextSearch, 7*time.Hour),
			Entry("nothing, a person picked it",
				func(q *ent.DownloadRecordCreate) { q.SetAutomatic(false) },
				NextNothing, time.Duration(0)),
			Entry("nothing, the third in a row",
				func(q *ent.DownloadRecordCreate) { q.SetReplacements(3) },
				NextLimit, time.Duration(0)),
		)

		DescribeTable("says so when the mark is what keeps it from being replaced",
			func(automatic, old bool, want NextStep) {
				stalled(5*time.Hour, func(q *ent.DownloadRecordCreate) {
					q.SetMovie(m).SetAutomatic(automatic)
				})
				client.torrents[0].Foreign = true
				client.old = old
				snap, err := mgr.Queue(ctx)
				Expect(err).NotTo(HaveOccurred())
				Expect(snap.Items[0].NextStep).To(Equal(want))
				Expect(snap.Items[0].NextStepAt).To(BeZero())
				Expect(snap.Items[0].Replaceable).To(BeTrue())
			},
			Entry("taken off", true, false, NextUnmarked),
			Entry("never kept, by an old client", true, true, NextOldClient),
			Entry("on a release a person picked", false, false, NextNothing),
		)

		Describe("what the queue says of a download others hold back", func() {
			entry := func(id uint32) QueueEntry {
				GinkgoHelper()
				snap, err := mgr.Queue(ctx)
				Expect(err).NotTo(HaveOccurred())
				i := slices.IndexFunc(snap.Items,
					func(e QueueEntry) bool { return e.RecordID == id })
				Expect(i).NotTo(Equal(-1))
				Expect(snap.Items[i].NextStepAt).To(BeZero())
				return snap.Items[i]
			}
			second := func(of *ent.Movie, replacements uint8) {
				ec.DownloadRecord.Create().SetTitle("Second").SetMovie(of).
					SetTorrentHash(hashB).SetAutomatic(true).
					SetReplacements(replacements).
					SetDownloadClientName("embedded").
					SaveX(events.SuppressDownloadStatus(ctx))
			}

			It("names the replacement that received nothing either", func() {
				rec := stalled(5*time.Hour, nil)
				second(ec.Movie.Create().SetTitle("Paper Comets").
					SetOriginalTitle("Paper Comets").SetYear(2023).SetTmdbID(2).
					SaveX(ctx), 3)
				e := entry(rec.ID)
				Expect(e.NextStep).To(Equal(NextHold))
				Expect(e.NextStepRelease).To(Equal("Second"))
			})

			It("says that another download of the title is in progress", func() {
				rec := stalled(5*time.Hour, nil)
				second(m, 0)
				e := entry(rec.ID)
				Expect(e.NextStep).To(Equal(NextOther))
				Expect(e.NextStepRelease).To(BeEmpty())
			})
		})

		It("announces no time before it may act", func() {
			rec := stalled(7*time.Hour, nil)
			mgr.idle.m[rec.ID].steadySince = time.Now().Add(-10 * time.Minute)
			_, at := mgr.nextStep(ctx, rec, 7*time.Hour, "", nil, time.Now())
			Expect(at).To(BeTemporally(
				"~", time.Now().Add(20*time.Minute), time.Second))
		})

		It("does not let the monitor revive a refused record", func() {
			rec := stalled(7*time.Hour, nil)
			_, err := mgr.ReplaceStalled(ctx, rec, other(), false)
			Expect(err).NotTo(HaveOccurred())
			Expect(store.UpdateDownloadRecordStatus(
				ctx, rec.ID, downloadrecord.StatusImporting,
			)).NotTo(Succeed())
			Expect(get(rec.ID).Status).To(Equal(downloadrecord.StatusFailed))
		})
	})
