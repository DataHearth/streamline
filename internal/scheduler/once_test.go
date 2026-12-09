package scheduler

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
)

var _ = Describe("Once jobs", Label("unit", "scheduler"), func() {
	start := func(s *Scheduler) (stop func()) {
		GinkgoHelper()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { s.Start(ctx); close(done) }()
		return func() { cancel(); <-done }
	}

	It("lists a once job with no interval", func() {
		s := New()
		s.Register("repair", time.Hour, func(context.Context) error { return nil },
			WithOnce())

		info, err := s.Get("repair")
		Expect(err).NotTo(HaveOccurred())
		Expect(info.Once).To(BeTrue())
		Expect(info.Interval).To(BeZero())
	})

	It("runs every once job to its end before any scheduled job starts", func() {
		var (
			mu    sync.Mutex
			order []string
		)
		note := func(what string) {
			mu.Lock()
			defer mu.Unlock()
			order = append(order, what)
		}
		release := make(chan struct{})
		s := New()
		// Sorts after the scheduled job.
		s.Register("z-repair", 0, func(context.Context) error {
			note("repair start")
			<-release
			note("repair end")
			return nil
		}, WithOnce())
		s.Register("a-feed", time.Hour, func(context.Context) error {
			note("feed")
			return nil
		})
		stop := start(s)
		defer stop()

		Eventually(func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), order...)
		}).WithTimeout(time.Second).Should(Equal([]string{"repair start"}))
		Consistently(func() int {
			mu.Lock()
			defer mu.Unlock()
			return len(order)
		}).WithTimeout(150 * time.Millisecond).Should(Equal(1))

		close(release)
		Eventually(func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), order...)
		}).WithTimeout(time.Second).
			Should(Equal([]string{"repair start", "repair end", "feed"}))
	})

	It("runs once jobs one after the other, in name order", func() {
		var (
			mu      sync.Mutex
			order   []string
			running atomic.Int32
			overlap atomic.Bool
		)
		job := func(name string) JobFunc {
			return func(context.Context) error {
				if running.Add(1) > 1 {
					overlap.Store(true)
				}
				time.Sleep(20 * time.Millisecond)
				mu.Lock()
				order = append(order, name)
				mu.Unlock()
				running.Add(-1)
				return nil
			}
		}
		s := New()
		s.Register("b", 0, job("b"), WithOnce())
		s.Register("a", 0, job("a"), WithOnce())
		stop := start(s)
		defer stop()

		Eventually(func() []string {
			mu.Lock()
			defer mu.Unlock()
			return append([]string(nil), order...)
		}).WithTimeout(time.Second).Should(Equal([]string{"a", "b"}))
		Expect(overlap.Load()).To(BeFalse())
	})

	It("never runs a once job again on its own", func() {
		var calls atomic.Int32
		s := New()
		s.Register("repair", time.Millisecond, func(context.Context) error {
			calls.Add(1)
			return nil
		}, WithOnce())
		stop := start(s)
		defer stop()

		Eventually(calls.Load).WithTimeout(time.Second).Should(BeEquivalentTo(1))
		Consistently(calls.Load).WithTimeout(150 * time.Millisecond).
			Should(BeEquivalentTo(1))
	})

	It("reports a once job's outcome to the state hook", func() {
		h := &fakeHook{}
		s := New(WithStateHook(h))
		s.Register("ok", 0, func(context.Context) error { return nil }, WithOnce())
		s.Register("broken", 0, func(context.Context) error {
			return errors.New("boom")
		}, WithOnce())
		stop := start(s)
		defer stop()

		Eventually(func() int {
			h.mu.Lock()
			defer h.mu.Unlock()
			return len(h.ends)
		}).WithTimeout(time.Second).Should(Equal(2))
		h.mu.Lock()
		defer h.mu.Unlock()
		Expect(h.ends[0].Name).To(Equal("broken"))
		Expect(h.ends[0].Status).To(Equal("error"))
		Expect(h.ends[1].Name).To(Equal("ok"))
		Expect(h.ends[1].Status).To(Equal("success"))
	})

	It("starts the scheduled jobs after a once job that failed", func() {
		var fed atomic.Bool
		s := New()
		s.Register("repair", 0, func(context.Context) error {
			return errors.New("boom")
		}, WithOnce())
		s.Register("feed", time.Hour, func(context.Context) error {
			fed.Store(true)
			return nil
		})
		stop := start(s)
		defer stop()

		Eventually(fed.Load).WithTimeout(time.Second).Should(BeTrue())
	})

	It("runs a once job again on RunNow", func() {
		var calls atomic.Int32
		var manual atomic.Bool
		s := New()
		s.Register("repair", 0, func(ctx context.Context) error {
			manual.Store(Manual(ctx))
			calls.Add(1)
			return nil
		}, WithOnce())
		stop := start(s)
		defer stop()

		Eventually(calls.Load).WithTimeout(time.Second).Should(BeEquivalentTo(1))
		Eventually(func() bool {
			info, err := s.Get("repair")
			Expect(err).NotTo(HaveOccurred())
			return info.Running
		}).WithTimeout(time.Second).Should(BeFalse())

		Eventually(func() error { return s.RunNow("repair") }).
			WithTimeout(time.Second).
			Should(Succeed())
		Eventually(calls.Load).WithTimeout(time.Second).Should(BeEquivalentTo(2))
		Expect(manual.Load()).To(BeTrue())
	})

	Describe("while a once job runs at startup", func() {
		// blocked starts s with a once job that holds until the returned
		// release is called, and waits for it to be running.
		blocked := func(s *Scheduler) (release func(), stop func()) {
			GinkgoHelper()
			hold := make(chan struct{})
			s.Register("repair", 0, func(context.Context) error {
				<-hold
				return nil
			}, WithOnce())
			stop = start(s)
			Eventually(func() bool {
				info, err := s.Get("repair")
				Expect(err).NotTo(HaveOccurred())
				return info.Running
			}).WithTimeout(time.Second).Should(BeTrue())
			var once sync.Once
			return func() { once.Do(func() { close(hold) }) }, stop
		}

		It("starts a job resumed meanwhile only once, and Pause stops it", func() {
			var calls atomic.Int32
			s := New()
			s.Register("feed", 20*time.Millisecond, func(context.Context) error {
				calls.Add(1)
				return nil
			})
			// Paused before Start, as the boot replays a pause read from the
			// database.
			Expect(s.Pause("feed")).To(Succeed())
			release, stop := blocked(s)
			defer stop()
			defer release()

			Expect(s.Resume("feed")).To(Succeed())
			Consistently(calls.Load).WithTimeout(100 * time.Millisecond).
				Should(BeZero())

			release()
			Eventually(calls.Load).WithTimeout(time.Second).
				Should(BeNumerically(">=", 2))
			Expect(s.Pause("feed")).To(Succeed())
			Eventually(func() bool {
				info, err := s.Get("feed")
				Expect(err).NotTo(HaveOccurred())
				return info.Running
			}).WithTimeout(time.Second).Should(BeFalse())
			paused := calls.Load()
			Consistently(calls.Load).WithTimeout(150 * time.Millisecond).
				Should(Equal(paused))
		})

		It("applies a Reschedule made meanwhile when the job starts", func() {
			var calls atomic.Int32
			s := New()
			s.Register("feed", time.Hour, func(context.Context) error {
				calls.Add(1)
				return nil
			})
			release, stop := blocked(s)
			defer stop()
			defer release()

			Expect(s.Reschedule("feed", 20*time.Millisecond)).To(Succeed())
			Consistently(calls.Load).WithTimeout(100 * time.Millisecond).
				Should(BeZero())

			release()
			Eventually(calls.Load).WithTimeout(time.Second).
				Should(BeNumerically(">=", 3))
		})

		It("refuses RunNow on every job", func() {
			var calls atomic.Int32
			s := New()
			s.Register("feed", time.Hour, func(context.Context) error {
				calls.Add(1)
				return nil
			})
			s.Register("second-repair", 0, func(context.Context) error {
				calls.Add(1)
				return nil
			}, WithOnce())
			release, stop := blocked(s)
			defer stop()
			defer release()

			Expect(s.RunNow("feed")).To(MatchError(ErrStarting))
			Expect(s.RunNow("second-repair")).To(MatchError(ErrStarting))
			Consistently(calls.Load).WithTimeout(100 * time.Millisecond).
				Should(BeZero())

			release()
			Eventually(func() error { return s.RunNow("feed") }).
				WithTimeout(time.Second).
				Should(Or(Succeed(), MatchError(ErrJobBusy)))
		})
	})

	It("starts no scheduled job on shutdown during the last once job", func() {
		var fed atomic.Int32
		s := New()
		s.Register("repair", 0, func(ctx context.Context) error {
			<-ctx.Done()
			return ctx.Err()
		}, WithOnce())
		// Sorts first, so it would run with no boot delay.
		s.Register("a-feed", time.Hour, func(context.Context) error {
			fed.Add(1)
			return nil
		})
		stop := start(s)
		Eventually(func() bool {
			info, err := s.Get("repair")
			Expect(err).NotTo(HaveOccurred())
			return info.Running
		}).WithTimeout(time.Second).Should(BeTrue())

		stop()
		Consistently(fed.Load).WithTimeout(100 * time.Millisecond).Should(BeZero())
		Expect(s.RunNow("a-feed")).To(MatchError(context.Canceled))
	})

	It("leaves a once job out of the last-success gauge", func() {
		s := New()
		s.Register("gauge-repair", 0, func(context.Context) error { return nil },
			WithOnce())
		s.Register("gauge-feed", time.Hour, func(context.Context) error {
			return nil
		})
		stop := start(s)
		defer stop()

		// Every Start registers its own callback, so earlier specs' jobs are
		// in the gauge too; only these two names are compared.
		observed := func() []string {
			var rm metricdata.ResourceMetrics
			Expect(metricReader.Collect(context.Background(), &rm)).To(Succeed())
			var names []string
			for _, sm := range rm.ScopeMetrics {
				for _, m := range sm.Metrics {
					if m.Name != "streamline.scheduler.job.last_success_unixtime" {
						continue
					}
					for _, dp := range m.Data.(metricdata.Gauge[int64]).DataPoints {
						name, _ := dp.Attributes.Value("job.name")
						names = append(names, name.AsString())
					}
				}
			}
			return names
		}
		Eventually(observed).WithTimeout(time.Second).
			Should(ContainElement("gauge-feed"))
		Expect(observed()).NotTo(ContainElement("gauge-repair"))
	})

	It("refuses Pause, Resume and Reschedule on a once job", func() {
		s := New()
		s.Register("repair", 0, func(context.Context) error { return nil },
			WithOnce())

		Expect(s.Pause("repair")).To(MatchError(ErrJobOnce))
		Expect(s.Resume("repair")).To(MatchError(ErrJobOnce))
		Expect(s.Reschedule("repair", time.Minute)).To(MatchError(ErrJobOnce))
	})
})
