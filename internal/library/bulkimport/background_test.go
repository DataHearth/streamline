package bulkimport

import (
	. "github.com/onsi/ginkgo/v2"
)

// backgrounds is every book, movie and series service the running spec built.
var backgrounds []interface{ StopBackground() }

// Every AfterEach runs before every DeferCleanup, so a service's background
// work stops while the spec's database, config, directories and mocks still
// stand.
var _ = AfterEach(func() {
	for _, s := range backgrounds {
		s.StopBackground()
	}
	backgrounds = nil
})

// stopAfterSpec stops the service's background work when the spec ends.
func stopAfterSpec[S interface{ StopBackground() }](s S) S {
	backgrounds = append(backgrounds, s)
	return s
}
