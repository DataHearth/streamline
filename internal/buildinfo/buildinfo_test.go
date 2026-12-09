package buildinfo

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("ID", Label("unit", "buildinfo"), func() {
	stamp := func(version, commit string) string {
		GinkgoHelper()
		v, c := Version, Commit
		DeferCleanup(func() { Version, Commit = v, c })
		Version, Commit = version, commit
		return ID()
	}

	It("spells a release the same from goreleaser and from its image", func() {
		goreleaser := stamp("1.4.0", "0a1b2c3")
		image := stamp("v1.4.0", "0A1B2C3D4E5F60718293A4B5C6D7E8F901234567")
		Expect(goreleaser).To(Equal("1.4.0+0a1b2c3"))
		Expect(image).To(Equal(goreleaser))
	})

	It("spells the VAAPI image of a release like the default one", func() {
		Expect(stamp("v1.4.0-vaapi", "0a1b2c3d4e")).
			To(Equal(stamp("v1.4.0", "0a1b2c3d4e")))
		Expect(stamp("edge-vaapi", "0a1b2c3d4e")).To(Equal("edge+0a1b2c3"))
	})

	It("drops a v only where it starts a version number", func() {
		Expect(stamp("v2", "")).To(Equal("2"))
		Expect(stamp("vnext", "")).To(Equal("vnext"))
	})

	It("cuts a longer short commit to the same length", func() {
		Expect(stamp("1.4.0", "0a1b2c3d")).To(Equal("1.4.0+0a1b2c3"))
	})

	It("tells two edge commits apart", func() {
		Expect(stamp("main", "0a1b2c3d4e")).
			NotTo(Equal(stamp("main", "9f8e7d6c5b")))
	})

	It("names a build without a commit by its version alone", func() {
		Expect(stamp("1.4.0", "nix")).To(Equal("1.4.0"))
		Expect(stamp("1.4.0", "")).To(Equal("1.4.0"))
	})

	It("names nothing without a version", func() {
		Expect(stamp("", "0a1b2c3")).To(BeEmpty())
		Expect(stamp("dev", "none")).To(BeEmpty())
	})
})
