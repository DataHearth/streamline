package music

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/datahearth/streamline/internal/testutil"
)

// musicSpans captures everything the package tracer emits. It is installed at
// package init because otel binds a tracer to the first provider set and never
// re-binds it.
var musicSpans = func() *tracetest.SpanRecorder {
	rec := tracetest.NewSpanRecorder()
	otel.SetTracerProvider(
		sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)),
	)
	return rec
}()

func TestMusicService(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Music Service Suite")
}

var _ = BeforeSuite(func() {
	DeferCleanup(testutil.InstallSlog())
})

var _ = BeforeEach(func() {
	testutil.FailOnLeaks()
})
