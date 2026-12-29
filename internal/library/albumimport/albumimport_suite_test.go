package albumimport

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/testutil"
)

func TestAlbumImport(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "AlbumImport Suite")
}

var _ = BeforeSuite(func() { DeferCleanup(testutil.InstallSlog()) })
