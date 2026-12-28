// Package db exposes the database surface as the Store interface. Callers
// hold db.Store (or *DB directly) and invoke methods, rather than calling
// top-level functions that take an *ent.Client.
package db

import (
	"context"
	"time"

	"github.com/datahearth/streamline/ent"
	"github.com/datahearth/streamline/ent/album"
	"github.com/datahearth/streamline/ent/artist"
	"github.com/datahearth/streamline/ent/downloadrecord"
	"github.com/datahearth/streamline/ent/episode"
	"github.com/datahearth/streamline/ent/importscan"
	"github.com/datahearth/streamline/ent/importscanalbum"
	"github.com/datahearth/streamline/ent/importscanbook"
	"github.com/datahearth/streamline/ent/importscanfile"
	"github.com/datahearth/streamline/ent/importscanshow"
	"github.com/datahearth/streamline/ent/mediafile"
	"github.com/datahearth/streamline/ent/metadatachange"
	"github.com/datahearth/streamline/ent/movie"
	"github.com/datahearth/streamline/ent/request"
	"github.com/datahearth/streamline/ent/schema"
	"github.com/datahearth/streamline/ent/tvshow"
	"github.com/datahearth/streamline/internal/ffmpeg"
	"github.com/datahearth/streamline/internal/metadata"
	"github.com/datahearth/streamline/internal/role"
)

// Tx is a transaction-bound Store. Caller invokes regular Store methods, then
// Commit or Rollback. Either method is terminal — calling both, or calling
// the same method twice, is a programmer error.
type Tx interface {
	Store
	Commit() error
	Rollback() error
}

