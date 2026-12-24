package removal

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/mock"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/internal/db"
	"github.com/datahearth/streamline/internal/download"
	dlmocks "github.com/datahearth/streamline/internal/download/mocks"
	"github.com/datahearth/streamline/internal/library/roothealth"
	"github.com/datahearth/streamline/internal/mediaserver"
	msmocks "github.com/datahearth/streamline/internal/mediaserver/mocks"
	"github.com/datahearth/streamline/internal/testutil/configtest"
)

var nextID atomic.Uint32

// vertical is one kind of title a delete with files takes.
type vertical struct {
	name string
	root db.LibraryRoot
	// add creates a title holding a file row at path, and returns the title's
	// id and a function filing a download record under it.
	add func(ctx context.Context, c *ent.Client, path string) (
		uint32, func(*ent.DownloadRecordCreate) *ent.DownloadRecordCreate,
	)
	del func(ctx context.Context, s *db.DB, id uint32, stat db.FileStat) error
}

func addAlbum(
	ctx context.Context,
	c *ent.Client,
	path string,
) (artistID, albumID uint32) {
	mbid := strconv.FormatUint(uint64(nextID.Add(1)), 10)
	artist := c.Artist.Create().SetMbid(mbid).SetName("Artist").
		SetSortName("Artist").SaveX(ctx)
	album := c.Album.Create().SetMbid(mbid).SetTitle("Album").
		SetArtist(artist).SaveX(ctx)
	track := c.Track.Create().SetTitle("One").SetDisc(1).SetPosition(1).
		SetAlbum(album).SaveX(ctx)
	c.MediaFile.Create().SetPath(path).SetSize(1).SetTrack(track).SaveX(ctx)
	return artist.ID, album.ID
}

