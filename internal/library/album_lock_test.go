package library

import (
	"sync"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("KeyedMutex", Label("unit", "library"), func() {
	It("lets one holder of a key in at a time", func() {
		var (
			k       KeyedMutex
			wg      sync.WaitGroup
			inside  int
			entered int
		)
		for range 50 {
			wg.Go(func() {
				defer k.Lock(42)()
				inside++
				Expect(inside).To(Equal(1))
				entered++
				inside--
			})
		}
		wg.Wait()

		Expect(entered).To(Equal(50))
	})

	It("does not make one key wait for another", func() {
		var k KeyedMutex
		unlockA := k.Lock(1)
		unlockB := k.Lock(2)
		unlockB()
		unlockA()
	})

	It("releases once however often the release is called", func() {
		var k KeyedMutex
		unlock := k.Lock(42)
		unlock()
		unlock()

		k.Lock(42)()
	})
})