// Store is the full database surface. Implementations: *DB (prod) and
// generated mocks (tests).
type Store interface {
	// Tx starts a transaction and returns a Tx-bound Store. Caller owns
	// Commit/Rollback.
	Tx(ctx context.Context) (Tx, error)

	// music
	CreateArtist(ctx context.Context, p CreateArtistParams) (*ent.Artist, error)
	// FindArtistByID eager-loads the members and the albums with their own
	// credits and tracks (disc, position), the tracks' media files and only
	// their featuring credits. FindAlbumByID loads every credit of one album.
	FindArtistByID(ctx context.Context, id uint32) (*ent.Artist, error)
	// FindArtistTrackCredits eager-loads the artist's albums, the artists they
	// are listed under, and their tracks with only the credits a track displays
	// on its own (artists and writers).
	FindArtistTrackCredits(ctx context.Context, id uint32) (*ent.Artist, error)
	// FindArtistRow returns the artist alone, with no edges loaded.
	FindArtistRow(ctx context.Context, id uint32) (*ent.Artist, error)
	// FindAlbumByID eager-loads the album's tracks (disc, then position) with
	// their media files and credits, the album's credits, and its artist.
	FindAlbumByID(ctx context.Context, id uint32) (*ent.Album, error)
	// FindTrackByID eager-loads the track's files and its album with artist.
	FindTrackByID(ctx context.Context, id uint32) (*ent.Track, error)
	SetArtistQualityProfile(ctx context.Context, id uint32, profile string) error
	// FindArtistByMBID returns nil, nil when no artist has the mbid.
	FindArtistByMBID(ctx context.Context, mbid string) (*ent.Artist, error)
	// ArtistIDsByMBID maps each mbid that is a library artist to its id.
	ArtistIDsByMBID(ctx context.Context, mbids []string) (map[string]uint32, error)
	// ListArtists returns one filtered, sorted page with each artist's albums
	// loaded as tiles (no tracks), and how many artists the filters match
	// unless p.NoTotal.
	ListArtists(
		ctx context.Context,
		p ListArtistsParams,
	) ([]*ent.Artist, uint32, error)
	// ArtistCounts is the faceted tally behind the artist list's toolbar.
	ArtistCounts(ctx context.Context, p ListArtistsParams) (ArtistCounts, error)
	// AlbumRollups tallies tracks, files, missing tracks, bytes and runtime per
	// album for the given artists.
	AlbumRollups(
		ctx context.Context,
		artistIDs []uint32,
	) (map[uint32]AlbumRollup, error)
	// HydratingArtists reports which of the artists still have an album being
	// filled in.
	HydratingArtists(
		ctx context.Context,
		artistIDs []uint32,
		now time.Time,
	) (map[uint32]bool, error)
	// RefreshArtist reconciles the discography and returns the deleted
	// albums.
	RefreshArtist(
		ctx context.Context,
		id uint32,
		p RefreshArtistParams,
	) ([]uint32, error)
	SetArtistDetails(
		ctx context.Context,
		id uint32,
		p ArtistDetailsParams,
		at time.Time,
	) error
	// SetArtistMonitor stores the policy and applies it to the existing
	// albums, all and future only to the listed release types. Any policy but
	// manual monitors every track again and settles the status of the albums
	// that had one cut. It returns how many albums it monitored and
	// unmonitored.
	SetArtistMonitor(
		ctx context.Context,
		id uint32,
		monitor artist.Monitor,
		types []string,
		now time.Time,
	) (int, int, error)
	// MonitorArtistAll is SetArtistMonitor to all that keeps every album
	// whose flag was set by hand.
	MonitorArtistAll(
		ctx context.Context,
		id uint32,
		types []string,
		now time.Time,
	) (int, int, error)
	// ReapplyMonitorPolicies applies every all and future artist's policy to
	// its albums again, returning how many it monitored and unmonitored.
	ReapplyMonitorPolicies(
		ctx context.Context,
		types []string,
		now time.Time,
	) (int, int, error)
	// SetAlbumMonitored sets the flag by hand, pinning it against
	// ReapplyMonitorPolicies until the artist's policy is next changed.
	// Monitoring the album monitors every one of its tracks.
	SetAlbumMonitored(ctx context.Context, id uint32, monitored bool) error
	// SetTrackMonitored monitors or cuts one track and pins its album's
	// flag. Monitoring a track of an unmonitored album monitors the album
	// with that track alone; cutting the last monitored track unmonitors the
	// album and leaves the track monitored. An unknown id is ent's not found.
	SetTrackMonitored(ctx context.Context, id uint32, monitored bool) error
	SetAlbumStatus(
		ctx context.Context,
		id uint32,
		from []album.Status,
		to album.Status,
	) (bool, error)
	SetAlbumEdition(ctx context.Context, id uint32, releaseMBID string) error
	// ListArtistAlbumTitles is every album listed under the artist, with no edges.
	ListArtistAlbumTitles(ctx context.Context, artistID uint32) ([]*ent.Album, error)
	// SetAlbumHydration stores an album's release call: facts, tracks, credits.
	SetAlbumHydration(
		ctx context.Context,
		albumID uint32,
		p HydrationParams,
		at time.Time,
	) error
	ListAlbumsAwaitingHydration(ctx context.Context, limit int) ([]*ent.Album, error)
	PinHeldAlbumEditions(ctx context.Context) (int, error)
	ListAlbumsFollowingPick(ctx context.Context) ([]*ent.Album, error)
	ListAlbumsAwaitingCredits(ctx context.Context, limit int) ([]*ent.Album, error)
	ListAlbumsAwaitingDetails(
		ctx context.Context,
		retryBefore time.Time,
		limit int,
	) ([]*ent.Album, error)
	ListMediaFilesForTagSync(
		ctx context.Context,
		limit int,
	) ([]*ent.MediaFile, error)
	ListAlbumTagFiles(ctx context.Context, albumID uint32) ([]*ent.MediaFile, error)
	SetMediaFileTagsWritten(ctx context.Context, id uint32, w TagWrite) error
	SetMediaFileTagsDeferred(ctx context.Context, id uint32, at time.Time) error
	RecordMediaFileTagFailure(
		ctx context.Context,
		id uint32,
		msg string,
		maxFailures uint8,
	) error
	MarkAlbumTags(ctx context.Context, albumIDs []uint32, mark TagMark) (int, error)
	MarkAllMusicTags(ctx context.Context, mark TagMark) (int, error)
	SetAlbumTagsManaged(ctx context.Context, id uint32, managed bool) error
	QueueAlbumTags(ctx context.Context, albumID uint32, mark TagMark) (int, error)
	ListMediaFilesForEditCheck(
		ctx context.Context,
		limit int,
	) ([]*ent.MediaFile, error)
	SetMediaFileTagsChecked(
		ctx context.Context,
		id uint32,
		mtime, size int64,
		at time.Time,
	) error
	SetMediaFileTagsEdited(ctx context.Context, id uint32, at time.Time) error
	SetAlbumTagOverrides(
		ctx context.Context,
		id uint32,
		overrides map[string][]string,
	) error
	SetTrackTagOverrides(
		ctx context.Context,
		id uint32,
		overrides map[string][]string,
	) (uint32, error)
	SetAlbumArtSidecar(ctx context.Context, id uint32, hash string) error
	SetArtistArtSidecar(ctx context.Context, id uint32, hash string) error
	AlbumTorrentHashes(ctx context.Context, albumID uint32) ([]string, error)
	ListAlbumsTrackless(
		ctx context.Context,
		staleBefore, releasedBefore time.Time,
		limit int,
	) ([]*ent.Album, error)
	// ArtistMemberMBIDs returns the MusicBrainz ids of the artist's members.
	ArtistMemberMBIDs(ctx context.Context, artistID uint32) ([]string, error)
	// AlbumHasLiveRecord reports whether a download for the album, single or
	// as part of a pack, is in flight.
	AlbumHasLiveRecord(ctx context.Context, albumID uint32) (bool, error)
	// AlbumLiveRecord returns a download record in flight for the album,
	// single or pack, or nil when there is none.
	AlbumLiveRecord(ctx context.Context, albumID uint32) (*ent.DownloadRecord, error)
	// BookSlotLiveRecord returns a download record in flight for one slot of
	// the book, or nil when there is none.
	BookSlotLiveRecord(
		ctx context.Context,
		bookID uint32,
		kind downloadrecord.BookKind,
	) (*ent.DownloadRecord, error)
	// ListKeptUploadPaths returns the staging folders of uploaded records
	// that are importing, held, or failed without being rejected.
	ListKeptUploadPaths(ctx context.Context) ([]string, error)
	// ListArtistAlbumsForSearch returns the artist's monitored, released,
	// hydrated, wanted albums.
	ListArtistAlbumsForSearch(
		ctx context.Context,
		artistID uint32,
	) ([]*ent.Album, error)
	// ListPackAlbums returns the artist's monitored, released, hydrated albums
	// that are wanted or paused: what a discography pack may cover.
	ListPackAlbums(ctx context.Context, artistID uint32) ([]*ent.Album, error)
	// ListWantedAlbums returns monitored, released, hydrated, wanted albums
	// under the grab-failure cap with no live download record, artist loaded.
	ListWantedAlbums(
		ctx context.Context,
		maxGrabFailures uint8,
	) ([]*ent.Album, error)
	// DeleteArtist hands each shared album the artist owns to its lowest-id
	// co-artist and deletes the artist, in one transaction, returning the
	// moved album ids.
	DeleteArtist(
		ctx context.Context,
		id uint32,
		stat FileStat,
	) ([]uint32, error)
	// DeleteAlbum deletes one album with its tracks and their file rows and
	// dismisses its download records still in flight.
	DeleteAlbum(ctx context.Context, id uint32, stat FileStat) error
	// AlbumHasChange reports whether the album carries a metadata change of
	// one of kinds, pending or kept.
	AlbumHasChange(
		ctx context.Context,
		albumID uint32,
		kinds ...metadatachange.Kind,
	) (bool, error)
	// ListEligibleAlbumsForSync returns wanted, monitored, released, hydrated
	// albums under the failure cap and past cooldown with no in-flight record,
	// least recently searched first. The artist is eager-loaded.
	ListEligibleAlbumsForSync(
		ctx context.Context,
		maxGrabFailures uint8,
		notSearchedSince time.Time,
	) ([]*ent.Album, error)
	SetAlbumLastSearchAt(ctx context.Context, id uint32, when time.Time) error
	IncrementAlbumGrabFailures(ctx context.Context, id uint32) error
	ResetAlbumGrabFailures(ctx context.Context, id uint32) error
	// ListArtistsStaleSince returns the artists never refreshed or refreshed
	// before cutoff, oldest first.
	ListArtistsStaleSince(
		ctx context.Context,
		cutoff time.Time,
	) ([]*ent.Artist, error)

	// books
	// CreateBook writes a standalone book with its editions, contributions and
	// people in one transaction.
	CreateBook(ctx context.Context, b BookSeed) (*ent.Book, error)
	// FindBookByID eager-loads the book's files, editions, slot editions,
	// series and contributors.
	FindBookByID(ctx context.Context, id uint32) (*ent.Book, error)
	// FindBookByHardcoverID returns nil, nil when no book has the id.
	FindBookByHardcoverID(ctx context.Context, hardcoverID uint32) (*ent.Book, error)
	FindBooksByHardcoverIDs(
		ctx context.Context,
		ids []uint32,
	) (map[uint32]*ent.Book, error)
	// ApplyBookMetadata writes provider data onto a book and re-derives its
	// titles and any slot still without an edition; user state is untouched.
	ApplyBookMetadata(ctx context.Context, id uint32, m BookMetadata) error
	// SetBookSlotEdition points a slot at one of the book's editions of that
	// format; 0 clears it.
	SetBookSlotEdition(
		ctx context.Context,
		id uint32,
		format string,
		edition uint32,
	) error
	SetBookTitles(ctx context.Context, id uint32, title, original string) error
	SetBookPreferredLanguage(ctx context.Context, id uint32, language string) error
	SetBookQualityProfile(ctx context.Context, id uint32, profile string) error
	SetBookKind(ctx context.Context, id uint32, kind string) error
	// SetBookReplacing records the language of the edition a slot's file is
	// being replaced from; empty clears it.
	SetBookReplacing(ctx context.Context, id uint32, kind, language string) error
	// SetBookSlot monitors or unmonitors one slot; kind is "ebook" or
	// "audiobook". Monitoring moves skipped to wanted, unmonitoring moves
	// wanted and paused to skipped, and a slot downloading or available keeps
	// its status.
	SetBookSlot(ctx context.Context, id uint32, kind string, monitored bool) error
	// DeleteBook returns the ids of the people left with no contribution and
	// deleted with it.
	DeleteBook(ctx context.Context, id uint32, stat FileStat) ([]uint32, error)
	DeleteBooks(ctx context.Context, ids []uint32) error
	// ListActiveBookRecords returns the in-flight download records of the
	// given books.
	ListActiveBookRecords(
		ctx context.Context,
		bookIDs []uint32,
	) ([]BookRecordRef, error)
	// MarkBookRefreshed stamps a book as read without changing its data.
	MarkBookRefreshed(ctx context.Context, id uint32, at time.Time) error
	ListShelf(ctx context.Context, p ShelfParams) ([]ShelfRow, uint32, error)
	ShelfCountsFor(ctx context.Context, p ShelfParams) (ShelfCounts, error)
	// ListHydrationStubs returns up to limit books never hydrated, oldest
	// first.
	ListHydrationStubs(ctx context.Context, limit int) ([]*ent.Book, error)
	// ListPositionPeers returns the other books at the same series position as
	// each given book, hydrated or not.
	ListPositionPeers(ctx context.Context, books []*ent.Book) ([]*ent.Book, error)
	ListStaleStandaloneBooks(
		ctx context.Context,
		cutoff time.Time,
		limit int,
	) ([]*ent.Book, error)
	// series
	CreateSeries(
		ctx context.Context,
		p CreateSeriesParams,
	) (*ent.BookSeries, VolumeCounts, error)
	AddSeriesVolumes(
		ctx context.Context,
		seriesID uint32,
		profile string,
		seeds []BookSeed,
	) (VolumeCounts, error)
	// FindSeriesByID eager-loads the volumes in ascending position with their
	// files and editions, and the contributors.
	FindSeriesByID(ctx context.Context, id uint32) (*ent.BookSeries, error)
	// FindSeriesByHardcoverID returns nil, nil when no series has the id.
	FindSeriesByHardcoverID(
		ctx context.Context,
		hardcoverID uint32,
	) (*ent.BookSeries, error)
	ListStaleSeries(
		ctx context.Context,
		cutoff time.Time,
		limit int,
	) ([]*ent.BookSeries, error)
	// FindSeriesByHardcoverIDs returns the library series among the ids, keyed
	// by Hardcover id, each with its first volume.
	FindSeriesByHardcoverIDs(
		ctx context.Context,
		ids []uint32,
	) (map[uint32]HeldSeries, error)
	// FirstVolumeID is the lowest-position volume of a series, 0 when it has
	// none.
	FirstVolumeID(ctx context.Context, seriesID uint32) (uint32, error)
	ApplySeriesMetadata(ctx context.Context, id uint32, m SeriesMetadata) error
	MarkSeriesRefreshed(ctx context.Context, id uint32, at time.Time) error
	// RefreshSeriesStats recomputes the stored since and rating from the
	// volumes.
	RefreshSeriesStats(ctx context.Context, id uint32) error
	// SetSeriesQualityProfile writes the series and every one of its volumes.
	SetSeriesQualityProfile(ctx context.Context, id uint32, profile string) error
	// SetSeriesMonitor stores the policy and applies it to each volume's ebook
	// slot; since is the instant "future" is measured against. It returns how
	// many volumes' ebook flag it moved.
	SetSeriesMonitor(
		ctx context.Context,
		id uint32,
		monitor string,
		since time.Time,
	) (int, error)
	// SetSeriesEdition stores the chosen (language, publisher) and re-picks
	// the ebook slot of every volume without an ebook file.
	SetSeriesEdition(
		ctx context.Context,
		id uint32,
		language, publisher string,
	) error
	DeleteSeries(
		ctx context.Context,
		id uint32,
		stat FileStat,
	) ([]uint32, error)
	// ListUpgradeCandidateAlbums returns the monitored albums whose monitored
	// tracks hold a file and that have no live record, those tracks and their
	// files loaded.
	ListUpgradeCandidateAlbums(ctx context.Context) ([]*ent.Album, error)
	// SetLiveArtistRecordReplaceMode flags the artist's newest downloading
	// discography record.
	SetLiveArtistRecordReplaceMode(
		ctx context.Context,
		artistID uint32,
		mode downloadrecord.ReplaceMode,
	) error
	// ListUpgradeCandidateBooks returns the books that hold a file of a slot no
	// live record covers, files loaded.
	ListUpgradeCandidateBooks(ctx context.Context) ([]*ent.Book, error)
	// SetLiveBookRecordReplaceMode flags the newest downloading record of one
	// book slot.
	SetLiveBookRecordReplaceMode(
		ctx context.Context,
		bookID uint32,
		kind downloadrecord.BookKind,
		mode downloadrecord.ReplaceMode,
	) error
	// ListWantedBooks returns the searchable books with at least one
	// monitored, wanted slot under the grab-failure cap and with no live
	// download record, series, editions and makers loaded.
	ListWantedBooks(ctx context.Context, maxGrabFailures uint8) ([]*ent.Book, error)
	// SetBookSlotStatus moves one slot's status from `from` to `to` and
	// writes nothing when the slot has already left `from`.
	SetBookSlotStatus(
		ctx context.Context,
		id uint32,
		kind string,
		from, to string,
	) error
	// ListEligibleBookSlotsForSync returns the standalone books whose kind slot
	// is wanted, monitored, under the failure cap and past cooldown with no
	// in-flight record for that kind, least recently searched first. A series
	// volume's ebook slot is the series' to search.
	ListEligibleBookSlotsForSync(
		ctx context.Context,
		kind string,
		maxGrabFailures uint8,
		notSearchedSince time.Time,
	) ([]*ent.Book, error)
	// ListEligibleSeriesVolumes is the same for series volumes' ebook slots,
	// series loaded.
	ListEligibleSeriesVolumes(
		ctx context.Context,
		maxGrabFailures uint8,
		notSearchedSince time.Time,
	) ([]*ent.Book, error)
	SetBookSlotLastSearchAt(
		ctx context.Context,
		id uint32,
		kind string,
		when time.Time,
	) error
	IncrementBookSlotGrabFailures(ctx context.Context, id uint32, kind string) error
	ResetBookSlotGrabFailures(ctx context.Context, id uint32, kind string) error

	// users
	FindUserByEmail(ctx context.Context, email string) (*ent.User, error)
	FindUserByID(ctx context.Context, id uint32) (*ent.User, error)
	CountUsers(ctx context.Context) (int, error)
	CreateUser(ctx context.Context, p CreateUserParams) (*ent.User, error)
	UpdateUserPassword(ctx context.Context, id uint32, hash string) error
	UpdateUser(
		ctx context.Context,
		id uint32,
		p UpdateUserParams,
	) (*ent.User, error)
	UpdateUserRole(
		ctx context.Context,
		id uint32,
		r role.Value,
	) (*ent.User, error)
	ListUsers(
		ctx context.Context,
		p ListUsersParams,
	) ([]*ent.User, int, error)
	UpdateUserUnlessLastAdmin(
		ctx context.Context,
		id uint32,
		p UpdateUserParams,
	) (*ent.User, error)
	DeleteUser(ctx context.Context, id uint32) error
	DeleteUserUnlessLastAdmin(ctx context.Context, id uint32) (int, error)

	// sessions
	CreateSession(ctx context.Context, p CreateSessionParams) (*ent.Session, error)
	FindSessionByJTI(ctx context.Context, jti string) (*ent.Session, error)
	TouchSession(ctx context.Context, jti string, when time.Time) error
	RevokeSessionByJTI(ctx context.Context, jti string, when time.Time) error
	RevokeUserSessionByID(
		ctx context.Context,
		userID, sessionID uint32,
		when time.Time,
	) (int, error)
	UserSessionExists(ctx context.Context, userID, sessionID uint32) (bool, error)
	RevokeAllUserSessions(ctx context.Context, userID uint32, when time.Time) error
	RevokeOtherUserSessions(
		ctx context.Context,
		userID uint32,
		keepJTI string,
		when time.Time,
	) error
	ListUserSessions(ctx context.Context, userID uint32) ([]*ent.Session, error)
	PurgeExpiredSessions(ctx context.Context, before time.Time) (int, error)
	TruncateSessions(ctx context.Context) error

	// api keys
	CreateAPIKey(ctx context.Context, p CreateAPIKeyParams) (*ent.ApiKey, error)
	CountAPIKeysByUser(ctx context.Context, userID uint32) (int, error)
	FindAPIKeyByHash(ctx context.Context, hash string) (*ent.ApiKey, error)
	TouchAPIKey(ctx context.Context, id uint32, at time.Time) error
	ListAPIKeysByUser(ctx context.Context, userID uint32) ([]*ent.ApiKey, error)
	DeleteAPIKeyByID(ctx context.Context, userID, keyID uint32) (int, error)
	DeleteAPIKeysByUser(ctx context.Context, userID uint32) (int, error)
	PurgeExpiredAPIKeys(ctx context.Context, before time.Time) (int, error)

	// oauth grants (apps connected to /mcp); every find loads the owner
	UpsertOAuthGrant(
		ctx context.Context,
		p UpsertOAuthGrantParams,
	) (*ent.OAuthGrant, error)
	FindOAuthGrantByAccessHash(
		ctx context.Context,
		hash string,
	) (*ent.OAuthGrant, error)
	FindOAuthGrantByRefreshHash(
		ctx context.Context,
		hash string,
	) (*ent.OAuthGrant, error)
	FindOAuthGrantByRefreshFamily(
		ctx context.Context,
		hash string,
	) (*ent.OAuthGrant, error)
	RotateOAuthGrant(
		ctx context.Context,
		id uint32,
		p RotateOAuthGrantParams,
	) (bool, error)
	ListOAuthGrantsByUser(
		ctx context.Context,
		userID uint32,
	) ([]*ent.OAuthGrant, error)
	CountOAuthGrantsByUser(ctx context.Context, userID uint32) (int, error)
	DeleteOAuthGrant(ctx context.Context, userID, id uint32) (int, error)
	DeleteOAuthGrantsByUser(ctx context.Context, userID uint32) (int, error)
	TouchOAuthGrant(ctx context.Context, id uint32, at time.Time) error
	PurgeOAuthGrants(ctx context.Context, before time.Time) (int, error)

	// torrent sessions (builtin BitTorrent engine persistence)
	// IndexerSession returns nil, nil when the indexer has none.
	IndexerSession(ctx context.Context, name string) (*ent.IndexerSession, error)
	PutIndexerSession(
		ctx context.Context,
		name string,
		p IndexerSessionParams,
	) error
	DeleteIndexerSession(ctx context.Context, name string) error

	CreateTorrentSession(
		ctx context.Context,
		p CreateTorrentSessionParams,
	) (*ent.TorrentSession, error)
	ListTorrentSessions(ctx context.Context) ([]*ent.TorrentSession, error)
	DeleteTorrentSessionByHash(ctx context.Context, infoHash string) error
	KeepTorrentDataRemoval(
		ctx context.Context,
		p TorrentDataRemovalParams,
	) error
	ListTorrentDataRemovals(
		ctx context.Context,
	) ([]*ent.TorrentDataRemoval, error)
	DeleteTorrentDataRemoval(ctx context.Context, infoHash string) error
	SetTorrentSessionPaused(
		ctx context.Context,
		infoHash string,
		paused bool,
	) error
	SetTorrentSessionName(ctx context.Context, infoHash, name string) error
	// SetTorrentSessionSource replaces a session's magnet with the .torrent
	// its metadata resolved to. A session added from a .torrent is left alone.
	SetTorrentSessionSource(
		ctx context.Context,
		infoHash string,
		torrent []byte,
	) error
	SetTorrentSessionCompleted(
		ctx context.Context,
		infoHash string,
		at time.Time,
	) error
	SetTorrentSessionSeedStopped(
		ctx context.Context,
		infoHash string,
		stopped bool,
	) error
	SetTorrentSessionUploaded(
		ctx context.Context,
		infoHash string,
		uploaded int64,
	) error
	CountTorrentSessions(ctx context.Context) (int, error)
	// ListTorrentSessionsByPathPrefix returns sessions whose save_path sits
	// under prefix. Used by the library path migration.
	ListTorrentSessionsByPathPrefix(
		ctx context.Context,
		prefix string,
	) ([]*ent.TorrentSession, error)
	SetTorrentSessionSavePath(ctx context.Context, infoHash, path string) error
	SetTorrentSessionSelection(
		ctx context.Context,
		hash, mode string,
		wanted []int,
	) error

	// invites
	CreateInvite(ctx context.Context, p CreateInviteParams) (*ent.Invite, error)
	FindInviteByTokenHash(ctx context.Context, hash string) (*ent.Invite, error)
	FindUnusedInviteForEmail(
		ctx context.Context,
		email string,
		now time.Time,
	) (*ent.Invite, error)
	ListInvites(ctx context.Context) ([]*ent.Invite, error)
	ConsumeInvite(
		ctx context.Context,
		id, userID uint32,
		when time.Time,
	) error
	RevokeInvite(ctx context.Context, id uint32, now time.Time) error

	// oidc identities
	FindOIDCIdentity(
		ctx context.Context,
		provider, subject string,
	) (*ent.OIDCIdentity, error)
	CreateOIDCIdentity(
		ctx context.Context,
		p CreateOIDCIdentityParams,
	) (*ent.OIDCIdentity, error)

	// movies
	CreateMovie(ctx context.Context, p CreateMovieParams) (*ent.Movie, error)
	FindMovieByID(ctx context.Context, id uint32) (*ent.Movie, error)
	FindMovieByTMDBID(ctx context.Context, tmdbID uint32) (*ent.Movie, error)
	FindMoviesByTMDBIDs(ctx context.Context, tmdbIDs []uint32) ([]*ent.Movie, error)
	CountMovies(ctx context.Context) (int, error)
	CountMoviesByStatus(ctx context.Context, status movie.Status) (int, error)
	// MovieFacetCounts tallies the status and monitoring facets of the movie
	// list, each against the filter applied to the other.
	MovieFacetCounts(
		ctx context.Context,
		p FilterMoviesParams,
	) (MovieFacets, error)
	MovieTMDBIndex(ctx context.Context) (map[uint32]uint32, error)
	MovieFileSummaries(
		ctx context.Context,
		movieIDs []uint32,
	) (map[uint32]MovieFileSummary, error)
	// MovieSelection lists every movie the list's filters match, unpaged,
	// with what a bulk action reads.
	MovieSelection(
		ctx context.Context,
		p FilterMoviesParams,
	) ([]MovieSelectionRow, error)
	// TVShowSelection lists every show the list's filters match, unpaged,
	// with what a bulk action reads.
	TVShowSelection(
		ctx context.Context,
		p FilterTVShowsParams,
	) ([]SeriesSelectionRow, error)
	MovieCreateTimesSince(ctx context.Context, since time.Time) ([]time.Time, error)
	// TVShowFacetCounts tallies every facet of the series list — status, type
	// and monitoring — each against the filters applied to the others.
	TVShowFacetCounts(
		ctx context.Context,
		p FilterTVShowsParams,
	) (TVShowFacets, error)
	FilterMovies(
		ctx context.Context,
		p FilterMoviesParams,
	) ([]*ent.Movie, int, error)
	ListEligibleMoviesForSync(
		ctx context.Context,
		maxGrabFailures uint8,
		notSearchedSince time.Time,
	) ([]*ent.Movie, error)
	ListWantedMovies(
		ctx context.Context,
		maxGrabFailures uint8,
	) ([]*ent.Movie, error)
	// ListUpgradeCandidateMovies returns monitored movies that already have a
	// file, with the files loaded — the feed scanner scores them to decide an
	// upgrade grab.
	ListUpgradeCandidateMovies(ctx context.Context) ([]*ent.Movie, error)
	ListMoviesStaleSince(
		ctx context.Context,
		cutoff time.Time,
	) ([]*ent.Movie, error)
	// DeleteMovie deletes the movie. A non-nil stat, here and on the other
	// title deletes, is a delete with its files: in the same transaction, each
	// file stat identifies becomes a FileRemoval and each of the title's
	// torrents a TitleTorrentRemoval.
	DeleteMovie(ctx context.Context, id uint32, stat FileStat) error
	UpdateMovie(
		ctx context.Context,
		id uint32,
		p UpdateMovieParams,
	) (*ent.Movie, error)
	UpdateMovieMetadata(
		ctx context.Context,
		id uint32,
		p UpdateMovieMetadataParams,
	) error
	UpdateMovieStatus(ctx context.Context, id uint32, status movie.Status) error
	// SetMovieTMDBID repoints a row at a different TMDB title, leaving files
	// and history in place. The caller refreshes metadata afterwards.
	SetMovieTMDBID(ctx context.Context, id, tmdbID uint32) error
	SetMovieLastSearchAt(ctx context.Context, id uint32, when time.Time) error
	SetMovieReleaseInfo(
		ctx context.Context,
		id uint32,
		info metadata.ReleaseInfo,
	) error
	IncrementMovieGrabFailures(ctx context.Context, id uint32) error
	ResetMovieGrabFailures(ctx context.Context, id uint32) error

	// RecentArrivals lists the newest limit imports across movies, series,
	// albums and books, newest first.
	RecentArrivals(ctx context.Context, limit int) ([]Arrival, error)
	// LibrarySummary counts what each of the four libraries holds, wants and
	// has on its way at now.
	LibrarySummary(ctx context.Context, now time.Time) (LibrarySummary, error)

	// movie events
	RecentActivity(
		ctx context.Context,
		f ActivityFilter,
	) (*ActivityResult, error)
	UpcomingReleases(
		ctx context.Context,
		from, to time.Time,
	) ([]*ent.Movie, error)
	ListUpcomingEpisodes(
		ctx context.Context,
		from, to time.Time,
	) ([]*ent.Episode, error)
	ListUpcomingAlbums(
		ctx context.Context,
		from, to time.Time,
	) ([]*ent.Album, error)
	ListUpcomingBooks(
		ctx context.Context,
		from, to time.Time,
	) ([]*ent.Book, error)

	// download records — used by the download manager
	CreateDownloadRecord(
		ctx context.Context,
		p CreateDownloadRecordParams,
	) (*ent.DownloadRecord, error)
	// ListMoviesForAdoption returns all movies as adoption-match candidates.
	ListMoviesForAdoption(ctx context.Context) ([]*ent.Movie, error)
	// ListTvShowsForAdoption returns all shows with seasons → episodes → media
	// files eager-loaded, for episode adoption matching.
	ListTvShowsForAdoption(ctx context.Context) ([]*ent.TVShow, error)
	ListDownloadingRecordsWithMovie(
		ctx context.Context,
	) ([]*ent.DownloadRecord, error)
	UpdateDownloadRecordStatus(
		ctx context.Context,
		id uint32,
		status downloadrecord.Status,
	) error
	// IdentifyDownloadRecord attaches the media an operator named to a
	// proposal that matched nothing, and rewrites its reason. Exactly one of
	// movieID/episodeID is non-zero; episodeIDs replaces the episodes the
	// record covers, and the anchor episodeID is always among them.
	IdentifyDownloadRecord(
		ctx context.Context,
		id, movieID, episodeID uint32,
		episodeIDs []uint32,
		scope downloadrecord.Scope,
		reason string,
	) error
	// IdentifyAlbumDownloadRecord files a proposal that matched nothing under
	// an album, and rewrites its reason.
	IdentifyAlbumDownloadRecord(
		ctx context.Context,
		id, albumID uint32,
		reason string,
	) error
	// IdentifyBookDownloadRecord files a proposal that matched nothing under
	// one slot of a book, and rewrites its reason.
	IdentifyBookDownloadRecord(
		ctx context.Context,
		id, bookID uint32,
		kind downloadrecord.BookKind,
		reason string,
	) error
	// SetDownloadRecordReplaceMode sets how the importer treats episodes
	// that already have a file for this record.
	SetDownloadRecordReplaceMode(
		ctx context.Context,
		id uint32,
		mode downloadrecord.ReplaceMode,
	) error
	// SetDownloadRecordSelection writes the resolution of a file selection:
	// state, selected file indices, and their summed size.
	SetDownloadRecordSelection(
		ctx context.Context,
		id uint32,
		state downloadrecord.SelectionState,
		files []int,
		selectedBytes int64,
	) error
	// AddDownloadRecordEpisodes links more episodes to a record; ids
	// already linked are left as they are.
	AddDownloadRecordEpisodes(
		ctx context.Context,
		id uint32,
		eps []uint32,
	) error
	// AddDownloadRecordAlbums links more albums to a pack record; ids
	// already linked are left as they are.
	AddDownloadRecordAlbums(
		ctx context.Context,
		id uint32,
		albumIDs []uint32,
	) error
	// ListPendingSelectionRecords returns records awaiting file-selection
	// resolution, with episode context, album, pack albums and artist
	// eager-loaded.
	ListPendingSelectionRecords(ctx context.Context) ([]*ent.DownloadRecord, error)
	// FailDownloadRecord finalizes a record whose torrent already exists in
	// the client (unlike FailHeldDownloadRecord, no held-state precondition).
	FailDownloadRecord(ctx context.Context, id uint32, reason string) error
	// GetStats builds the admin stats report over the last days days.
	GetStats(ctx context.Context, days int, now time.Time) (Stats, error)
	// ArtistCoverAlbums lists an artist's released albums, newest first.
	ArtistCoverAlbums(ctx context.Context, artistID uint32) ([]uint32, error)
	ListImportingDownloadRecords(ctx context.Context) ([]*ent.DownloadRecord, error)
	FindHeldAlbumRecord(
		ctx context.Context,
		id uint32,
	) (*ent.DownloadRecord, error)
	FindImportingDownloadRecordByID(
		ctx context.Context,
		id uint32,
	) (*ent.DownloadRecord, error)
	FindDownloadRecordByID(
		ctx context.Context,
		id uint32,
	) (*ent.DownloadRecord, error)
	HoldDownloadRecord(
		ctx context.Context,
		id uint32,
		reasons []schema.HoldReason,
	) error
	FindHeldDownloadRecordByID(
		ctx context.Context,
		id uint32,
	) (*ent.DownloadRecord, error)
	// HoldDownloadingRecord holds a downloading record (filtered on that
	// status) and reports whether it did.
	HoldDownloadingRecord(
		ctx context.Context,
		id uint32,
		reasons []schema.HoldReason,
	) (bool, error)
	// ListHeldRecordsByCheck returns the held records whose every reason is
	// check.
	ListHeldRecordsByCheck(
		ctx context.Context,
		check string,
	) ([]*ent.DownloadRecord, error)
	SetHeldRecordReasons(
		ctx context.Context,
		id uint32,
		reasons []schema.HoldReason,
	) error
	// ReleaseLocatedRecord moves a held record to importing from savePath and
	// reports whether it did.
	ReleaseLocatedRecord(
		ctx context.Context,
		id uint32,
		savePath string,
	) (bool, error)
	ReleaseHeldDownloadRecord(
		ctx context.Context,
		id uint32,
		tracks, folders map[string]uint32,
	) error
	// ListHeldRecordsFromOtherBuilds returns the held records another build
	// held, or that carry no build.
	ListHeldRecordsFromOtherBuilds(
		ctx context.Context,
		build string,
	) ([]*ent.DownloadRecord, error)
	// ReverifyHeldDownloadRecord moves a held record to importing with
	// verification on, keeping the reasons it was held for, and reports
	// whether it did.
	ReverifyHeldDownloadRecord(
		ctx context.Context,
		id uint32,
		heldBuild string,
		reasons []schema.HoldReason,
	) (bool, error)
	// RecordTargetHasFile reports whether the title a record imports into
	// holds a present file.
	RecordTargetHasFile(
		ctx context.Context,
		id uint32,
		bookKind downloadrecord.BookKind,
	) (bool, error)
	FailHeldDownloadRecord(
		ctx context.Context,
		id uint32,
		why downloadrecord.RejectedReason,
		reason string,
		requeue bool,
	) error
	RejectDownloadingRecord(
		ctx context.Context,
		id uint32,
		why downloadrecord.RejectedReason,
		reason string,
	) error
	RejectCancelledRecord(ctx context.Context, id uint32, reason string) error
	ListDownloadingAlbumRecords(ctx context.Context) ([]*ent.DownloadRecord, error)
	RecordImportSuccess(ctx context.Context, p RecordImportSuccessParams) error
	RecordEpisodeImportSuccess(
		ctx context.Context,
		p RecordEpisodeImportSuccessParams,
	) error
	// CompleteSeasonPackRecord completes a season pack's record and settles
	// the episodes it still holds in flight.
	CompleteSeasonPackRecord(ctx context.Context, recordID uint32) error
	RecordBookImportSuccess(
		ctx context.Context,
		p RecordBookImportSuccessParams,
	) error
	RecordAlbumImportSuccess(
		ctx context.Context,
		p RecordAlbumImportSuccessParams,
	) error
	// CompletePackRecord completes a discography pack's record and returns
	// the linked albums it did not fill to wanted.
	CompletePackRecord(
		ctx context.Context,
		recordID uint32,
		unmatchedAlbumIDs []uint32,
	) error
	RecordImportFailure(ctx context.Context, p RecordImportFailureParams) error
	RetryFailedDownloadRecord(ctx context.Context, id uint32) error
	// RejectedReleases is the blocklist the automatic grab paths filter on
	// and a manual search marks: the releases blocked, per item.
	RejectedReleases(ctx context.Context) (*ReleaseBlocklist, error)
	ListBlockedDownloadRecords(
		ctx context.Context,
		limit, offset uint32,
	) ([]*ent.DownloadRecord, uint32, error)
	BlockDownloadRecord(ctx context.Context, id uint32) error
	UnblockDownloadRecord(ctx context.Context, id uint32) error
	SetDownloadRecordSavePath(ctx context.Context, id uint32, path string) error
	// ReplaceDownloadRecord files the release taking over from a stalled one
	// and refuses the stalled one in the same transaction.
	ReplaceDownloadRecord(
		ctx context.Context,
		old StalledRecord,
		p CreateDownloadRecordParams,
		byHand bool,
	) (*ent.DownloadRecord, error)
	RefuseStalledRecord(ctx context.Context, old StalledRecord) error
	OweTorrentRemoval(ctx context.Context, clientName, hash string) error
	ListStallableRecords(ctx context.Context) ([]*ent.DownloadRecord, error)
	ClientFinishedGrabSince(
		ctx context.Context,
		client string,
		at time.Time,
	) (bool, error)
	FindStallableRecord(
		ctx context.Context,
		id uint32,
	) (*ent.DownloadRecord, error)
	OtherDownloadInFlight(
		ctx context.Context,
		rec *ent.DownloadRecord,
	) (bool, error)
	RecordTitleHoldsFile(
		ctx context.Context,
		rec *ent.DownloadRecord,
	) (bool, error)
	SetReplaceSearchedAt(ctx context.Context, id uint32, at time.Time) error
	TorrentHashesInUse(
		ctx context.Context,
		hashes []string,
	) (map[string]struct{}, error)
	SetDownloadRecordIdle(
		ctx context.Context,
		id uint32,
		progressBytes int64,
		idleSeconds uint32,
	) error
	CountLiveDownloadRecords(ctx context.Context) (int, error)
	// ListDownloadRecordsByPathPrefix returns records whose save_path sits
	// under prefix. Used by the library path migration.
	ListDownloadRecordsByPathPrefix(
		ctx context.Context,
		prefix string,
	) ([]*ent.DownloadRecord, error)
	DeleteCompletedDownloadRecordsBefore(
		ctx context.Context,
		cutoff time.Time,
		keepHashes []string,
	) (int, error)
	DeleteFailedDownloadRecordsBefore(
		ctx context.Context,
		cutoff time.Time,
		keepHashes []string,
	) (int, error)
	ListActiveDownloadRecords(ctx context.Context) ([]*ent.DownloadRecord, error)
	FindActiveDownloadRecordByID(
		ctx context.Context,
		id uint32,
	) (*ent.DownloadRecord, error)
	FindLiveDownloadRecordByHash(
		ctx context.Context,
		hash string,
	) (*ent.DownloadRecord, error)
	// VideoHasLiveRecord reports whether a download for the movie, or for
	// any of the episodes, is in flight. A zero movieID names no movie.
	VideoHasLiveRecord(
		ctx context.Context,
		movieID uint32,
		episodeIDs []uint32,
	) (bool, error)
	FindWidenableDownloadRecordByHash(
		ctx context.Context,
		hash string,
	) (*ent.DownloadRecord, error)
	FindImportedDownloadRecordByHash(
		ctx context.Context,
		hash string,
	) (*ent.DownloadRecord, error)
	ImportedTorrentTimes(
		ctx context.Context,
		hashes []string,
	) (map[string]time.Time, error)
	// FindSeedingDownloadRecord returns the newest completed record that
	// carried a file for the movie, or for the episode — any record whose
	// episodes include it — and still names a torrent hash and a download
	// client. Nil when there is none.
	FindSeedingDownloadRecord(
		ctx context.Context,
		movieID, episodeID uint32,
	) (*ent.DownloadRecord, error)
	// ListReleaseGrabs returns the records grabbed for the movie, or for any
	// episode of the show — set exactly one id — whose torrent hash is one of
	// hashes or whose title equals one of titles ignoring case. Adoption
	// proposals (pending, dismissed) were never grabbed and are left out.
	// Only title, torrent_hash and create_time are loaded.
	ListReleaseGrabs(
		ctx context.Context,
		movieID, showID uint32,
		hashes, titles []string,
	) ([]*ent.DownloadRecord, error)
	ListDownloadHistory(
		ctx context.Context,
		limit int,
		cursor string,
	) (*DownloadHistoryResult, error)
	// FindDownloadHistoryEntry is one history row by record id, NotFound
	// unless the record is terminal.
	FindDownloadHistoryEntry(
		ctx context.Context,
		id uint32,
	) (*ent.DownloadRecord, error)
	// ShownDownloadRecordIDs reports which of ids Activity still shows, in
	// its queue or its history.
	ShownDownloadRecordIDs(
		ctx context.Context,
		ids []uint32,
	) (map[uint32]struct{}, error)
	DeleteDownloadRecord(ctx context.Context, id uint32) error
	DeleteAllCompletedDownloadRecords(
		ctx context.Context,
		keepHashes []string,
	) (int, error)
	SettleMovieAfterDownload(ctx context.Context, movieID uint32) error
	RevertOrphanedDownloadingEpisodes(ctx context.Context) (int, error)
	RevertOrphanedDownloadingAlbumsAndBooks(ctx context.Context) (int, error)
	SyncDownloadStateForRecord(
		ctx context.Context,
		recordID uint32,
		paused bool,
	) error
	// SettleOwnerlessRecords dismisses the in-flight records a deleted title
	// left behind and returns how many.
	SettleOwnerlessRecords(ctx context.Context) (int, error)
	ListTitleTorrentRemovals(
		ctx context.Context,
	) ([]*ent.TitleTorrentRemoval, error)
	DeleteTitleTorrentRemoval(ctx context.Context, id uint32) error
	ListFileRemovals(
		ctx context.Context,
		afterID uint32,
		limit int,
	) ([]*ent.FileRemoval, error)
	ListFileRemovalPaths(ctx context.Context) ([]string, error)
	ListFileRemovalsByPathPrefix(
		ctx context.Context,
		prefix string,
	) ([]*ent.FileRemoval, error)
	UpdateFileRemovalPath(ctx context.Context, id uint32, path string) error
	DeleteFileRemovals(ctx context.Context, ids []uint32) error
	ListMediaFilePathsFrom(ctx context.Context, prefix string) ([]string, error)
	// PlacingSince reports whether an import that began after since may be
	// placing a file whose row is not written yet.
	PlacingSince(ctx context.Context, since time.Time) (bool, error)
	// OwnedTorrentHashes returns, among hashes, those a record filed under a
	// title names.
	OwnedTorrentHashes(
		ctx context.Context,
		hashes []string,
	) (map[string]struct{}, error)
	// DeleteDismissedDownloadRecords deletes the dismissed records whose
	// torrent is not in keepHashes.
	DeleteDismissedDownloadRecords(
		ctx context.Context,
		keepHashes []string,
	) (int, error)
	// AllDownloadRecordHashes returns the set of non-empty torrent hashes
	// across every record. The adoption pass uses it to skip already-tracked
	// torrents.
	AllDownloadRecordHashes(ctx context.Context) (map[string]struct{}, error)
	// DownloadRecordsByHash maps each given torrent hash some record holds to
	// the newest such record's title and library title. The builtin torrent
	// list reads it for its tracked flag, the release a torrent is for and
	// the page it links to.
	DownloadRecordsByHash(
		ctx context.Context,
		hashes []string,
	) (map[string]TorrentRecord, error)
	ListPendingDownloadRecords(
		ctx context.Context,
		limit, offset uint32,
	) ([]*ent.DownloadRecord, uint32, error)

	// ReportChange records a provider change waiting on an admin: a new one
	// is pending, a pending one takes the new fingerprint and payload, and a
	// kept one stays kept for the same fingerprint and is pending again for
	// another.
	ReportChange(
		ctx context.Context,
		owner ChangeOwner,
		kind metadatachange.Kind,
		fingerprint string,
		payload map[string]any,
	) error
	// ClearChange forgets the owner's changes of these kinds, pending or
	// kept: the condition is gone, so its coming back is a new change.
	ClearChange(
		ctx context.Context,
		owner ChangeOwner,
		kinds ...metadatachange.Kind,
	) error
	// ListChanges pages the pending changes, newest first, owners loaded
	// (an album with its artist).
	ListChanges(
		ctx context.Context,
		f ChangeFilter,
		limit, offset uint32,
	) ([]*ent.MetadataChange, uint32, error)
	CountChanges(ctx context.Context) (ChangeCounts, error)
	// FindChange loads one change, pending or kept, with its owner.
	FindChange(ctx context.Context, id uint32) (*ent.MetadataChange, error)
	// KeepChange marks a pending change kept; not found when there is no
	// pending change with that id.
	KeepChange(ctx context.Context, id uint32) error
	DeleteChange(ctx context.Context, id uint32) error

	// RepointAlbum moves the album to another release group. Another album
	// already on that group is dropped when nothing was done with it (its id
	// is returned), else ErrAlbumInUse and nothing changes.
	RepointAlbum(ctx context.Context, id uint32, mbid string) (uint32, error)
	// RepointArtist moves the artist to another MusicBrainz artist. When the
	// library already holds that one, every album listed under this artist
	// is handed to it and this artist is deleted. It returns the id of the
	// artist that remains.
	RepointArtist(ctx context.Context, id uint32, mbid string) (uint32, error)
	// DeleteAlbumTracks deletes these tracks of the album; their files stay
	// on disk, untracked. An album left with no monitored track goes
	// unmonitored with every track monitored, as a re-hydration does.
	DeleteAlbumTracks(ctx context.Context, albumID uint32, ids []uint32) error
	// DeleteStalePendingAdoptions prunes pending proposals for a client whose
	// torrent_hash is absent from its current managed torrents (liveHashes).
	DeleteStalePendingAdoptions(
		ctx context.Context,
		clientName string,
		liveHashes []string,
	) (int, error)
	// DeleteOrphanedPendingAdoptions prunes pending proposals whose client is
	// not among clientNames (the enabled download clients); every one when
	// clientNames is empty.
	DeleteOrphanedPendingAdoptions(
		ctx context.Context,
		clientNames []string,
	) (int, error)
	FindPendingDownloadRecordByID(
		ctx context.Context,
		id uint32,
	) (*ent.DownloadRecord, error)
	// DeletePendingDownloadRecord drops one pending proposal, reporting whether
	// a row matched. Deleting frees the torrent's hash for the adoption sweep;
	// dismissing it does not.
	DeletePendingDownloadRecord(ctx context.Context, id uint32) (bool, error)
	// LatestImportedRecordForMovie returns the newest completed, hash-carrying
	// record of a movie (file-delete uses it to remove the source torrent).
	// NotFound when none. LatestImportedRecordForEpisode is the episode twin,
	// over every record covering the episode.
	LatestImportedRecordForMovie(
		ctx context.Context,
		movieID uint32,
	) (*ent.DownloadRecord, error)
	LatestImportedRecordForEpisode(
		ctx context.Context,
		episodeID uint32,
	) (*ent.DownloadRecord, error)

	// media files — used by the library importer
	CreateMediaFile(
		ctx context.Context,
		p CreateMediaFileParams,
	) (*ent.MediaFile, error)
	// ReplaceMediaFile writes the new row and deletes oldIDs in one
	// transaction; it touches no file.
	ReplaceMediaFile(
		ctx context.Context,
		oldIDs []uint32,
		p CreateMediaFileParams,
	) (*ent.MediaFile, error)
	// FindMediaFileByID returns one MediaFile by ID, or ent NotFound.
	FindMediaFileByID(ctx context.Context, id uint32) (*ent.MediaFile, error)
	// FindMediaFileByEpisodeID returns the MediaFile owned by an episode (at
	// most one), or ent NotFound when it has none.
	FindMediaFileByEpisodeID(
		ctx context.Context,
		episodeID uint32,
	) (*ent.MediaFile, error)
	// MovieHasMediaFile reports whether the movie identified by tmdbID has at
	// least one MediaFile row whose file is not missing. Returns (false, nil)
	// when the movie row itself is absent.
	MovieHasMediaFile(ctx context.Context, tmdbID uint32) (bool, error)
	// ListAllMediaFilesWithOwners returns every MediaFile row with its owning
	// movie and episode eagerly loaded. Used by drift_check, which needs to
	// tell movie-owned, episode-owned and orphaned rows apart.
	ListAllMediaFilesWithOwners(ctx context.Context) ([]*ent.MediaFile, error)
	// ListMediaFilesByMovieID returns every MediaFile attached to the given
	// movie. Empty slice (no error) when the movie has no files.
	ListMediaFilesByMovieID(
		ctx context.Context,
		movieID uint32,
	) ([]*ent.MediaFile, error)
	// ListMediaFilesByBook returns the MediaFiles filling one slot (ebook or
	// audiobook) of a book. Empty slice (no error) when the slot has none.
	ListMediaFilesByBook(
		ctx context.Context,
		bookID uint32,
		kind mediafile.BookKind,
	) ([]*ent.MediaFile, error)
	// ClearMediaFilesMissing clears missing_since and missing_confirmed_at for
	// the given rows in one UPDATE.
	ClearMediaFilesMissing(ctx context.Context, ids []uint32) error
	// MarkMediaFileMissing stamps missing_since, reporting true only when this
	// call set it — the first drift tick that could not stat the file.
	MarkMediaFileMissing(ctx context.Context, id uint32) (bool, error)
	// ConfirmMediaFileMissing stamps missing_confirmed_at, keeping an earlier
	// stamp.
	ConfirmMediaFileMissing(ctx context.Context, id uint32) error
	// HoldsOtherFile reports whether the owner of a row loaded with its owner
	// edges has another file on disk in the same place: the movie, the episode,
	// the track or the book slot.
	HoldsOtherFile(ctx context.Context, row *ent.MediaFile) (bool, error)
	// ListMissingFiles returns one page of the rows confirmed missing, oldest
	// confirmation first, and how many there are. Owners carry the names a
	// title needs.
	ListMissingFiles(
		ctx context.Context,
		limit, offset int,
	) ([]*ent.MediaFile, int, error)
	// ForgetMediaFile removes a row loaded with its owner edges and stops
	// monitoring what it belongs to, in one transaction.
	ForgetMediaFile(ctx context.Context, row *ent.MediaFile) error
	// CountMovieMediaFiles / CountEpisodeMediaFiles split the shared
	// media_files table by owner, so the path migration can tell "this root
	// holds nothing because the library is empty" apart from "…because the
	// configured root no longer matches the stored paths".
	CountMovieMediaFiles(ctx context.Context) (int, error)
	CountEpisodeMediaFiles(ctx context.Context) (int, error)
	// ListMediaFilesByPathPrefix returns every MediaFile whose path sits under
	// prefix, ordered by path. Used by the library path migration.
	ListMediaFilesByPathPrefix(
		ctx context.Context,
		prefix string,
	) ([]*ent.MediaFile, error)
	// ListUnprobedMediaFiles returns up to limit movie and episode rows that
	// have never been probed (probed_at IS NULL), oldest-first, for the
	// media-probe backfill job to work through.
	ListUnprobedMediaFiles(ctx context.Context, limit int) ([]*ent.MediaFile, error)
	// StampMediaFileProbe records a probe attempt's result. A nil info
	// (failed probe) still sets probed_at, so ListUnprobedMediaFiles never
	// re-selects it.
	StampMediaFileProbe(
		ctx context.Context,
		id uint32,
		path string,
		info *ffmpeg.Info,
	) error
	// ListUnmeasuredTrackFiles returns up to limit track rows whose bit depth
	// and sample rate were never read (sample_rate IS NULL), oldest-first.
	ListUnmeasuredTrackFiles(
		ctx context.Context,
		limit int,
	) ([]*ent.MediaFile, error)
	// StampTrackFileAudio records what a probe measured of a track file;
	// zeros (a lossy file, a failed probe) still take the row off the list.
	StampTrackFileAudio(
		ctx context.Context,
		id uint32,
		bitDepth uint8,
		sampleRate uint32,
	) error
	// UpdateMediaFilePath rewrites a MediaFile's path (used by rename).
	UpdateMediaFilePath(ctx context.Context, id uint32, path string) error
	// DeleteMediaFile removes a MediaFile row and leaves owners untouched.
	DeleteMediaFile(ctx context.Context, id uint32) error
	// DeleteMediaFileAndRevertMovie removes the MediaFile row and sets the
	// owning movie's status back to "wanted" in a single transaction.
	DeleteMediaFileAndRevertMovie(
		ctx context.Context,
		mediaFileID, movieID uint32,
	) error
	// DeleteMediaFileAndRevertAlbum removes a track's MediaFile row and, once
	// a monitored track holds no file, moves its album from available to
	// wanted, atomically.
	DeleteMediaFileAndRevertAlbum(
		ctx context.Context,
		mediaFileID, albumID uint32,
	) error
	// RevertIncompleteAlbum moves the album from available to wanted once one
	// of its monitored tracks holds no file. Call it after the file rows are
	// deleted.
	RevertIncompleteAlbum(ctx context.Context, id uint32) error
	// DeleteMediaFileAndRevertBookSlot removes a book's MediaFile row and, once
	// the slot holds no file, moves it from available to wanted, atomically.
	DeleteMediaFileAndRevertBookSlot(
		ctx context.Context,
		mediaFileID, bookID uint32,
		kind mediafile.BookKind,
	) error
	// DeleteMediaFileAndRevertEpisode is the episode twin of
	// DeleteMediaFileAndRevertMovie.
	DeleteMediaFileAndRevertEpisode(
		ctx context.Context,
		mediaFileID, episodeID uint32,
	) error
	// UpdateMediaFileAfterTranscode writes a transcode's outcome onto the file
	// it replaced in place, restamping the probe columns from the encode's own
	// probe so the row never scores off a release name it no longer describes.
	UpdateMediaFileAfterTranscode(
		ctx context.Context,
		id uint32,
		path string,
		size, sizeBefore int64,
		format string,
		probe *ffmpeg.Info,
	) error

	// transcode jobs
	// CreateTranscodeJob queues a transcode for mediaFileID, or returns the
	// job already queued/running for that file instead of duplicating it.
	CreateTranscodeJob(
		ctx context.Context,
		mediaFileID uint32,
	) (*ent.TranscodeJob, error)
	// ClaimNextTranscodeJob atomically moves the oldest queued job to
	// running, bumping attempts and stamping started_at, with the media
	// file's owner chain loaded. (nil, nil) when nothing is queued.
	ClaimNextTranscodeJob(ctx context.Context) (*ent.TranscodeJob, error)
	// CompleteTranscodeJob marks id succeeded with the before/after sizes,
	// finished_at, and clears any error left from earlier attempts.
	CompleteTranscodeJob(
		ctx context.Context,
		id uint32,
		sizeBefore, sizeAfter int64,
	) error
	// FailTranscodeJob records a failed attempt: non-terminal returns the job
	// to queued with the error recorded; terminal marks it failed with
	// finished_at stamped.
	FailTranscodeJob(
		ctx context.Context,
		id uint32,
		reason string,
		terminal bool,
	) error
	// DeferTranscodeJob returns id to the queue with a deadline before which
	// no claim may take it, walking attempts back by one and clearing
	// started_at — a deferral is not an attempt.
	DeferTranscodeJob(ctx context.Context, id uint32, until time.Time) error
	// RejectTranscodeJob parks id as rejected: the encode verified as worse
	// than or broken relative to its source. Terminal like a failed job, but
	// it also records both sizes.
	RejectTranscodeJob(
		ctx context.Context,
		id uint32,
		reason string,
		sizeBefore, sizeAfter int64,
	) error
	// MarkTranscodeJobCanceled cancels a queued or running job, stamping
	// finished_at. ErrTranscodeJobNotCancelable otherwise.
	MarkTranscodeJobCanceled(ctx context.Context, id uint32) error
	// RetryTranscodeJob resets a failed or rejected job back to queued with
	// attempts, error and finished_at all cleared. ErrTranscodeJobNotRetryable
	// otherwise.
	RetryTranscodeJob(ctx context.Context, id uint32) error
	// ResetRunningTranscodeJobs bulk-reverts every running job back to
	// queued — restart-safety for a worker that died mid-transcode.
	ResetRunningTranscodeJobs(ctx context.Context) (int, error)
	// ListTranscodeJobs returns up to limit jobs newest-first with each
	// job's media file and owner chain loaded.
	ListTranscodeJobs(ctx context.Context, limit int) ([]*ent.TranscodeJob, error)
	// ListMediaFilesWithTranscodeOwners returns every MediaFile with its
	// owner chain loaded — the transcode scan's candidate set. A file
	// holding a rejected job is excluded until it is retried.
	ListMediaFilesWithTranscodeOwners(ctx context.Context) ([]*ent.MediaFile, error)

	// bulk-import scans
	CreateImportScan(
		ctx context.Context,
		p CreateImportScanParams,
	) (*ent.ImportScan, error)
	FindImportScan(ctx context.Context, id uint32) (*ent.ImportScan, error)
	// FindOpenImportScanForSource returns the oldest awaiting_review scan for
	// sourcePath, or ent NotFound.
	FindOpenImportScanForSource(
		ctx context.Context,
		sourcePath string,
	) (*ent.ImportScan, error)
	ListImportScans(
		ctx context.Context,
		offset, limit uint32,
	) ([]*ent.ImportScan, uint32, error)
	UpdateImportScanStatus(
		ctx context.Context,
		id uint32,
		status importscan.Status,
		opts UpdateScanStatusOpts,
	) error
	IncrementImportScanProgress(
		ctx context.Context,
		id uint32,
		processedDelta int,
	) error
	CountActiveImportScans(ctx context.Context) (uint32, error)
	DeleteImportScan(ctx context.Context, id uint32) error
	AbortInflightImportScans(ctx context.Context, reason string) (uint32, error)

	// bulk-import scan files
	BulkCreateImportScanFiles(
		ctx context.Context,
		scanID uint32,
		files []CreateImportScanFileParams,
	) error
	FilterImportScanFiles(
		ctx context.Context,
		p FilterImportScanFilesParams,
	) ([]*ent.ImportScanFile, uint32, error)
	// FindImportScanFile returns the file with fileID scoped to scanID, or an
	// ent NotFound error when no such row exists under that scan.
	FindImportScanFile(
		ctx context.Context,
		scanID, fileID uint32,
	) (*ent.ImportScanFile, error)
	// UpdateImportScanFileDecision records a decision on the file with fileID
	// under scanID, and reports ErrImportScanFileNotFound — without writing
	// anything — when no such row exists under that scan.
	UpdateImportScanFileDecision(
		ctx context.Context,
		scanID, fileID uint32,
		decision importscanfile.Decision,
		tmdbID *uint32,
	) error
	// BulkUpdateImportScanFileDecisions applies one decision across a scan,
	// narrowed by classification and/or an explicit id list, returning the
	// number of rows changed. An empty classification and no ids means every
	// file in the scan.
	BulkUpdateImportScanFileDecisions(
		ctx context.Context,
		scanID uint32,
		decision importscanfile.Decision,
		classification importscanfile.Classification,
		ids []uint32,
	) (int, error)
	UpdateImportScanFileOutcome(
		ctx context.Context,
		id uint32,
		outcome importscanfile.Outcome,
		opts UpdateScanFileOutcomeOpts,
	) error
	ListImportScanFilesForCommit(
		ctx context.Context,
		scanID uint32,
	) ([]*ent.ImportScanFile, error)
	// ListPendingImportScanFilePaths returns the source_path of every
	// ImportScanFile attached to a scan whose status is still
	// "awaiting_review". Used by the orphan_scan dedup gate.
	ListPendingImportScanFilePaths(ctx context.Context) ([]string, error)

	// book import scans (import_scan_book children)
	BulkCreateImportScanBooks(
		ctx context.Context,
		scanID uint32,
		books []CreateImportScanBookParams,
	) error
	BookHardcoverIndex(ctx context.Context, kind string) (map[uint32]uint32, error)
	ListImportScanBooksForCommit(
		ctx context.Context,
		scanID uint32,
	) ([]*ent.ImportScanBook, error)
	BulkUpdateImportScanBookDecisions(
		ctx context.Context,
		scanID uint32,
		decision importscanbook.Decision,
		classification importscanbook.Classification,
		ids []uint32,
	) (int, error)
	ListImportScanBooks(
		ctx context.Context,
		p ListImportScanBooksParams,
	) ([]*ent.ImportScanBook, uint32, error)
	FindImportScanBook(
		ctx context.Context,
		scanID, bookID uint32,
	) (*ent.ImportScanBook, error)
	// UpdateImportScanBookDecision reports ErrImportScanBookNotFound when
	// bookID is unknown or belongs to another scan.
	UpdateImportScanBookDecision(
		ctx context.Context,
		scanID, bookID uint32,
		decision importscanbook.Decision,
		hardcoverID *uint32,
	) error
	UpdateImportScanBookOutcome(
		ctx context.Context,
		id uint32,
		outcome importscanbook.Outcome,
		opts UpdateScanBookOutcomeOpts,
	) error
	// MarkBookSlotAvailable monitors the slot and marks it available; kind is
	// "ebook" or "audiobook".
	MarkBookSlotAvailable(ctx context.Context, bookID uint32, kind string) error

	// series import scans (import_scan_show children)
	ListPendingImportScanShowFolders(ctx context.Context) ([]string, error)
	BulkCreateImportScanShows(
		ctx context.Context,
		scanID uint32,
		shows []CreateImportScanShowParams,
	) error
	ListImportScanShows(
		ctx context.Context,
		p ListImportScanShowsParams,
	) ([]*ent.ImportScanShow, uint32, error)
	FindImportScanShow(
		ctx context.Context,
		scanID, showID uint32,
	) (*ent.ImportScanShow, error)
	// UpdateImportScanShowDecision records a decision on the show with showID
	// under scanID, and reports ErrImportScanShowNotFound — without writing
	// anything — when no such row exists under that scan.
	UpdateImportScanShowDecision(
		ctx context.Context,
		scanID, showID uint32,
		decision importscanshow.Decision,
		tvdbID *uint32,
	) error
	// BulkUpdateImportScanShowDecisions is the per-show counterpart of
	// BulkUpdateImportScanFileDecisions.
	BulkUpdateImportScanShowDecisions(
		ctx context.Context,
		scanID uint32,
		decision importscanshow.Decision,
		classification importscanshow.Classification,
		ids []uint32,
	) (int, error)
	ListImportScanShowsForCommit(
		ctx context.Context,
		scanID uint32,
	) ([]*ent.ImportScanShow, error)
	UpdateImportScanShowOutcome(
		ctx context.Context,
		id uint32,
		outcome importscanshow.Outcome,
		opts UpdateScanShowOutcomeOpts,
	) error
	ListAllEpisodeMediaFilePaths(ctx context.Context) ([]string, error)

	// music import scans (import_scan_album children)
	ListPendingImportScanAlbumFolders(ctx context.Context) ([]string, error)
	BulkCreateImportScanAlbums(
		ctx context.Context,
		scanID uint32,
		albums []CreateImportScanAlbumParams,
	) error
	ListImportScanAlbumsForCommit(
		ctx context.Context,
		scanID uint32,
	) ([]*ent.ImportScanAlbum, error)
	ListImportScanAlbums(
		ctx context.Context,
		p ListImportScanAlbumsParams,
	) ([]*ent.ImportScanAlbum, uint32, error)
	FindImportScanAlbum(
		ctx context.Context,
		scanID, albumID uint32,
	) (*ent.ImportScanAlbum, error)
	// UpdateImportScanAlbumDecision reports ErrImportScanAlbumNotFound when
	// albumID is unknown or belongs to another scan.
	UpdateImportScanAlbumDecision(
		ctx context.Context,
		scanID, albumID uint32,
		decision importscanalbum.Decision,
		releaseGroupMBID *string,
	) error
	UpdateImportScanAlbumOutcome(
		ctx context.Context,
		id uint32,
		outcome importscanalbum.Outcome,
		opts UpdateScanAlbumOutcomeOpts,
	) error
	BulkUpdateImportScanAlbumDecisions(
		ctx context.Context,
		scanID uint32,
		decision importscanalbum.Decision,
		classification importscanalbum.Classification,
		ids []uint32,
	) (int, error)
	// AlbumMBIDIndex maps release-group mbid to album id.
	AlbumMBIDIndex(ctx context.Context) (map[string]uint32, error)
	// AlbumIDsByMBID maps each release-group mbid that is a library album to its id.
	AlbumIDsByMBID(ctx context.Context, mbids []string) (map[string]uint32, error)
	// IsAlbumMonitoredByMBID reports whether a library album with this
	// release-group mbid exists and is monitored with none of its tracks cut.
	IsAlbumMonitoredByMBID(ctx context.Context, mbid string) (bool, error)
	// IsTrackWantedOrHeldByMBID reports whether a library track with this
	// recording mbid holds a file on disk, or is monitored on a monitored album.
	IsTrackWantedOrHeldByMBID(ctx context.Context, mbid string) (bool, error)
	// FindAlbumByMBID returns nil, nil on a miss; tracks are eager-loaded
	// (disc, then position) with their media files.
	FindAlbumByMBID(ctx context.Context, mbid string) (*ent.Album, error)
	// AdoptAlbumFiles attaches existing files to the album's tracks in one
	// transaction and marks the album available only when every monitored
	// track is covered; otherwise an available album goes back to wanted.
	AdoptAlbumFiles(
		ctx context.Context,
		albumID uint32,
		files []AdoptAlbumFile,
	) error

	// tv shows / seasons / episodes
	CreateTVShow(ctx context.Context, p CreateTVShowParams) (*ent.TVShow, error)
	FindTVShowByID(ctx context.Context, id uint32) (*ent.TVShow, error)
	FindTVShowByTVDBID(ctx context.Context, tvdbID uint32) (*ent.TVShow, error)
	// TVShowForEpisode returns the show owning episodeID, with every season
	// and its episodes eager-loaded — the tree a selective-download keep-set
	// resolution matches a torrent's file names back to episode rows against.
	TVShowForEpisode(ctx context.Context, episodeID uint32) (*ent.TVShow, error)
	ListTVShows(ctx context.Context, offset, limit uint32) ([]*ent.TVShow, error)
	ListTVShowsStaleSince(
		ctx context.Context,
		cutoff time.Time,
	) ([]*ent.TVShow, error)
	CountTVShows(ctx context.Context) (int, error)
	CountTVShowsByStatus(
		ctx context.Context,
		status tvshow.SeriesStatus,
	) (int, error)
	UpdateTVShow(
		ctx context.Context,
		id uint32,
		p UpdateTVShowParams,
	) (*ent.TVShow, error)
	UpdateTVShowMetadata(
		ctx context.Context,
		id uint32,
		p UpdateTVShowMetadataParams,
	) error
	SetTVShowRefreshedAt(ctx context.Context, id uint32, when time.Time) error
	// FilterTVShows applies filter, sort and page in SQL and returns the page's
	// shows without their season/episode tree, plus the per-show episode
	// rollup the list view renders in its place.
	FilterTVShows(
		ctx context.Context,
		p FilterTVShowsParams,
	) ([]*ent.TVShow, map[uint32]EpisodeCounts, uint32, error)
	// SetTVShowTVDBID repoints a row at a different TVDB show. The episode tree
	// still describes the old show until the caller reconciles it.
	SetTVShowTVDBID(ctx context.Context, id, tvdbID uint32) error
	// DetachEpisodeMediaFiles clears the episode edge on every media file under
	// the show and returns the detached rows, each carrying its former episode
	// and season so the caller can re-match by number.
	DetachEpisodeMediaFiles(
		ctx context.Context,
		showID uint32,
	) ([]*ent.MediaFile, error)
	AttachMediaFileToEpisode(
		ctx context.Context,
		mediaFileID, episodeID uint32,
	) error
	ReconcileEpisodes(
		ctx context.Context,
		showID uint32,
		seasons []SeasonSeed,
		keepHeld bool,
	) ([]UnlistedEpisode, error)
	// DeleteUnlistedEpisodes deletes these episodes of the show, their files
	// left on disk, untracked, and then those of the given seasons left with
	// no episode.
	DeleteUnlistedEpisodes(
		ctx context.Context,
		showID uint32,
		episodeIDs []uint32,
		seasons []uint16,
	) error
	DeleteTVShow(ctx context.Context, id uint32, stat FileStat) error
	SetSeasonMonitored(ctx context.Context, id uint32, monitored bool) error
	TVShowTVDBIndex(ctx context.Context) (map[uint32]uint32, error)
	ListMediaFilesForDrift(
		ctx context.Context,
		afterID uint32,
		limit int,
		skip ...LibraryRoot,
	) ([]DriftRow, error)
	// ListReplacedMissingFiles returns the rows confirmed missing whose owner
	// holds another file in that place, leaving out the skipped roots.
	ListReplacedMissingFiles(
		ctx context.Context,
		skip ...LibraryRoot,
	) ([]uint32, error)
	FindMediaFileWithOwners(ctx context.Context, id uint32) (*ent.MediaFile, error)
	CountRootFiles(ctx context.Context, root LibraryRoot) (int, error)
	BookFileRoots(ctx context.Context, bookID uint32) ([]LibraryRoot, error)
	BookSeriesFileRoots(ctx context.Context, seriesID uint32) ([]LibraryRoot, error)
	RootFilePathAt(ctx context.Context, root LibraryRoot, offset int) (string, error)
	// CountLiveRootFiles counts a root's rows not confirmed missing.
	CountLiveRootFiles(ctx context.Context, root LibraryRoot) (int, error)
	// LiveRootFilePathAt is RootFilePathAt over CountLiveRootFiles' rows.
	LiveRootFilePathAt(
		ctx context.Context,
		root LibraryRoot,
		offset int,
	) (string, error)
	ListRootFilesForDrift(
		ctx context.Context,
		root LibraryRoot,
		afterID uint32,
		limit int,
	) ([]DriftRow, error)
	SetEpisodesMonitored(ctx context.Context, ids []uint32, monitored bool) error
	SetSeasonsMonitored(ctx context.Context, ids []uint32, monitored bool) error
	// SetEpisodeMonitored sets the flag by hand, pinning it against
	// CascadeSpecialsMonitored until a show toggle or preset clears it.
	SetEpisodeMonitored(ctx context.Context, id uint32, monitored bool) error
	CascadeShowMonitored(
		ctx context.Context,
		showID uint32,
		monitored bool,
	) (int, error)
	CascadeSeasonMonitored(
		ctx context.Context,
		seasonID uint32,
		monitored bool,
	) (SeasonCascade, error)
	CascadeSpecialsMonitored(ctx context.Context, monitored bool) (int, error)
	SetEpisodeStatus(ctx context.Context, id uint32, status episode.Status) error
	MarkEpisodeDownloading(ctx context.Context, id uint32) (bool, error)
	MarkRecordEpisodesImporting(ctx context.Context, recordID uint32) error
	MarkWantedRecordEpisodesImporting(ctx context.Context, recordID uint32) error
	SetEpisodeLastSearchAt(ctx context.Context, id uint32, when time.Time) error
	IncrementEpisodeGrabFailures(ctx context.Context, id uint32) error
	ResetEpisodeGrabFailures(ctx context.Context, id uint32) error
	// CountWantedEpisodes counts monitored, wanted episodes library-wide.
	CountWantedEpisodes(ctx context.Context) (int, error)
	// CountDownloadingEpisodes counts episodes with a grab in flight
	// library-wide.
	CountDownloadingEpisodes(ctx context.Context) (int, error)
	ListEligibleEpisodesForSync(
		ctx context.Context,
		maxGrabFailures uint8,
		notSearchedSince time.Time,
		airedBefore time.Time,
	) ([]*ent.TVShow, error)
	// ListUpgradeCandidateShows returns shows whose episode edges hold the
	// rows already on disk that an upgrade may replace, files loaded.
	ListUpgradeCandidateShows(ctx context.Context) ([]*ent.TVShow, error)
	// ListShowNames returns every show with its id, title, original title,
	// aliases and year loaded and nothing else.
	ListShowNames(ctx context.Context) ([]*ent.TVShow, error)
	// UpgradeCandidateShow is ListUpgradeCandidateShows for one show, for a
	// missing-search pass immediately before a pack grab.
	UpgradeCandidateShow(ctx context.Context, showID uint32) (*ent.TVShow, error)
	// SeasonEpisodeCounts totals every season's episodes for the given shows,
	// unfiltered — the denominator a pack's size bounds are measured in.
	SeasonEpisodeCounts(
		ctx context.Context,
		showIDs []uint32,
	) (map[uint32]map[uint16]int, error)

	// people (cast)
	// ListPeople pages the people credited on a movie or series in the
	// library, most-credited first, with the credit count rolled up in SQL.
	// A person credited only on episodes is left out.
	ListPeople(ctx context.Context, p ListPeopleParams) ([]Person, error)
	// PersonCredits returns every movie and series crediting the person, each
	// with the character they play or the job they hold there, an episode
	// credit counting as one on its series. ErrPersonNotFound when no such
	// persons row exists.
	PersonCredits(ctx context.Context, id uint32) (*PersonCredits, error)
	// PeopleWithPhotos returns everyone with a provider photo whom any
	// title of the given owner kinds credits. Credits is not populated.
	PeopleWithPhotos(ctx context.Context, owners ...CastOwner) ([]Person, error)
	// PersonPhotoURL returns the provider photo of one person, empty when
	// there is none. ErrPersonNotFound when no such persons row exists.
	PersonPhotoURL(ctx context.Context, id uint32) (string, error)
	// ReplaceEpisodeCredits replaces an episode's credits and stamps
	// credits_fetched_at. An empty list clears them: an episode TVDB
	// answered for with no guests has none.
	ReplaceEpisodeCredits(
		ctx context.Context,
		episodeID uint32,
		credits []metadata.CastMember,
	) error
	// EpisodesNeedingCredits returns the aired episodes whose credits have
	// never been read, or were last read within a month of airing.
	EpisodesNeedingCredits(
		ctx context.Context,
		now time.Time,
	) ([]EpisodeCreditsRef, error)
	// ReplaceCast persists a title's cast into persons/credits, replacing that
	// owner's credits wholesale. An empty list leaves the stored credits
	// alone — a provider that returned no cast is not a title with no cast.
	ReplaceCast(
		ctx context.Context,
		owner CastOwner,
		ownerID uint32,
		cast []metadata.CastMember,
	) error
	// TitleCredits returns a title's credits in billing order, cast before
	// crew, each entry carrying the persons row id the API links by.
	TitleCredits(
		ctx context.Context,
		owner CastOwner,
		ownerID uint32,
	) ([]CastEntry, error)
	// EpisodeCredits returns one episode's guests and crew in billing order;
	// none when the episode is not the show's.
	EpisodeCredits(
		ctx context.Context,
		showID, episodeID uint32,
	) ([]CastEntry, error)
	// PeopleNeedingDetails returns the people credited on a title whose
	// biographical record has never been fetched — the work list for the
	// post-commit enrichment pass. Credits is not populated.
	PeopleNeedingDetails(
		ctx context.Context,
		owner CastOwner,
		ownerID uint32,
	) ([]Person, error)
	// SavePersonDetails writes one person's biographical record and stamps
	// details_fetched_at, which is what keeps them out of every later
	// PeopleNeedingDetails result.
	SavePersonDetails(
		ctx context.Context,
		id uint32,
		d metadata.PersonDetails,
	) error

	// title search
	// SearchAlbums pages the albums whose title holds the query, folded, the
	// ones holding a file first, each with its artist loaded.
	SearchAlbums(
		ctx context.Context,
		p TitleSearchParams,
		types []album.Type,
	) ([]*ent.Album, error)
	// SearchEpisodes pages the episodes whose title holds the query, folded,
	// the ones holding a file first, each with its season and show loaded.
	SearchEpisodes(
		ctx context.Context,
		p TitleSearchParams,
	) ([]*ent.Episode, error)
	// SearchTracks pages the tracks whose title holds the query, folded, the
	// ones holding a file first, each with its album and artist loaded.
	SearchTracks(
		ctx context.Context,
		p TitleSearchParams,
	) ([]*ent.Track, error)

	// requests
	CreateRequest(ctx context.Context, p CreateRequestParams) (*ent.Request, error)
	FindActiveRequest(
		ctx context.Context,
		mediaType string,
		mediaID uint32,
	) (*ent.Request, error)
	FindActiveRequestByMBID(
		ctx context.Context,
		mediaType, mbid string,
	) (*ent.Request, error)
	MarkRequestAvailable(ctx context.Context, id uint32) error
	ListRequests(
		ctx context.Context,
		p ListRequestsParams,
	) ([]*ent.Request, int, error)
	GetRequest(ctx context.Context, id uint32) (*ent.Request, error)
	ApproveRequest(ctx context.Context, id, adminID uint32) error
	ApproveAlbumRequest(
		ctx context.Context,
		id, adminID uint32,
		artistMBID, artistName string,
	) error
	DenyRequest(ctx context.Context, id, adminID uint32, reason string) error
	ReopenRequest(ctx context.Context, id uint32) error
	RenewRequest(
		ctx context.Context,
		id uint32,
		p CreateRequestParams,
	) (*ent.Request, error)
	MarkRequestsAvailableByMBID(
		ctx context.Context,
		mediaType, mbid string,
	) error
	MarkRequestsAvailable(
		ctx context.Context,
		mediaType string,
		mediaID uint32,
	) error
	MarkTrackRequestsAvailable(ctx context.Context, albumID uint32) error
	// CountRequestsByStatus counts every requester's rows when requesterID is 0.
	CountRequestsByStatus(
		ctx context.Context,
		status request.Status,
		requesterID uint32,
	) (int, error)
}

// DB is the ent-backed implementation of Store.
type DB struct {
	client *ent.Client
}

// New constructs a *DB from an open ent client.
func New(c *ent.Client) *DB { return &DB{client: c} }

// Tx starts a transaction and returns a Tx-bound Store. Caller owns
// Commit/Rollback.
func (db *DB) Tx(ctx context.Context) (Tx, error) {
	tx, err := db.client.Tx(ctx)
	if err != nil {
		return nil, err
	}
	return &dbTx{DB: &DB{client: tx.Client()}, ent: tx}, nil
}

// dbTx is the transactional implementation of the Tx interface.
type dbTx struct {
	*DB
	ent *ent.Tx
}

func (t *dbTx) Commit() error   { return t.ent.Commit() }
func (t *dbTx) Rollback() error { return t.ent.Rollback() }

var (
	_ Store = (*DB)(nil)
	_ Tx    = (*dbTx)(nil)
)
