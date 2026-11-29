package latin

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/datahearth/streamline/internal/testutil"
)

var _ = Describe("Spell", Label("unit"), func() {
	It("spells each letter decomposition leaves whole", func() {
		Expect(Spell("cœur")).To(Equal("coeur"))
		Expect(Spell("kælan mikla")).To(Equal("kaelan mikla"))
		Expect(Spell("mgła")).To(Equal("mgla"))
		Expect(Spell("straße")).To(Equal("strasse"))
		Expect(Spell("þórr ðøđı")).To(Equal("thórr dodi"))
	})

	It("leaves every other letter alone", func() {
		Expect(Spell("détective conan")).To(Equal("détective conan"))
		Expect(Spell("сказка")).To(Equal("сказка"))
	})
})

var _ = Describe("Spelling", Label("unit"), func() {
	It("answers a lowercase ligature and nothing else", func() {
		s, ok := Spelling('œ')
		Expect(ok).To(BeTrue())
		Expect(s).To(Equal("oe"))
		_, ok = Spelling('o')
		Expect(ok).To(BeFalse())
	})
})

func TestLatin(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "Latin Suite")
}

var _ = BeforeSuite(func() {
	DeferCleanup(testutil.InstallSlog())
})
