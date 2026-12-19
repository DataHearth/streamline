package restapi

import (
	"context"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/scheduledjob"
	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/scheduler"
	"github.com/datahearth/streamline/internal/testutil/dbtest"
)

var _ = Describe("buildSchedule", Label("unit", "restapi"), func() {
	finished := time.Date(2026, 3, 1, 10, 0, 0, 0, time.UTC)
	row := &ent.ScheduledJob{
		LastStatus:     scheduledjob.LastStatusSuccess,
		LastFinishedAt: &finished,
	}

	It("gives a scheduled job its next run", func() {
		out := buildSchedule(
			scheduler.JobInfo{Name: "feed", Interval: time.Hour}, row,
		)
		Expect(out.Once).To(BeFalse())
		Expect(out.NextRunAt).NotTo(BeNil())
		Expect(*out.NextRunAt).To(Equal(finished.Add(time.Hour)))
	})

	It("gives a once job no next run", func() {
		out := buildSchedule(
			scheduler.JobInfo{Name: "20260301-repair", Once: true}, row,
		)
		Expect(out.Once).To(BeTrue())
		Expect(out.Interval).To(Equal("0s"))
		Expect(out.NextRunAt).To(BeNil())
	})
})

var _ = Describe(
	"Schedule handlers on a once job",
	Label("unit", "restapi"),
	func() {
		var (
			srv     *Server
			sched   *scheduler.Scheduler
			release chan struct{}
			ctx     context.Context
		)

		BeforeEach(func() {
			ctx = auth.ContextWithClaims(context.Background(), &auth.Claims{
				UserID: 1,
				Email:  "admin@test.com",
				Role:   "admin",
				JTI:    "admin-jti",
			})
			release = make(chan struct{})
			sched = scheduler.New()
			sched.Register("20260301-repair", 0, func(context.Context) error {
				<-release
				return nil
			}, scheduler.WithOnce())
			sched.Register(
				"feed",
				time.Hour,
				func(context.Context) error { return nil },
			)
			srv = &Server{scheduler: sched}
		})

		// start runs the scheduler until the spec ends. The once job holds until
		// release is closed.
		start := func() {
			GinkgoHelper()
			runCtx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { sched.Start(runCtx); close(done) }()
			DeferCleanup(func() {
				select {
				case <-release:
				default:
					close(release)
				}
				cancel()
				<-done
			})
			Eventually(func() bool {
				info, err := sched.Get("20260301-repair")
				Expect(err).NotTo(HaveOccurred())
				return info.Running
			}).WithTimeout(time.Second).Should(BeTrue())
		}

		It("403s PATCH before reading the interval", func() {
			resp, err := srv.UpdateSchedule(ctx, UpdateScheduleRequestObject{
				Name: "20260301-repair",
				Body: &UpdateScheduleJSONRequestBody{Interval: "nonsense"},
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp).To(BeAssignableToTypeOf(UpdateSchedule403JSONResponse{}))

			resp, err = srv.UpdateSchedule(ctx, UpdateScheduleRequestObject{
				Name: "20260301-repair",
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resp).To(BeAssignableToTypeOf(UpdateSchedule403JSONResponse{}))
		})

		It("403s pause and resume", func() {
			pause, err := srv.PauseSchedule(ctx, PauseScheduleRequestObject{
				Name: "20260301-repair",
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(pause).To(BeAssignableToTypeOf(PauseSchedule403JSONResponse{}))

			resume, err := srv.ResumeSchedule(ctx, ResumeScheduleRequestObject{
				Name: "20260301-repair",
			})
			Expect(err).NotTo(HaveOccurred())
			Expect(resume).To(BeAssignableToTypeOf(ResumeSchedule403JSONResponse{}))
		})

		It("409s run on any job while a once job runs at startup", func() {
			start()
			for _, name := range []string{"feed", "20260301-repair"} {
				resp, err := srv.RunSchedule(
					ctx,
					RunScheduleRequestObject{Name: name},
				)
				Expect(err).NotTo(HaveOccurred())
				// The code tells the startup gate from ErrJobBusy, which the
				// running once job would also answer, and is what the SPA
				// words the refusal from.
				Expect(resp).To(Equal(RunSchedule409JSONResponse{
					ConflictJSONResponse: errSchedulerRefused(
						"scheduler_starting",
						"jobs that run once are still running at startup",
					),
				}), "run %s", name)
			}
		})
	})

var _ = Describe("Run on a once job", Label("integration", "restapi"), func() {
	It("is accepted once the startup is over", func() {
		ctx := auth.ContextWithClaims(context.Background(), &auth.Claims{
			UserID: 1,
			Email:  "admin@test.com",
			Role:   "admin",
			JTI:    "admin-jti",
		})
		client := dbtest.SetupTestDB(context.Background())
		DeferCleanup(client.Close)
		sched := scheduler.New()
		var runs atomic.Int32
		sched.Register("20260301-repair", 0, func(context.Context) error {
			runs.Add(1)
			return nil
		}, scheduler.WithOnce())
		runCtx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { sched.Start(runCtx); close(done) }()
		DeferCleanup(func() { cancel(); <-done })
		Eventually(func() bool {
			info, err := sched.Get("20260301-repair")
			Expect(err).NotTo(HaveOccurred())
			return runs.Load() == 1 && !info.Running
		}).WithTimeout(time.Second).Should(BeTrue())
		srv := &Server{scheduler: sched, ent: client}

		Eventually(func() (RunScheduleResponseObject, error) {
			return srv.RunSchedule(ctx, RunScheduleRequestObject{
				Name: "20260301-repair",
			})
		}).WithTimeout(time.Second).
			Should(BeAssignableToTypeOf(RunSchedule200JSONResponse{}))
		Eventually(runs.Load).WithTimeout(time.Second).Should(BeEquivalentTo(2))
	})

	It("409s once streamline is shutting down", func() {
		ctx := auth.ContextWithClaims(context.Background(), &auth.Claims{
			UserID: 1,
			Email:  "admin@test.com",
			Role:   "admin",
			JTI:    "admin-jti",
		})
		client := dbtest.SetupTestDB(context.Background())
		DeferCleanup(client.Close)
		sched := scheduler.New()
		sched.Register("feed", time.Hour, func(context.Context) error {
			return nil
		})
		runCtx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { sched.Start(runCtx); close(done) }()
		cancel()
		<-done
		srv := &Server{scheduler: sched, ent: client}

		resp, err := srv.RunSchedule(ctx, RunScheduleRequestObject{Name: "feed"})
		Expect(err).NotTo(HaveOccurred())
		Expect(resp).To(Equal(RunSchedule409JSONResponse{
			ConflictJSONResponse: errSchedulerRefused(
				"scheduler_stopping",
				"streamline is shutting down",
			),
		}))
	})
})
