package download

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/testutil/configtest"
)

// fakeSaver is a client with a disk of its own: mounts maps the client's
// folders to directories of the spec.
type fakeSaver struct {
	folder SaveFolder
	mounts map[string]string
	list   func(ctx context.Context, path string) ([]string, error)
	listed int
}

func (f *fakeSaver) SaveFolder(context.Context) (SaveFolder, error) {
	return f.folder, nil
}

func (f *fakeSaver) ListFolder(ctx context.Context, path string) ([]string, error) {
	f.listed++
	if f.list != nil {
		return f.list(ctx, path)
	}
	for from, dir := range f.mounts {
		rest, ok := strings.CutPrefix(path, from)
		if !ok {
			continue
		}
		entries, err := os.ReadDir(dir + rest)
		if err != nil {
			return nil, err
		}
		names := []string{}
		for _, e := range entries {
			if !strings.HasPrefix(e.Name(), ".") {
				names = append(names, e.Name())
			}
		}
		return names, nil
	}
	return nil, fs.ErrNotExist
}

var _ = Describe("saveFolderWarning", func() {
	var disk, downloads string

	mkdir := func(elem ...string) string {
		GinkgoHelper()
		dir := filepath.Join(append([]string{disk}, elem...)...)
		Expect(os.MkdirAll(dir, 0o755)).To(Succeed())
		return dir
	}
	setup := func(extra map[string]any) {
		cfg := map[string]any{"library.download_path": downloads}
		maps.Copy(cfg, extra)
		configtest.Setup(cfg)
	}
	mapping := func(from, to string) map[string]any {
		return map[string]any{"download.path_mappings": []map[string]any{
			{"from": from, "to": to},
		}}
	}
	// check also asserts that the marker folder never outlives the answer.
	check := func(c *fakeSaver) *SaveWarning {
		GinkgoHelper()
		before, _ := os.ReadDir(downloads)
		w := checkSaveFolder(context.Background(), c)
		after, _ := os.ReadDir(downloads)
		Expect(after).To(HaveLen(len(before)))
		return w
	}
	manual := func(path string) SaveFolder {
		return SaveFolder{
			Path: path, Default: path, Cause: SaveWarningManualManagement,
		}
	}

	BeforeEach(func() {
		disk = GinkgoT().TempDir()
		downloads = mkdir("torrents")
	})

	// Every client path below is absent from this machine unless it is built
	// from disk, so "/qbit/…" is a folder streamline cannot open.
	DescribeTable("decides from where the client saves",
		func(arrange func() *fakeSaver, want SaveWarningCode) {
			w := check(arrange())
			if want == "" {
				Expect(w).To(BeNil())
				return
			}
			Expect(w).NotTo(BeNil())
			Expect(w.Code).To(Equal(want))
			Expect(w.DownloadPath).To(Equal(downloads))
		},
		Entry("the same path on both sides", func() *fakeSaver {
			setup(nil)
			return &fakeSaver{folder: manual(downloads + "/")}
		}, SaveWarningCode("")),
		Entry("Manual, in a folder that is not shared", func() *fakeSaver {
			setup(nil)
			return &fakeSaver{
				folder: manual("/qbit/downloads"),
				mounts: map[string]string{"/qbit/downloads": mkdir("private")},
			}
		}, SaveWarningManualManagement),
		Entry("Manual, with a mapping to download_path", func() *fakeSaver {
			setup(mapping("/qbit/downloads", downloads))
			return &fakeSaver{folder: manual("/qbit/downloads")}
		}, SaveWarningCode("")),
		Entry("Manual, with a mapping to another folder streamline opens",
			func() *fakeSaver {
				setup(mapping("/qbit/downloads", mkdir("other")))
				return &fakeSaver{folder: manual("/qbit/downloads")}
			}, SaveWarningCode("")),
		Entry("Manual, in another folder both see at one path", func() *fakeSaver {
			setup(nil)
			return &fakeSaver{folder: manual(mkdir("other"))}
		}, SaveWarningCode("")),
		Entry("no category path, in a subfolder of download_path not there yet",
			func() *fakeSaver {
				setup(nil)
				return &fakeSaver{
					folder: SaveFolder{
						Path:    downloads + "/streamline",
						Default: downloads,
						Cause:   SaveWarningCategoryNoPath,
					},
					mounts: map[string]string{downloads: downloads},
				}
			}, SaveWarningCode("")),
		Entry("no category path, not there yet under a visible default folder",
			func() *fakeSaver {
				other := mkdir("other")
				setup(mapping("/qbit", other))
				return &fakeSaver{
					folder: SaveFolder{
						Path:    "/qbit/streamline",
						Default: "/qbit",
						Cause:   SaveWarningCategoryNoPath,
					},
					mounts: map[string]string{"/qbit": other},
				}
			}, SaveWarningCode("")),
		Entry("a subfolder the client has and streamline does not see",
			func() *fakeSaver {
				setup(nil)
				mkdir("private", "streamline")
				return &fakeSaver{
					folder: SaveFolder{
						Path:    downloads + "/streamline",
						Default: downloads,
						Cause:   SaveWarningCategoryNoPath,
					},
					mounts: map[string]string{
						downloads: filepath.Join(disk, "private"),
					},
				}
			}, SaveWarningCategoryNoPath),
		Entry("no category path, in a folder streamline cannot open",
			func() *fakeSaver {
				setup(nil)
				return &fakeSaver{
					folder: SaveFolder{
						Path:    "/qbit/torrents/streamline",
						Default: "/qbit/torrents",
						Cause:   SaveWarningCategoryNoPath,
					},
					// One volume under two names: the subfolder is what
					// streamline will not look in.
					mounts: map[string]string{"/qbit/torrents": downloads},
				}
			}, SaveWarningCategoryNoPath),
		Entry("a category path streamline cannot open", func() *fakeSaver {
			setup(nil)
			return &fakeSaver{
				folder: SaveFolder{
					Path:    "/qbit/films",
					Default: "/qbit",
					Cause:   SaveWarningFolderUnreachable,
				},
				mounts: map[string]string{"/qbit/films": mkdir("films")},
			}
		}, SaveWarningFolderUnreachable),
		Entry("one volume mounted at two paths, no mapping, still empty",
			func() *fakeSaver {
				setup(nil)
				return &fakeSaver{
					folder: manual("/qbit/downloads"),
					mounts: map[string]string{"/qbit/downloads": downloads},
				}
			}, SaveWarningCode("")),
		Entry("one volume at two paths, listed from before the marker",
			func() *fakeSaver {
				setup(nil)
				mkdir("torrents", "Some.Release")
				mkdir("torrents", ".uploads")
				return &fakeSaver{
					folder: manual("/qbit/downloads"),
					list: func(context.Context, string) ([]string, error) {
						return []string{"Some.Release"}, nil
					},
				}
			}, SaveWarningCode("")),
		Entry("a mapped folder outside the allowed roots", func() *fakeSaver {
			other := mkdir("other")
			cfg := mapping("/qbit/downloads", other)
			cfg["library.allowed_download_roots"] = []string{downloads}
			setup(cfg)
			return &fakeSaver{folder: manual("/qbit/downloads")}
		}, SaveWarningOutsideRoots),
		Entry("a mapped folder inside the allowed roots", func() *fakeSaver {
			cfg := mapping("/qbit/downloads", mkdir("other"))
			cfg["library.allowed_download_roots"] = []string{disk}
			setup(cfg)
			return &fakeSaver{folder: manual("/qbit/downloads")}
		}, SaveWarningCode("")),
		Entry("download_path itself through a link, outside the allowed roots",
			func() *fakeSaver {
				link := filepath.Join(disk, "link")
				Expect(os.Symlink(downloads, link)).To(Succeed())
				setup(map[string]any{
					"library.allowed_download_roots": []string{downloads},
				})
				return &fakeSaver{folder: manual(link)}
			}, SaveWarningCode("")),
		Entry("a client that cannot list folders", func() *fakeSaver {
			setup(nil)
			return &fakeSaver{
				folder: manual("/qbit/downloads"),
				list: func(context.Context, string) ([]string, error) {
					return nil, ErrNotSupported
				},
			}
		}, SaveWarningCode("")),
		Entry("a Windows client", func() *fakeSaver {
			setup(nil)
			return &fakeSaver{folder: manual("D:/Downloads")}
		}, SaveWarningManualManagement),
	)

	It("names the client's path, the mapped one and download_path", func() {
		cfg := mapping("/qbit", "/nowhere/streamline-spec")
		setup(cfg)
		Expect(check(&fakeSaver{folder: manual("/qbit/downloads")})).
			To(Equal(&SaveWarning{
				Code:         SaveWarningManualManagement,
				ClientPath:   "/qbit/downloads",
				MappedPath:   "/nowhere/streamline-spec/downloads",
				DownloadPath: downloads,
			}))
	})

	Describe("the marker folder", func() {
		var seen string
		// listing finds the marker that exists while the client is asked.
		listing := func(then func(context.Context) ([]string, error)) *fakeSaver {
			setup(nil)
			return &fakeSaver{
				folder: manual("/qbit/downloads"),
				list: func(ctx context.Context, _ string) ([]string, error) {
					found, err := filepath.Glob(
						filepath.Join(downloads, saveMarkerPattern))
					Expect(err).NotTo(HaveOccurred())
					Expect(found).To(HaveLen(1))
					seen = found[0]
					return then(ctx)
				},
			}
		}
		BeforeEach(func() { seen = "" })
		AfterEach(func() {
			Expect(seen).NotTo(BeEmpty())
			Expect(seen).NotTo(BeADirectory())
		})

		It("goes when the client fails", func() {
			Expect(check(listing(func(context.Context) ([]string, error) {
				return nil, errors.New("boom")
			}))).To(BeNil())
		})

		It("goes when the client panics", func() {
			Expect(check(listing(func(context.Context) ([]string, error) {
				panic("boom")
			}))).To(BeNil())
		})

		It("goes when the caller hangs up", func() {
			ctx, cancel := context.WithCancel(context.Background())
			c := listing(func(ctx context.Context) ([]string, error) {
				cancel()
				<-ctx.Done()
				return nil, ctx.Err()
			})
			Expect(checkSaveFolder(ctx, c)).To(BeNil())
		})

		It("goes when the client takes too long", func() {
			start := time.Now()
			Expect(check(listing(func(ctx context.Context) ([]string, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}))).To(BeNil())
			Expect(time.Since(start)).To(BeNumerically("<",
				saveCheckTimeout+saveCheckGrace))
		})
	})

	It("never creates download_path", func() {
		downloads = filepath.Join(disk, "missing")
		setup(nil)
		c := &fakeSaver{folder: manual("/qbit/downloads")}
		Expect(checkSaveFolder(context.Background(), c)).To(BeNil())
		Expect(downloads).NotTo(BeADirectory())
		Expect(c.listed).To(BeZero())
	})

	It("stays silent when download_path is read-only", func() {
		if os.Geteuid() == 0 {
			Skip("root writes to a read-only folder")
		}
		setup(nil)
		Expect(os.Chmod(downloads, 0o555)).To(Succeed())
		DeferCleanup(os.Chmod, downloads, os.FileMode(0o755))
		c := &fakeSaver{folder: manual("/qbit/downloads")}
		Expect(checkSaveFolder(context.Background(), c)).To(BeNil())
		Expect(c.listed).To(BeZero())
	})
})

