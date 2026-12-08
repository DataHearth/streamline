package importer

import (
	"errors"

	"github.com/datahearth/streamline/internal/library"
)

var (
	// errRootOffline leaves a record importing, with no attempt counted, for
	// the next scan to retry.
	errRootOffline = errors.New("library root is offline")
	// errHeld is what hold returns once the record is parked for review: an
	// outcome handleOutcome counts as neither a success nor a failure.
	errHeld = errors.New("import held for review")
	// errNotImporting is returned for a record that is no longer importing
	// when the worker reaches it (resolved, deleted, or already imported by
	// an earlier enqueue): nothing ran, so nothing is counted.
	errNotImporting = errors.New("record is no longer importing")
	// ErrPathNotAllowed is returned when a DownloadRecord.save_path is not
	// within any configured Library.AllowedDownloadRoots prefix.
	ErrPathNotAllowed = errors.New("save_path not in allowed download roots")
	// ErrMovieHasFile is returned when a grab imports into a movie that
	// already has a media file and the record did not request replacement.
	ErrMovieHasFile = errors.New("movie already has a media file")
	// ErrEpisodeHasFile is the episode-grab equivalent of ErrMovieHasFile.
	ErrEpisodeHasFile = errors.New("episode already has a media file")
	// ErrNoAlbumTracks is returned when no audio file under an album record's
	// save path matched a track the import was allowed to fill.
	ErrNoAlbumTracks = errors.New("no audio file matched an album track")
	// ErrNotSingleAlbum is returned for a track plan of a record that is not
	// one whole album: a discography pack, a track upload, or not music.
	ErrNotSingleAlbum = errors.New("record is not a single album")
	// ErrNotPack is returned for a folder plan of anything but a discography pack.
	ErrNotPack = errors.New("record is not a discography pack")
	// ErrCueImage is returned when an album release is disc images, one file
	// per disc or vinyl side, cut by a CUE sheet beside them.
	ErrCueImage = errors.New("release is a " + library.CueImageReason)
	// ErrConversionFailed is returned when a WAV file could not be converted
	// to a FLAC holding the same audio. Nothing was placed for it.
	ErrConversionFailed = errors.New("converting to FLAC failed")
	// ErrNoBookProfile is returned when a book record resolves no quality
	// profile: none on the book, its series, or as the default of its kind.
	ErrNoBookProfile = errors.New("no quality profile configured for this book")
	// ErrProbeUnavailable refuses to re-verify a hold only a probe can
	// confirm while ffprobe is off or missing: every such check would pass.
	ErrProbeUnavailable = errors.New(
		"ffprobe is not available, so the checks this download failed cannot run again",
	)
	// ErrPayloadGone refuses to re-verify a hold whose files are no longer
	// at its save path: the re-run would fail the record, not hold it.
	ErrPayloadGone = errors.New(
		"the download's files are no longer at its save path",
	)
	// ErrProbeFailed refuses to re-verify a tier or bitrate hold whose file
	// ffprobe cannot read: both checks pass such a file unmeasured.
	ErrProbeFailed = errors.New(
		"ffprobe cannot read a file this download was held for",
	)
	// ErrNotHeld is returned when a record is no longer held by the time it
	// is re-verified.
	ErrNotHeld = errors.New("download record is not held")
)

// ErrTracksHeld is returned when every file of an album release matched a
// track that already holds one and the record replaces none. It is an
// library.ErrDestExists for classify and the pack importer, with a message
// that says so: a bare "destination already exists" names no destination and
// sends a person looking for a file collision.
var ErrTracksHeld error = tracksHeldError{}

type tracksHeldError struct{}

func (tracksHeldError) Error() string {
	return "every track this release matched already holds a file"
}

func (tracksHeldError) Is(
	target error,
) bool {
	return target == library.ErrDestExists
}
