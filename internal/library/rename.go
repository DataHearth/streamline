package library

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
)

// RenameOperation is one rename in a plan: move `From` to `To` on disk.
type RenameOperation struct {
	MediaFileID uint32
	From        string
	To          string
	// EpisodeID names the episode the file belongs to, for series plans. Zero
	// for a movie plan, whose owner is the movie the whole plan is built for.
	EpisodeID uint32
	// Season is the season number the episode belongs to, for series plans.
	// Zero (and meaningless) for a movie plan.
	Season uint16
	// AlbumID names the album the file belongs to, for music plans: the move
	// takes its file lock (LockAlbumFiles).
	AlbumID uint32
}

// RenamePlan is the set of file moves needed to bring a title's media files in
// line with the library naming pattern. Empty Operations means every file
// already matches its target.
type RenamePlan struct {
	Operations []RenameOperation
}

// Paths lists both ends of every operation: the media servers rescan the
// folders a rename emptied as well as the ones it filled.
func (p RenamePlan) Paths() []string {
	out := make([]string, 0, 2*len(p.Operations))
	for _, op := range p.Operations {
		out = append(out, op.From, op.To)
	}
	return out
}

// Add appends op unless another file is or will be at its target, which
// os.Rename would replace: one on disk, or one an operation already in the
// plan moves there (two files of one title rendering to one name). It reports
// whether the operation was added.
func (p *RenamePlan) Add(op RenameOperation) bool {
	for _, o := range p.Operations {
		if o.To == op.To {
			return false
		}
	}
	if !targetFree(op.From, op.To) {
		return false
	}
	p.Operations = append(p.Operations, op)
	return true
}

// targetFree reports whether nothing but from itself is at to. The file itself
// is there on a case-only rename over a case-insensitive filesystem.
func targetFree(from, to string) bool {
	target, err := os.Lstat(to)
	if err != nil {
		return true
	}
	source, err := os.Lstat(from)
	return err == nil && os.SameFile(source, target)
}

// RenameTracked moves one tracked file to its new path and writes the row
// through update. A target another file holds is ErrDestExists and nothing
// moves; a failed update moves the file back, so the row and the disk agree
// either way.
func RenameTracked(
	ctx context.Context,
	op RenameOperation,
	update func(ctx context.Context, mediaFileID uint32, path string) error,
) error {
	if !targetFree(op.From, op.To) {
		return fmt.Errorf("rename %s: %w", op.To, ErrDestExists)
	}
	if err := MkdirLibraryDir(filepath.Dir(op.To)); err != nil {
		return fmt.Errorf("mkdir %s: %w", filepath.Dir(op.To), err)
	}
	if err := os.Rename(op.From, op.To); err != nil {
		return fmt.Errorf("rename %s -> %s: %w", op.From, op.To, err)
	}
	if err := update(ctx, op.MediaFileID, op.To); err != nil {
		if back := os.Rename(op.To, op.From); back != nil {
			slog.ErrorContext(ctx, "rename: restoring a moved file failed",
				"media_file.id", op.MediaFileID, "from", op.To, "to", op.From,
				"error", back)
		}
		return fmt.Errorf("update media_file %d: %w", op.MediaFileID, err)
	}
	return nil
}

// Renamer computes and applies media-file rename plans for one title (movie or
// series), keyed by its numeric ID. Backs the manual "rename files" UI action.
type Renamer interface {
	Preview(ctx context.Context, id uint32) (RenamePlan, error)
	Apply(ctx context.Context, id uint32) (RenamePlan, error)
}
