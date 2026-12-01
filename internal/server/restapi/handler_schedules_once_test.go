package restapi

import (
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/scheduledjob"
	"github.com/datahearth/streamline/internal/scheduler"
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
