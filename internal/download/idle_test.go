package download

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
)

var _ = Describe("idleTracker", Label("unit", "downloads"), func() {
	const tick = 30 * time.Second

	var (
		tracker *idleTracker
		rec     *ent.DownloadRecord
		now     time.Time
	)

	BeforeEach(func() {
		tracker = &idleTracker{}
		rec = &ent.DownloadRecord{ID: 1}
		now = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	})

	// see feeds n readings of t, one tick apart.
	see := func(n int, t Torrent) {
		for range n {
			now = now.Add(tick)
			tracker.observe(rec, &t, false, now)
		}
	}
	idle := func() time.Duration { return tracker.get(rec) }
	at := func(done int64) Torrent { return Torrent{Size: 1000 << 20, Done: done} }

	It("adds up the time between readings that received nothing", func() {
		see(1, at(100))
		see(10, at(100))
		Expect(idle()).To(Equal(5 * time.Minute))
	})

	It("starts again from zero once data arrives", func() {
		see(11, at(100))
		see(1, at(101))
		Expect(idle()).To(BeZero())
		see(2, at(101))
		Expect(idle()).To(Equal(time.Minute))
	})

	It("counts a magnet's metadata as data", func() {
		magnet := Torrent{}
		see(11, magnet)
		Expect(idle()).To(Equal(5 * time.Minute))
		see(1, at(0))
		Expect(idle()).To(BeZero())
	})

	It("stops while the client is not trying, and carries on after", func() {
		see(11, at(100))
		halted := at(100)
		halted.Halted = true
		see(100, halted)
		Expect(idle()).To(Equal(5 * time.Minute))
		// The first reading after the halt only sets the clock going again.
		see(3, at(100))
		Expect(idle()).To(Equal(6 * time.Minute))
	})

	It("stops while the library root is offline", func() {
		see(11, at(100))
		for range 10 {
			now = now.Add(tick)
			t := at(100)
			tracker.observe(rec, &t, true, now)
		}
		Expect(idle()).To(Equal(5 * time.Minute))
	})

	It("does not count the time a client could not be read", func() {
		see(11, at(100))
		tracker.interrupt(rec.ID)
		see(1, at(100))
		Expect(idle()).To(Equal(5 * time.Minute))
	})

	It("counts two minutes at most for a gap", func() {
		see(2, at(100))
		now = now.Add(9 * time.Hour)
		see(1, at(100))
		Expect(idle()).To(Equal(tick + maxIdleStep))
	})

	It("does not take the count climbing back during a check for data", func() {
		see(11, at(500<<20))
		for done := int64(0); done < 500<<20; done += 100 << 20 {
			t := at(done)
			t.Halted = true
			see(1, t)
		}
		see(1, at(500<<20))
		Expect(idle()).To(Equal(5 * time.Minute))
	})

	It("starts from what a check left, and keeps the idle time", func() {
		see(11, at(500<<20))
		halted := at(0)
		halted.Halted = true
		see(1, halted)
		see(2, at(499<<20))
		Expect(idle()).To(BeNumerically(">=", 5*time.Minute))
		see(1, at(499<<20+1))
		Expect(idle()).To(BeZero())
	})

	It("does not take a piece lost to its hash and fetched again for data", func() {
		see(3, at(500<<20))
		for range 10 {
			see(1, at(496<<20))
			see(1, at(500<<20))
		}
		Expect(idle()).To(Equal(11 * time.Minute))
	})

	It("starts from the new count once the selection changed", func() {
		see(3, Torrent{Size: 500, Done: 400})
		see(1, Torrent{Size: 900, Done: 300})
		see(1, Torrent{Size: 900, Done: 301})
		Expect(idle()).To(BeZero())
	})

	Describe("across a restart", func() {
		BeforeEach(func() {
			rec.ProgressBytes, rec.IdleSeconds = 500<<20, 3600
		})

		It("carries on from the saved time", func() {
			Expect(idle()).To(Equal(time.Hour))
			see(3, at(500<<20))
			Expect(idle()).To(Equal(time.Hour + time.Minute))
		})

		It("does not take the boot check for data", func() {
			for done := int64(0); done < 500<<20; done += 100 << 20 {
				t := at(done)
				t.Halted = true
				see(1, t)
			}
			see(3, at(500<<20))
			Expect(idle()).To(Equal(time.Hour + time.Minute))
		})

		It("starts from zero when data arrived in between", func() {
			see(1, at(501<<20))
			Expect(idle()).To(BeZero())
		})
	})

	Describe("what is saved", func() {
		saves := func(n int, t Torrent) (out []time.Duration) {
			for range n {
				now = now.Add(tick)
				if _, d, save := tracker.observe(rec, &t, false, now); save {
					out = append(out, d)
				}
			}
			return out
		}

		It("is nothing while data arrives", func() {
			for i := range int64(50) {
				Expect(saves(1, at(i+1))).To(BeEmpty())
			}
		})

		It("is every five minutes while idle, then the zero", func() {
			Expect(saves(41, at(100))).To(Equal([]time.Duration{
				5 * time.Minute, 10 * time.Minute,
				15 * time.Minute, 20 * time.Minute,
			}))
			Expect(saves(1, at(101))).To(Equal([]time.Duration{0}))
			Expect(saves(5, at(102))).To(BeEmpty())
		})
	})

	It("forgets the records no longer downloading", func() {
		see(11, at(100))
		tracker.keep(map[uint32]struct{}{2: {}})
		Expect(idle()).To(BeZero())
	})
})