var verticals = []vertical{
	{
		name: "a movie", root: db.RootMovies,
		add: func(ctx context.Context, c *ent.Client, path string) (
			uint32, func(*ent.DownloadRecordCreate) *ent.DownloadRecordCreate,
		) {
			m := c.Movie.Create().SetTitle("Heat").SetOriginalTitle("Heat").
				SetYear(1995).SetTmdbID(nextID.Add(1)).SaveX(ctx)
			c.MediaFile.Create().SetPath(path).SetSize(1).SetMovie(m).SaveX(ctx)
			return m.ID, func(
				r *ent.DownloadRecordCreate,
			) *ent.DownloadRecordCreate {
				return r.SetMovieID(m.ID)
			}
		},
		del: func(
			ctx context.Context, s *db.DB, id uint32, stat db.FileStat,
		) error {
			return s.DeleteMovie(ctx, id, stat)
		},
	},
	{
		name: "a series", root: db.RootSeries,
		add: func(ctx context.Context, c *ent.Client, path string) (
			uint32, func(*ent.DownloadRecordCreate) *ent.DownloadRecordCreate,
		) {
			show := c.TVShow.Create().SetTitle("Show").SetOriginalTitle("Show").
				SetYear(2020).SetTvdbID(nextID.Add(1)).SaveX(ctx)
			season := c.Season.Create().SetNumber(1).SetTvShow(show).SaveX(ctx)
			ep := c.Episode.Create().SetNumber(1).SetTitle("Pilot").
				SetSeason(season).SaveX(ctx)
			c.MediaFile.Create().SetPath(path).SetSize(1).SetEpisode(ep).SaveX(ctx)
			return show.ID, func(
				r *ent.DownloadRecordCreate,
			) *ent.DownloadRecordCreate {
				return r.SetAnchorEpisodeID(ep.ID).AddEpisodeIDs(ep.ID)
			}
		},
		del: func(
			ctx context.Context, s *db.DB, id uint32, stat db.FileStat,
		) error {
			return s.DeleteTVShow(ctx, id, stat)
		},
	},
	{
		name: "an artist", root: db.RootMusic,
		add: func(ctx context.Context, c *ent.Client, path string) (
			uint32, func(*ent.DownloadRecordCreate) *ent.DownloadRecordCreate,
		) {
			artistID, albumID := addAlbum(ctx, c, path)
			return artistID, func(
				r *ent.DownloadRecordCreate,
			) *ent.DownloadRecordCreate {
				return r.SetAlbumID(albumID)
			}
		},
		del: func(
			ctx context.Context, s *db.DB, id uint32, stat db.FileStat,
		) error {
			_, err := s.DeleteArtist(ctx, id, stat)
			return err
		},
	},
	{
		name: "an album", root: db.RootMusic,
		add: func(ctx context.Context, c *ent.Client, path string) (
			uint32, func(*ent.DownloadRecordCreate) *ent.DownloadRecordCreate,
		) {
			_, albumID := addAlbum(ctx, c, path)
			return albumID, func(
				r *ent.DownloadRecordCreate,
			) *ent.DownloadRecordCreate {
				return r.SetAlbumID(albumID)
			}
		},
		del: func(
			ctx context.Context, s *db.DB, id uint32, stat db.FileStat,
		) error {
			return s.DeleteAlbum(ctx, id, stat)
		},
	},
	{
		name: "a book", root: db.RootEbooks,
		add: func(ctx context.Context, c *ent.Client, path string) (
			uint32, func(*ent.DownloadRecordCreate) *ent.DownloadRecordCreate,
		) {
			b := c.Book.Create().SetTitle("Elantris").SetKind("novel").
				SetHardcoverID(nextID.Add(1)).SaveX(ctx)
			c.MediaFile.Create().SetPath(path).SetSize(1).SetBook(b).
				SetBookKind(mediafile.BookKindEbook).SaveX(ctx)
			return b.ID, func(
				r *ent.DownloadRecordCreate,
			) *ent.DownloadRecordCreate {
				return r.SetBookID(b.ID).SetBookKind(downloadrecord.BookKindEbook)
			}
		},
		del: func(
			ctx context.Context, s *db.DB, id uint32, stat db.FileStat,
		) error {
			_, err := s.DeleteBook(ctx, id, stat)
			return err
		},
	},
	{
		name: "a book series", root: db.RootAudiobooks,
		add: func(ctx context.Context, c *ent.Client, path string) (
			uint32, func(*ent.DownloadRecordCreate) *ent.DownloadRecordCreate,
		) {
			s := c.BookSeries.Create().SetTitle("One Piece").SetKind("manga").
				SetHardcoverID(nextID.Add(1)).SaveX(ctx)
			b := c.Book.Create().SetTitle("Vol 1").SetKind("manga").
				SetHardcoverID(nextID.Add(1)).SetSeries(s).SaveX(ctx)
			c.MediaFile.Create().SetPath(path).SetSize(1).SetBook(b).
				SetBookKind(mediafile.BookKindAudiobook).SaveX(ctx)
			return s.ID, func(
				r *ent.DownloadRecordCreate,
			) *ent.DownloadRecordCreate {
				return r.SetBookID(b.ID).
					SetBookKind(downloadrecord.BookKindAudiobook)
			}
		},
		del: func(
			ctx context.Context, s *db.DB, id uint32, stat db.FileStat,
		) error {
			_, err := s.DeleteSeries(ctx, id, stat)
			return err
		},
	},
}

// harness is a store, a download manager over one fake client, and the five
// library roots in a temp directory.
type harness struct {
	ctx    context.Context
	client *ent.Client
	store  *db.DB
	// asked is every torrent the client was asked to remove with its data.
	asked []string
	dl    *dlmocks.MockClient
	svc   *Service
}

func newHarness(dsn string) *harness {
	GinkgoHelper()
	h := &harness{ctx: context.Background()}
	dir := GinkgoT().TempDir()
	lib := map[string]any{}
	for key, name := range map[string]string{
		"movie_path": "movies", "series_path": "series", "music_path": "music",
		"ebook_path": "ebooks", "audiobook_path": "audiobooks",
	} {
		lib[key] = filepath.Join(dir, name)
		Expect(os.Mkdir(filepath.Join(dir, name), 0o755)).To(Succeed())
	}
	configtest.Setup(map[string]any{
		"library": lib,
		"download_clients": []map[string]any{{
			"name": "embedded", "client_type": "builtin",
			"download_dir": dir, "enabled": true,
		}},
	})
	h.dl = dlmocks.NewMockClient(GinkgoT())
	h.dl.EXPECT().RemoveTorrent(mock.Anything, mock.Anything, true).
		RunAndReturn(func(_ context.Context, hash string, _ bool) error {
			h.asked = append(h.asked, hash)
			return nil
		}).Maybe()
	h.open(dsn)
	return h
}

