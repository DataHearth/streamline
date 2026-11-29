package library

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("renaming a tracked file", Label("unit", "library"), func() {
	var (
		dir, from, to string
		op            RenameOperation
		written       []string
		updateErr     error
	)

	BeforeEach(func() {
		dir = GinkgoT().TempDir()
		from = filepath.Join(dir, "old.mkv")
		to = filepath.Join(dir, "Title (2021)", "new.mkv")
		Expect(os.WriteFile(from, []byte("film"), 0o600)).To(Succeed())
		op = RenameOperation{MediaFileID: 7, From: from, To: to}
		written, updateErr = nil, nil
	})

	update := func(_ context.Context, _ uint32, path string) error {
		written = append(written, path)
		return updateErr
	}

	It("moves the file and writes the row", func() {
		Expect(RenameTracked(context.Background(), op, update)).To(Succeed())

		Expect(from).NotTo(BeAnExistingFile())
		Expect(os.ReadFile(to)).To(Equal([]byte("film")))
		Expect(written).To(Equal([]string{to}))
	})

	It("refuses a target another file holds and moves nothing", func() {
		Expect(os.MkdirAll(filepath.Dir(to), 0o750)).To(Succeed())
		Expect(os.WriteFile(to, []byte("other film"), 0o600)).To(Succeed())

		Expect(RenameTracked(context.Background(), op, update)).
			To(MatchError(ErrDestExists))

		Expect(os.ReadFile(from)).To(Equal([]byte("film")))
		Expect(os.ReadFile(to)).To(Equal([]byte("other film")))
		Expect(written).To(BeEmpty())
	})

	It("moves the file back when the row cannot be written", func() {
		updateErr = errors.New("database is locked")

		Expect(RenameTracked(context.Background(), op, update)).
			To(MatchError(ContainSubstring("database is locked")))

		Expect(os.ReadFile(from)).To(Equal([]byte("film")))
		Expect(to).NotTo(BeAnExistingFile())
	})

	It("keeps a move onto a file or an earlier target out of a plan", func() {
		other := filepath.Join(dir, "other.mkv")
		taken := filepath.Join(dir, "taken.mkv")
		Expect(os.WriteFile(other, []byte("second copy"), 0o600)).To(Succeed())
		Expect(os.WriteFile(taken, []byte("in the way"), 0o600)).To(Succeed())

		var plan RenamePlan
		Expect(plan.Add(op)).To(BeTrue())
		Expect(plan.Add(RenameOperation{From: other, To: to})).To(BeFalse())
		Expect(plan.Add(RenameOperation{From: other, To: taken})).To(BeFalse())
		Expect(plan.Operations).To(Equal([]RenameOperation{op}))
	})
})
