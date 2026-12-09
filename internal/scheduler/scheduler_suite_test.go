package scheduler

import (
	"context"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.opentelemetry.io/otel"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/datahearth/streamline/internal/testutil"
)

// metricReader collects the scheduler's metrics for the whole suite. The
// package's instruments are created at init on the global delegate, which
// binds them to the first MeterProvider ever installed, so the suite installs
// exactly one.
var metricReader *sdkmetric.ManualReader

func TestScheduler(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Scheduler Suite")
}

var _ = BeforeSuite(func() {
	DeferCleanup(testutil.InstallSlog())
	metricReader = sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(metricReader))
	otel.SetMeterProvider(mp)
	DeferCleanup(func(ctx context.Context) {
		Expect(mp.Shutdown(ctx)).To(Succeed())
	})
})
