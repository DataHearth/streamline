package indexer

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/library"
	"github.com/datahearth/streamline/internal/testutil"
)

func TestIndexer(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Indexer Suite")
}

var _ = BeforeSuite(func() {
	DeferCleanup(testutil.InstallSlog())
})

// specialSet is a set of specials known by title alone: no air date, and a
// show whose premiere year is unknown.
func specialSet(titles ...string) library.SpecialSet {
	var set library.SpecialSet
	for _, t := range titles {
		set.Specials = append(set.Specials, library.Special{Title: t})
	}
	return set
}