// open opens the database and starts from nothing else, as a new process does.
func (h *harness) open(dsn string) {
	GinkgoHelper()
	client, err := db.Open(h.ctx, dsn)
	Expect(err).NotTo(HaveOccurred())
	h.client, h.store = client, db.New(client)
	DeferCleanup(func() { client.Close() })
	roothealth.Register(h.store)
	DeferCleanup(func() { roothealth.Register(nil) })
	h.svc = New(h.store, download.New(h.store, h.dl), nil)
}

func write(path, content string) {
	GinkgoHelper()
	Expect(os.MkdirAll(filepath.Dir(path), 0o755)).To(Succeed())
	Expect(os.WriteFile(path, []byte(content), 0o600)).To(Succeed())
}

// deleteTitle deletes the title with the file at path, as the services do up
// to and including the commit, and removes nothing yet.
func (h *harness) deleteTitle(v vertical, id uint32, path string) {
	GinkgoHelper()
	stat, err := Identify(h.ctx, []File{{Root: v.root, Path: path}})
	Expect(err).NotTo(HaveOccurred())
	Expect(v.del(h.ctx, h.store, id, stat)).To(Succeed())
}

func (h *harness) owed() []string {
	GinkgoHelper()
	paths, err := h.store.ListFileRemovalPaths(h.ctx)
	Expect(err).NotTo(HaveOccurred())
	return paths
}

func (h *harness) run() {
	GinkgoHelper()
	Expect(h.svc.Run(h.ctx)).To(Succeed())
}

// failRenames refuses every removal until the returned func is called.
func failRenames() (restore func()) {
	real := renameFile
	renameFile = func(string, string) error {
		return errors.New("permission denied")
	}
	restore = func() { renameFile = real }
	DeferCleanup(restore)
	return restore
}

