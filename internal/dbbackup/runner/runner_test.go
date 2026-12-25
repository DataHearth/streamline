package runner_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/dbbackup"
	"github.com/datahearth/streamline/internal/dbbackup/runner"

	_ "modernc.org/sqlite"
)

var _ = Describe("Runner", Label("integration"), func() {
	var (
		ctx    context.Context
		stop   context.CancelFunc
		dbPath string
		dir    string
		keep   int
		free   func(string) (int64, bool)
		r      *runner.Runner
	)

	BeforeEach(func() {
		root := GinkgoT().TempDir()
		dbPath = filepath.Join(root, "streamline.db")
		dir = dbbackup.Dir(root)
		conn, err := sql.Open("sqlite", "file:"+dbPath)
		Expect(err).NotTo(HaveOccurred())
		_, err = conn.Exec(`
			CREATE TABLE schema_migrations (version uint64, dirty bool);
			INSERT INTO schema_migrations VALUES (3, false)`)
		Expect(err).NotTo(HaveOccurred())
		Expect(conn.Close()).To(Succeed())

		keep = 10
		free = func(string) (int64, bool) { return 1 << 40, true }
		var life context.Context
		life, stop = context.WithCancel(context.Background())
		DeferCleanup(func() {
			stop()
			Expect(dbbackup.Wait(context.Background())).To(Succeed())
		})
		ctx = context.Background()
		r = runner.New(life, runner.Config{
			DBPath:    dbPath,
			Dir:       dir,
			Keep:      func() int { return keep },
			FreeSpace: func(d string) (int64, bool) { return free(d) },
		})
	})

	ended := func() runner.Run {
		GinkgoHelper()
		Eventually(func() runner.State { return r.Current().State }, "10s", "5ms").
			ShouldNot(Equal(runner.StateRunning))
		return *r.Current()
	}
	touch := func(names ...string) {
		GinkgoHelper()
		Expect(os.MkdirAll(dir, 0o700)).To(Succeed())
		for _, n := range names {
			Expect(os.WriteFile(filepath.Join(dir, n), nil, 0o600)).To(Succeed())
		}
	}
	files := func() []string {
		GinkgoHelper()
		entries, err := os.ReadDir(dir)
		if os.IsNotExist(err) {
			return nil
		}
		Expect(err).NotTo(HaveOccurred())
		var out []string
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	// hold blocks the run before its copy until the returned func is called.
	hold := func() func() {
		gate := make(chan struct{})
		free = func(string) (int64, bool) { <-gate; return 1 << 40, true }
		return func() { close(gate) }
	}

	It("has no run to show before the first", func() {
		Expect(r.Current()).To(BeNil())
	})

	It("makes a manual backup, then deletes the oldest past the retention", func() {
		keep = 2
		touch(
			"streamline-manual-3-20261001T000000Z.db",
			"streamline-manual-3-20261002T000000Z.db",
			"streamline-scheduled-3-20260901T000000Z.db",
		)
		first, err := r.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(first.State).To(Equal(runner.StateRunning))

		run := ended()
		Expect(run.State).To(Equal(runner.StateSucceeded))
		Expect(run.StartedAt).To(Equal(first.StartedAt))
		Expect(run.Backup.Kind).To(Equal(dbbackup.KindManual))
		Expect(run.Written).To(Equal(run.Backup.Size))
		Expect(run.Removed).To(HaveLen(1))
		Expect(
			run.Removed[0].Name,
		).To(Equal("streamline-manual-3-20261001T000000Z.db"))
		Expect(files()).To(ConsistOf(
			run.Backup.Name,
			"streamline-manual-3-20261002T000000Z.db",
			"streamline-scheduled-3-20260901T000000Z.db",
		))
	})

	It("refuses a second run while one is going, then takes the next", func() {
		release := hold()
		_, err := r.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
		_, err = r.Start(ctx)
		Expect(err).To(MatchError(runner.ErrRunning))
		release()
		ended()
		free = func(string) (int64, bool) { return 0, false }
		_, err = r.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(ended().State).To(Equal(runner.StateSucceeded),
			"free space that cannot be read does not stop it")
		Expect(files()).To(HaveLen(2))
	})

	It("carries on when the request that asked for it ends", func() {
		release := hold()
		reqCtx, hangUp := context.WithCancel(ctx)
		_, err := r.Start(reqCtx)
		Expect(err).NotTo(HaveOccurred())
		hangUp()
		release()
		Expect(ended().State).To(Equal(runner.StateSucceeded))
	})

	It("runs beside the daily job and the command", func() {
		release := hold()
		_, err := r.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
		release()
		for _, kind := range []dbbackup.Kind{
			dbbackup.KindScheduled, dbbackup.KindManual,
		} {
			_, err := dbbackup.SnapshotFile(ctx, dbPath, dir, kind)
			Expect(err).NotTo(HaveOccurred())
		}
		Expect(ended().State).To(Equal(runner.StateSucceeded))
		Expect(files()).To(HaveLen(3))
	})

	It("says what it needs and writes nothing when the disk is short", func() {
		touch("streamline-manual-3-20261001T000000Z.db")
		keep = 1
		size, err := dbbackup.EstimateSize(ctx, dbPath)
		Expect(err).NotTo(HaveOccurred())
		// Room for the copy, not for the margin: the figure given has to be the
		// one compared, or this would read as enough.
		have := size + runner.SpaceMargin - 1
		free = func(string) (int64, bool) { return have, true }
		_, err = r.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
		run := ended()
		Expect(run.State).To(Equal(runner.StateFailed))
		Expect(run.Failure).To(Equal(runner.FailureNoSpace))
		Expect(run.Needed).To(Equal(size + runner.SpaceMargin))
		Expect(run.Free).To(Equal(have))
		Expect(files()).To(ConsistOf("streamline-manual-3-20261001T000000Z.db"))

		have++
		_, err = r.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(ended().State).To(Equal(runner.StateSucceeded))
	})

	It("stops with the server and leaves no file", func() {
		release := hold()
		_, err := r.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
		stop()
		release()
		run := ended()
		Expect(run.State).To(Equal(runner.StateFailed))
		Expect(run.Failure).To(Equal(runner.FailureOther))
		Expect(files()).To(BeEmpty())
		_, err = r.Start(ctx)
		Expect(err).To(MatchError(context.Canceled))
	})

	It("ends failed rather than running for ever when the work panics", func() {
		free = func(string) (int64, bool) { panic("statfs") }
		_, err := r.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(ended().Failure).To(Equal(runner.FailureOther))
	})

	It("reports a database that cannot be read", func() {
		Expect(os.Remove(dbPath)).To(Succeed())
		_, err := r.Start(ctx)
		Expect(err).NotTo(HaveOccurred())
		Expect(ended().Failure).To(Equal(runner.FailureOther))
		Expect(r.Current().StartedAt).To(BeTemporally("~", time.Now(), time.Minute))
	})
})