var _ = Describe("QBittorrent save folder", func() {
	var (
		prefs, categories string
		mux               *http.ServeMux
		client            *QBittorrent
		logins            int
	)
	BeforeEach(func() {
		prefs, categories, logins = `{}`, `{}`, 0
		mux = http.NewServeMux()
		mux.HandleFunc("/api/v2/auth/login",
			func(w http.ResponseWriter, _ *http.Request) {
				logins++
				http.SetCookie(w, &http.Cookie{Name: "SID", Value: "s"})
			})
		mux.HandleFunc("/api/v2/app/preferences",
			func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(prefs))
			})
		mux.HandleFunc("/api/v2/torrents/categories",
			func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(categories))
			})
		srv := httptest.NewServer(mux)
		DeferCleanup(srv.Close)
		client = NewQBittorrentPassword(srv.URL, "admin", "password")
	})

	DescribeTable("SaveFolder",
		func(p, c, path string, cause SaveWarningCode) {
			prefs, categories = p, c
			got, err := client.SaveFolder(context.Background())
			Expect(err).NotTo(HaveOccurred())
			Expect(got.Path).To(Equal(path))
			Expect(got.Cause).To(Equal(cause))
		},
		Entry("Manual ignores the category",
			`{"save_path":"/dl","auto_tmm_enabled":false}`,
			`{"streamline":{"savePath":"/films"}}`,
			"/dl", SaveWarningManualManagement),
		Entry("Manual with category paths",
			`{"save_path":"/dl","use_category_paths_in_manual_mode":true}`,
			`{"streamline":{"savePath":"/films"}}`,
			"/films", SaveWarningFolderUnreachable),
		Entry("Automatic with a category path",
			`{"save_path":"/dl","auto_tmm_enabled":true}`,
			`{"streamline":{"savePath":"/films"}}`,
			"/films", SaveWarningFolderUnreachable),
		Entry("Automatic with a relative category path",
			`{"save_path":"/dl/","auto_tmm_enabled":true}`,
			`{"streamline":{"savePath":"films"}}`,
			"/dl/films", SaveWarningFolderUnreachable),
		Entry("Automatic with no category path",
			`{"save_path":"/dl","auto_tmm_enabled":true}`,
			`{"streamline":{"savePath":""}}`,
			"/dl/streamline", SaveWarningCategoryNoPath),
		Entry("Automatic before the category exists",
			`{"save_path":"/dl","auto_tmm_enabled":true}`, `{}`,
			"/dl/streamline", SaveWarningCategoryNoPath),
		Entry("Automatic on Windows",
			`{"save_path":"C:/dl","auto_tmm_enabled":true}`,
			`{"streamline":{"savePath":"D:/films"}}`,
			"D:/films", SaveWarningFolderUnreachable),
	)

	It("fails without a default save path", func() {
		_, err := client.SaveFolder(context.Background())
		Expect(err).To(MatchError(ErrBadResponse))
	})

	Describe("ListFolder", func() {
		It("returns names, not paths", func() {
			mux.HandleFunc("/api/v2/app/getDirectoryContent",
				func(w http.ResponseWriter, r *http.Request) {
					Expect(r.URL.Query().Get("dirPath")).To(Equal("/dl/a b&c"))
					_, _ = w.Write([]byte(`["/dl/a b&c/one","/dl/a b&c/two"]`))
				})
			Expect(client.ListFolder(context.Background(), "/dl/a b&c")).
				To(Equal([]string{"one", "two"}))
		})

		It("tells a missing folder from a version without the endpoint", func() {
			_, err := client.ListFolder(context.Background(), "/dl")
			Expect(err).To(MatchError(ErrNotSupported))

			mux.HandleFunc("/api/v2/app/getDirectoryContent",
				func(w http.ResponseWriter, r *http.Request) {
					if !r.URL.Query().Has("dirPath") {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					w.WriteHeader(http.StatusNotFound)
				})
			_, err = client.ListFolder(context.Background(), "/dl")
			Expect(err).To(MatchError(fs.ErrNotExist))
		})

		It("does not log in again over a folder qBittorrent may not read", func() {
			mux.HandleFunc("/api/v2/app/getDirectoryContent",
				func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusForbidden)
				})
			_, err := client.ListFolder(context.Background(), "/dl")
			Expect(err).To(MatchError(ErrUnexpectedStatus))
			Expect(logins).To(Equal(1))
		})
	})

	It("keeps a good connection a success when the extra reads fail", func() {
		configtest.Setup()
		prefs = "not json"
		host, port := splitHostPort(client.baseURL)
		w, err := New(nil, nil).Test(
			context.Background(), TestParams{
				ClientType: "qbittorrent", AuthMethod: "password",
				Host: host, Port: port, Username: "admin", Password: "password",
			})
		Expect(err).NotTo(HaveOccurred())
		Expect(w).To(BeNil())
	})
})