var _ = Describe("Removal", Label("integration", "library"), func() {
	for _, v := range verticals {
		Describe("of "+v.name+" deleted with its files", func() {
			var (
				h        *harness
				root     string
				file     string
				neighbor string
				id       uint32
				under    func(*ent.DownloadRecordCreate) *ent.DownloadRecordCreate
			)

			setup := func(dsn string) {
				GinkgoHelper()
				h = newHarness(dsn)
				root = roothealth.Path(v.root)
				file = filepath.Join(root, "Gone", "title.bin")
				write(file, "payload")
				// Tracked, and of no concern to the delete.
				neighbor = filepath.Join(root, "Kept", "other.bin")
				write(neighbor, "other")
				v.add(h.ctx, h.client, neighbor)
				id, under = v.add(h.ctx, h.client, file)
			}

			record := func(
				under func(*ent.DownloadRecordCreate) *ent.DownloadRecordCreate,
				hash string,
			) {
				GinkgoHelper()
				under(h.client.DownloadRecord.Create().SetTitle(hash).
					SetTorrentHash(hash).SetDownloadClientName("embedded").
					SetStatus(downloadrecord.StatusCompleted)).SaveX(h.ctx)
			}

			It("is finished by the next process when one dies after the commit",
				func() {
					dsn := filepath.Join(GinkgoT().TempDir(), "streamline.db")
					setup(dsn)
					write(filepath.Join(root, "Gone", "title.nfo"), "sidecar")
					record(under, "own")
					h.deleteTitle(v, id, file)
					Expect(h.client.Close()).To(Succeed())
					Expect(file).To(BeAnExistingFile())

					h.open(dsn)
					h.run()

					Expect(filepath.Dir(file)).NotTo(BeADirectory())
					Expect(neighbor).To(BeAnExistingFile())
					Expect(h.asked).To(ConsistOf("own"))
					Expect(h.owed()).To(BeEmpty())
					Expect(h.store.ListTitleTorrentRemovals(h.ctx)).To(BeEmpty())
				})

			It("is tried again after a removal that failed", func() {
				setup(":memory:")
				restore := failRenames()
				h.deleteTitle(v, id, file)

				h.run()
				Expect(file).To(BeAnExistingFile())
				Expect(h.owed()).To(ConsistOf(file))

				restore()
				h.run()
				Expect(file).NotTo(BeAnExistingFile())
				Expect(h.owed()).To(BeEmpty())
			})

			// The very same file, so only the row tells it is wanted again.
			It("leaves a file a title added again tracks", func() {
				setup(":memory:")
				h.deleteTitle(v, id, file)
				v.add(h.ctx, h.client, file)

				h.run()

				Expect(file).To(BeAnExistingFile())
				Expect(h.owed()).To(BeEmpty())
			})

			It("leaves another file that took the path", func() {
				setup(":memory:")
				h.deleteTitle(v, id, file)
				Expect(os.Remove(file)).To(Succeed())
				write(file, "another")
				Expect(os.Chtimes(file, time.Time{}, time.Now().Add(time.Hour))).
					To(Succeed())

				h.run()

				Expect(os.ReadFile(file)).To(BeEquivalentTo("another"))
				Expect(h.owed()).To(BeEmpty())
			})

			It("waits for an offline root", func() {
				setup(":memory:")
				h.deleteTitle(v, id, file)
				away := root + ".unmounted"
				Expect(os.Rename(root, away)).To(Succeed())
				Expect(os.Mkdir(root, 0o755)).To(Succeed())

				h.run()
				Expect(h.owed()).To(ConsistOf(file))

				Expect(os.Remove(root)).To(Succeed())
				Expect(os.Rename(away, root)).To(Succeed())
				Expect(file).To(BeAnExistingFile())
				h.run()
				Expect(file).NotTo(BeAnExistingFile())
				Expect(h.owed()).To(BeEmpty())
			})

			It("settles a file already gone, and cleans up around it", func() {
				setup(":memory:")
				write(filepath.Join(root, "Gone", "title.nfo"), "sidecar")
				h.deleteTitle(v, id, file)
				Expect(os.Remove(file)).To(Succeed())

				h.run()

				Expect(h.owed()).To(BeEmpty())
				Expect(filepath.Dir(file)).NotTo(BeADirectory())
				Expect(neighbor).To(BeAnExistingFile())
			})

			It("spares a torrent another title's record names", func() {
				setup(":memory:")
				_, underOther := v.add(
					h.ctx, h.client, filepath.Join(root, "Kept", "third.bin"),
				)
				record(under, "own")
				record(under, "shared")
				record(underOther, "shared")
				h.deleteTitle(v, id, file)

				h.run()

				Expect(h.asked).To(ConsistOf("own"))
				Expect(h.store.ListTitleTorrentRemovals(h.ctx)).To(BeEmpty())
			})

			It("records nothing for a delete that keeps the files", func() {
				setup(":memory:")
				record(under, "own")

				Expect(v.del(h.ctx, h.store, id, nil)).To(Succeed())

				Expect(h.owed()).To(BeEmpty())
				Expect(h.store.ListTitleTorrentRemovals(h.ctx)).To(BeEmpty())
			})

			It("changes nothing when a file cannot be recorded", func() {
				setup(":memory:")
				record(under, "own")
				boom := errors.New("i/o error")

				Expect(v.del(h.ctx, h.store, id, func(
					db.LibraryRoot, string,
				) (*db.FileIdentity, bool, error) {
					return nil, false, boom
				})).To(MatchError(boom))

				Expect(h.owed()).To(BeEmpty())
				Expect(h.store.ListTitleTorrentRemovals(h.ctx)).To(BeEmpty())
				Expect(h.client.MediaFile.Query().
					Where(mediafile.PathEQ(file)).CountX(h.ctx)).To(Equal(1))
			})
		})
	}

	Describe("and what the library does meanwhile", func() {
		var (
			h    *harness
			v    vertical
			root string
			file string
			id   uint32
		)

		BeforeEach(func() {
			v = verticals[0]
			h = newHarness(":memory:")
			root = roothealth.Path(v.root)
			file = filepath.Join(root, "Heat (1995)", "Heat.mkv")
			write(file, "payload")
			id, _ = v.add(h.ctx, h.client, file)
		})

		aside := func() string {
			GinkgoHelper()
			matches, err := filepath.Glob(
				filepath.Join(filepath.Dir(file), ".streamline-*.removing"),
			)
			Expect(err).NotTo(HaveOccurred())
			if len(matches) == 0 {
				return ""
			}
			return matches[0]
		}

		// With no other file tracked, roothealth has nothing to tell an
		// unmounted volume by.
		It("waits for a root left empty by an unmounted volume", func() {
			h.deleteTitle(v, id, file)
			away := root + ".unmounted"
			Expect(os.Rename(root, away)).To(Succeed())

			h.run()
			Expect(h.owed()).To(ConsistOf(file), "no folder at all")
			Expect(os.Mkdir(root, 0o755)).To(Succeed())
			h.run()
			Expect(h.owed()).To(ConsistOf(file), "an empty mount point")

			Expect(os.Remove(root)).To(Succeed())
			Expect(os.Rename(away, root)).To(Succeed())
			h.run()
			Expect(file).NotTo(BeAnExistingFile())
			Expect(h.owed()).To(BeEmpty())
		})

		// The importer takes a file already at its destination as it is when it
		// is the one it would place, and writes its row only later.
		It("waits for an import under way, then keeps the file it took", func() {
			h.deleteTitle(v, id, file)
			again := h.client.Movie.Create().SetTitle("Heat").
				SetOriginalTitle("Heat").SetYear(1995).SetTmdbID(949).SaveX(h.ctx)
			rec := h.client.DownloadRecord.Create().SetTitle("Heat").
				SetMovie(again).SetStatus(downloadrecord.StatusImporting).
				SaveX(h.ctx)

			h.run()
			Expect(file).To(BeAnExistingFile())
			Expect(aside()).To(BeEmpty())
			Expect(h.owed()).To(ConsistOf(file))

			h.client.MediaFile.Create().SetPath(file).SetSize(7).
				SetMovie(again).SaveX(h.ctx)
			rec.Update().SetStatus(downloadrecord.StatusCompleted).SaveX(h.ctx)
			h.run()
			Expect(file).To(BeAnExistingFile())
			Expect(h.owed()).To(BeEmpty())
		})

		It("does not wait for an import that began before the delete", func() {
			other := h.client.Movie.Create().SetTitle("Up").
				SetOriginalTitle("Up").SetYear(2009).SetTmdbID(14160).SaveX(h.ctx)
			h.client.DownloadRecord.Create().SetTitle("Up").SetMovie(other).
				SetStatus(downloadrecord.StatusImporting).
				SetUpdateTime(time.Now().Add(-time.Minute)).SaveX(h.ctx)
			h.deleteTitle(v, id, file)

			h.run()

			Expect(file).NotTo(BeAnExistingFile())
		})

		It("puts the file back when it is claimed as it is set aside", func() {
			h.deleteTitle(v, id, file)
			real := renameFile
			DeferCleanup(func() { renameFile = real })
			renameFile = func(from, to string) error {
				v.add(h.ctx, h.client, file)
				return real(from, to)
			}

			h.run()

			Expect(os.ReadFile(file)).To(BeEquivalentTo("payload"))
			Expect(aside()).To(BeEmpty())
			Expect(h.owed()).To(BeEmpty())
		})

		It("deletes a file a dead process had set aside", func() {
			h.deleteTitle(v, id, file)
			row := h.client.FileRemoval.Query().OnlyX(h.ctx)
			left := asidePath(row)
			Expect(os.Rename(file, left)).To(Succeed())

			h.run()

			Expect(filepath.Dir(file)).NotTo(BeADirectory())
			Expect(h.owed()).To(BeEmpty())
		})

		It("puts back a file set aside that is not the one recorded", func() {
			h.deleteTitle(v, id, file)
			row := h.client.FileRemoval.Query().OnlyX(h.ctx)
			Expect(os.Remove(file)).To(Succeed())
			write(asidePath(row), "another file")

			h.run()

			Expect(aside()).To(BeEmpty())
			Expect(os.ReadFile(file)).To(BeEquivalentTo("another file"))
			Expect(h.owed()).To(BeEmpty())
		})

		It("deletes only the file set aside when its path was taken since", func() {
			h.deleteTitle(v, id, file)
			row := h.client.FileRemoval.Query().OnlyX(h.ctx)
			Expect(os.Rename(file, asidePath(row))).To(Succeed())
			write(file, "imported again")
			v.add(h.ctx, h.client, file)

			h.run()

			Expect(aside()).To(BeEmpty())
			Expect(os.ReadFile(file)).To(BeEquivalentTo("imported again"))
			Expect(h.owed()).To(BeEmpty())
		})

		It("keeps a file that was missing when its title was deleted", func() {
			missing := filepath.Join(root, "Up (2009)", "Up.mkv")
			other, _ := v.add(h.ctx, h.client, missing)
			h.deleteTitle(v, other, missing)
			write(missing, "back")

			h.run()

			Expect(missing).To(BeAnExistingFile())
			Expect(h.owed()).To(BeEmpty())
		})

		It("leaves a file outside its library root alone", func() {
			outside := filepath.Join(GinkgoT().TempDir(), "Up.mkv")
			write(outside, "elsewhere")
			other, _ := v.add(h.ctx, h.client, outside)

			h.deleteTitle(v, other, outside)
			h.run()

			Expect(outside).To(BeAnExistingFile())
			Expect(h.owed()).To(BeEmpty())
		})

		It("never follows a row whose path left the library roots", func() {
			h.deleteTitle(v, id, file)
			configtest.Setup(map[string]any{
				"library": map[string]any{"movie_path": GinkgoT().TempDir()},
			})

			h.run()

			Expect(file).To(BeAnExistingFile())
			Expect(h.owed()).To(ConsistOf(file))
		})

		It("keeps the sidecars of a title back in another format", func() {
			nfo := filepath.Join(filepath.Dir(file), "Heat.nfo")
			write(nfo, "sidecar")
			h.deleteTitle(v, id, file)
			mp4 := filepath.Join(filepath.Dir(file), "Heat.mp4")
			write(mp4, "again")
			v.add(h.ctx, h.client, mp4)

			h.run()

			Expect(file).NotTo(BeAnExistingFile())
			Expect(nfo).To(BeAnExistingFile())
			Expect(mp4).To(BeAnExistingFile())
		})

		It("records the path the file was renamed to since it was measured", func() {
			stat, err := Identify(h.ctx, []File{{Root: v.root, Path: file}})
			Expect(err).NotTo(HaveOccurred())
			renamed := filepath.Join(root, "Heat", "Heat 1080p.mkv")
			Expect(os.MkdirAll(filepath.Dir(renamed), 0o755)).To(Succeed())
			Expect(os.Rename(file, renamed)).To(Succeed())
			h.client.MediaFile.Update().SetPath(renamed).ExecX(h.ctx)

			Expect(v.del(h.ctx, h.store, id, stat)).To(Succeed())
			h.run()

			Expect(renamed).NotTo(BeAnExistingFile())
		})

		It("removes a file two episodes share once", func() {
			series := verticals[1]
			double := filepath.Join(roothealth.Path(series.root), "S", "E01E02.mkv")
			write(double, "both")
			show, _ := series.add(h.ctx, h.client, double)
			second := h.client.Episode.Create().SetNumber(2).SetTitle("Two").
				SetSeason(h.client.Season.Query().OnlyX(h.ctx)).SaveX(h.ctx)
			h.client.MediaFile.Create().SetPath(double).SetSize(4).
				SetEpisode(second).SaveX(h.ctx)

			h.deleteTitle(series, show, double)
			Expect(h.owed()).To(ConsistOf(double))
			h.run()

			Expect(double).NotTo(BeAnExistingFile())
		})

		It("keeps the file of an album handed to a co-artist", func() {
			song := filepath.Join(roothealth.Path(db.RootMusic), "A", "1.flac")
			write(song, "shared")
			owner, album := addAlbum(h.ctx, h.client, song)
			guest := h.client.Artist.Create().SetMbid("guest").SetName("Guest").
				SetSortName("Guest").SaveX(h.ctx)
			h.client.Album.UpdateOneID(album).AddCoArtists(guest).ExecX(h.ctx)
			stat, err := Identify(
				h.ctx, []File{{Root: db.RootMusic, Path: song}},
			)
			Expect(err).NotTo(HaveOccurred())

			Expect(h.store.DeleteArtist(h.ctx, owner, stat)).
				To(ConsistOf(album))
			h.run()

			Expect(song).To(BeAnExistingFile())
			Expect(h.owed()).To(BeEmpty())
		})

		It("tells the media servers once the file is gone", func() {
			ms := msmocks.NewMockRefresher(GinkgoT())
			gone := make(chan bool, 1)
			ms.EXPECT().RefreshAll(mock.Anything, "movie", root, []string{file}).
				RunAndReturn(func(
					context.Context, string, string, ...string,
				) error {
					_, err := os.Lstat(file)
					gone <- os.IsNotExist(err)
					return nil
				}).Once()
			h.svc.ms = mediaserver.Refresher(ms)
			h.deleteTitle(v, id, file)

			h.run()

			Eventually(gone).Should(Receive(BeTrue()))
		})

		It("runs apart from the caller that started it", func() {
			h.deleteTitle(v, id, file)
			ctx, cancel := context.WithCancel(h.ctx)
			cancel()

			h.svc.Start(ctx)
			DeferCleanup(h.svc.StopBackground)

			Eventually(h.owed).Should(BeEmpty())
			Expect(file).NotTo(BeAnExistingFile())
		})
	})
})
