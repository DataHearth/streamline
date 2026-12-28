package restapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/datahearth/streamline/internal/auth"
	"github.com/datahearth/streamline/internal/observability"
)

// minRole is the authorization table for /api/v1: the lowest role allowed to
// invoke each operation. It is default-deny — roleGuard rejects any operation
// absent from the map, so a newly generated route is locked until it is listed
// here. rbac_test.go fails if an operation in StrictServerInterface is missing.
//
// Handlers keep their own requireAdmin/requireNotRequestOnly calls: those
// produce the spec-declared 403 envelope for the route. This table is the
// backstop that makes forgetting one non-exploitable, and it is authoritative
// whenever it is stricter.
//
// Reading an infrastructure resource is an admin act here, not a harmless GET:
// the download-client, indexer, media-server and torrent views carry hosts,
// ports, usernames, download directories, library sections and every connected
// peer's IP. request_only exists to file requests, so none of it is theirs to
// see — the tier is the enforcement, not a field filter in convert.go.
var minRole = map[string]string{
	"ListActivity":              roleRequestOnly,
	"ListDownloadHistory":       roleRequestOnly,
	"GetHistoryItem":            roleRequestOnly,
	"ClearCompletedHistory":     roleAdmin,
	"DeleteHistoryItem":         roleAdmin,
	"RetryFailedImport":         roleAdmin,
	"BlockHistoryRelease":       roleAdmin,
	"ListBlockedReleases":       roleRequestOnly,
	"UnblockRelease":            roleAdmin,
	"ListPending":               roleRequestOnly,
	"ListMetadataChanges":       roleAdmin,
	"GetMetadataChangeCounts":   roleAdmin,
	"KeepMetadataChange":        roleAdmin,
	"FollowMetadataChange":      roleAdmin,
	"PreviewPending":            roleRequestOnly,
	"IdentifyPending":           roleAdmin,
	"IgnorePending":             roleAdmin,
	"ForgetPending":             roleAdmin,
	"ImportPending":             roleAdmin,
	"ReplacePending":            roleAdmin,
	"GetDownloadQueue":          roleRequestOnly,
	"CancelQueueItem":           roleAdmin,
	"PauseQueueItem":            roleAdmin,
	"ReplaceQueueItem":          roleAdmin,
	"ResumeQueueItem":           roleAdmin,
	"ResolveHeldDownload":       roleAdmin,
	"GetHeldDownloadTrackPlan":  roleAdmin,
	"GetHeldDownloadFolderPlan": roleAdmin,

	"ListInvites":     roleAdmin,
	"CreateInvite":    roleAdmin,
	"RevokeInvite":    roleAdmin,
	"RotateJWTSecret": roleAdmin,

	"AuthMe":          roleRequestOnly,
	"UpdateMe":        roleRequestOnly,
	"ListMyApiKeys":   roleRequestOnly,
	"CreateMyApiKey":  roleRequestOnly,
	"DeleteMyApiKey":  roleRequestOnly,
	"ListMySessions":  roleRequestOnly,
	"DeleteMySession": roleRequestOnly,
	"ChangePassword":  roleRequestOnly,

	// Letting an assistant act for them is any user's own decision.
	"GetOAuthConsent":      roleRequestOnly,
	"DecideOAuthConsent":   roleRequestOnly,
	"ListMyConnectedApps":  roleRequestOnly,
	"RevokeMyConnectedApp": roleRequestOnly,

	"ListAccountExtensions":     roleRequestOnly,
	"GetExtensionCredential":    roleRequestOnly,
	"RotateExtensionCredential": roleRequestOnly,
	"RevokeExtensionCredential": roleRequestOnly,

	"ListUserExtensions":      roleAdmin,
	"UpdateUserExtensionCard": roleAdmin,

	"ListUpcomingReleases": roleRequestOnly,
	"ListLibraryArrivals":  roleRequestOnly,
	"GetLibrarySummary":    roleRequestOnly,

	"GetConfigAuth":           roleAdmin,
	"UpdateConfigAuth":        roleAdmin,
	"GetConfigLibrary":        roleAdmin,
	"UpdateConfigLibrary":     roleAdmin,
	"GetConfigFfmpeg":         roleAdmin,
	"UpdateConfigFfmpeg":      roleAdmin,
	"GetConfigDownload":       roleAdmin,
	"UpdateConfigDownload":    roleAdmin,
	"GetConfigMetadata":       roleAdmin,
	"UpdateConfigMetadata":    roleAdmin,
	"GetConfigSystem":         roleAdmin,
	"UpdateConfigSystem":      roleAdmin,
	"GetConfigTranscoding":    roleAdmin,
	"UpdateConfigTranscoding": roleAdmin,

	"ListBackups":    roleAdmin,
	"StartBackup":    roleAdmin,
	"DownloadBackup": roleAdmin,
	"DeleteBackup":   roleAdmin,

	"ListTranscodeQueue": roleAdmin,
	"CancelTranscodeJob": roleAdmin,
	"RetryTranscodeJob":  roleAdmin,
	"StartTranscodeScan": roleAdmin,

	"ListOIDCProviders":  roleAdmin,
	"CreateOIDCProvider": roleAdmin,
	"GetOIDCProvider":    roleAdmin,
	"UpdateOIDCProvider": roleAdmin,
	"DeleteOIDCProvider": roleAdmin,

	"ListDownloadClients":     roleAdmin,
	"CreateDownloadClient":    roleAdmin,
	"UpdateDownloadClient":    roleAdmin,
	"DeleteDownloadClient":    roleAdmin,
	"TestDownloadClient":      roleAdmin,
	"TestDraftDownloadClient": roleAdmin,

	"ListIndexers":      roleAdmin,
	"CreateIndexer":     roleAdmin,
	"UpdateIndexer":     roleAdmin,
	"DeleteIndexer":     roleAdmin,
	"TestIndexer":       roleAdmin,
	"TestDraftIndexer":  roleAdmin,
	"GetIndexerCaptcha": roleAdmin,
	"LoginIndexer":      roleAdmin,

	"GetCardigannCatalog":    roleAdmin,
	"GetCardigannDefinition": roleAdmin,
	"ListCardigannUpdates":   roleAdmin,
	"ApproveCardigannUpdate": roleAdmin,
	"RejectCardigannUpdate":  roleAdmin,

	"ListImports":               roleAdmin,
	"StartImport":               roleAdmin,
	"GetImport":                 roleAdmin,
	"DeleteImport":              roleAdmin,
	"CancelImport":              roleAdmin,
	"CommitImport":              roleAdmin,
	"ListImportFiles":           roleAdmin,
	"BulkUpdateImportDecisions": roleAdmin,
	"UpdateImportFileDecision":  roleAdmin,
	"ListImportShows":           roleAdmin,
	"UpdateImportShowDecision":  roleAdmin,
	"ListImportAlbums":          roleAdmin,
	"ListImportBooks":           roleAdmin,
	"UpdateImportBookDecision":  roleAdmin,
	"UpdateImportAlbumDecision": roleAdmin,

	"GetPathMigration":         roleAdmin,
	"GetPathMigrationRoots":    roleAdmin,
	"StartPathMigration":       roleAdmin,
	"PreviewPathMigration":     roleAdmin,
	"AcceptLibraryRootMissing": roleAdmin,
	"ListMissingFiles":         roleAdmin,
	"ForgetMissingFiles":       roleAdmin,

	"ListExtensions":                   roleAdmin,
	"InspectExtension":                 roleAdmin,
	"CreateExtension":                  roleAdmin,
	"UpdateExtension":                  roleAdmin,
	"ApproveExtension":                 roleAdmin,
	"DeleteExtension":                  roleAdmin,
	"ListMediaServers":                 roleAdmin,
	"GetMediaServer":                   roleAdmin,
	"CreateMediaServer":                roleAdmin,
	"UpdateMediaServer":                roleAdmin,
	"DeleteMediaServer":                roleAdmin,
	"TestMediaServer":                  roleAdmin,
	"TestDraftMediaServer":             roleAdmin,
	"DiscoverMediaServerSections":      roleAdmin,
	"DiscoverSavedMediaServerSections": roleAdmin,

	"ListMovies":              roleRequestOnly,
	"GetMovie":                roleRequestOnly,
	"GetMovieCounts":          roleRequestOnly,
	"GetMovieSelection":       roleRequestOnly,
	"GetMovieRecommendations": roleRequestOnly,
	"GetMoviePlayOnLinks":     roleMember,
	"AddMovie":                roleMember,
	"PatchMovie":              roleMember,
	"DeleteMovie":             roleMember,
	"DeleteMovieFile":         roleMember,
	"GrabMovieRelease":        roleMember,
	"RefreshMovieMetadata":    roleMember,
	"RenameMovieFiles":        roleMember,
	"ReidentifyMovie":         roleAdmin,
	"SearchMovie":             roleMember,
	"SearchMovieNow":          roleMember,

	"ListPeople": roleRequestOnly,
	"GetPerson":  roleRequestOnly,

	"ListQualityProfiles":      roleRequestOnly,
	"CreateQualityProfile":     roleAdmin,
	"UpdateQualityProfile":     roleAdmin,
	"DeleteQualityProfile":     roleAdmin,
	"SetDefaultQualityProfile": roleAdmin,

	"ListCustomFormats":  roleRequestOnly,
	"GetCustomFormat":    roleRequestOnly,
	"CreateCustomFormat": roleAdmin,
	"UpdateCustomFormat": roleAdmin,
	"DeleteCustomFormat": roleAdmin,
	"TestCustomFormat":   roleAdmin,

	"ListRequests":        roleRequestOnly,
	"CreateRequest":       roleRequestOnly,
	"GetRequestCounts":    roleRequestOnly,
	"GetRequestMetadata":  roleRequestOnly,
	"SearchMusicReleases": roleRequestOnly,
	"ApproveRequest":      roleMember,
	"DenyRequest":         roleMember,
	"ReopenRequest":       roleMember,

	"ListSchedules":   roleAdmin,
	"GetSchedule":     roleAdmin,
	"UpdateSchedule":  roleAdmin,
	"PauseSchedule":   roleAdmin,
	"ResumeSchedule":  roleAdmin,
	"RunSchedule":     roleAdmin,
	"StreamSchedules": roleAdmin,

	"SearchTMDBMovie":    roleRequestOnly,
	"GetTMDBMovieDetail": roleRequestOnly,

	"SearchMusicArtists":         roleRequestOnly,
	"ListMusicArtists":           roleRequestOnly,
	"GetMusicArtist":             roleRequestOnly,
	"GetMusicArtistTrackCredits": roleRequestOnly,
	"ListMusicAlbums":            roleRequestOnly,
	"ListMusicTracks":            roleRequestOnly,
	"GetMusicAlbum":              roleRequestOnly,
	"ListMusicQualityProfiles":   roleRequestOnly,
	"AddMusicArtist":             roleMember,
	"PatchMusicArtist":           roleMember,
	"ApplyMusicMonitoredTypes":   roleAdmin,
	"RetagMusicLibrary":          roleAdmin,
	"DeleteMusicArtist":          roleMember,
	"RefreshMusicArtist":         roleMember,
	"PatchMusicAlbum":            roleMember,
	"DeleteMusicAlbum":           roleMember,
	"ListMusicAlbumEditions":     roleMember,
	"SetMusicAlbumEdition":       roleMember,
	"GetMusicAlbumTags":          roleMember,
	"ApplyMusicAlbumTags":        roleMember,
	"PatchMusicTrack":            roleMember,
	"SearchMusicAlbumReleases":   roleMember,
	"GrabMusicAlbumRelease":      roleMember,
	"GetMusicAlbumReleaseFiles":  roleMember,
	"UploadMusicAlbum":           roleMember,
	"UploadMusicTrack":           roleMember,
	"UploadMusicArtist":          roleMember,
	"UploadBook":                 roleMember,
	"PreviewMusicAlbumUpload":    roleMember,
	"PreviewMusicArtistUpload":   roleMember,
	"PreviewBookUpload":          roleMember,
	"GetMusicArtistReleaseFiles": roleMember,
	"CreateMusicQualityProfile":  roleAdmin,
	"UpdateMusicQualityProfile":  roleAdmin,
	"DeleteMusicQualityProfile":  roleAdmin,

	"GetBook":            roleRequestOnly,
	"PatchBook":          roleMember,
	"SearchBookReleases": roleMember,
	"GrabBookRelease":    roleMember,

	"ListSeries":              roleRequestOnly,
	"GetSeries":               roleRequestOnly,
	"GetEpisodeCredits":       roleRequestOnly,
	"ListEpisodes":            roleRequestOnly,
	"GetSeriesCounts":         roleRequestOnly,
	"GetSeriesSelection":      roleRequestOnly,
	"LookupSeries":            roleRequestOnly,
	"GetSeriesLookupDetail":   roleRequestOnly,
	"GetSeriesPlayOnLinks":    roleMember,
	"AddSeries":               roleMember,
	"PatchSeries":             roleMember,
	"DeleteSeries":            roleMember,
	"PatchSeason":             roleMember,
	"PatchEpisode":            roleMember,
	"DeleteEpisodeFile":       roleMember,
	"GrabSeriesRelease":       roleMember,
	"GrabSeasonRelease":       roleMember,
	"GetSeriesReleaseFiles":   roleMember,
	"GetSeasonReleaseFiles":   roleMember,
	"GrabEpisodeRelease":      roleMember,
	"BrowseSeriesReleases":    roleMember,
	"BrowseSeasonReleases":    roleMember,
	"BrowseEpisodeReleases":   roleMember,
	"RefreshSeriesMetadata":   roleMember,
	"RenameSeriesFiles":       roleMember,
	"ReidentifySeries":        roleAdmin,
	"SearchSeries":            roleMember,
	"ApplySpecialsToExisting": roleAdmin,

	"GetSystemInfo": roleAdmin,
	"GetStats":      roleAdmin,

	"ListTorrents":           roleAdmin,
	"GetTorrent":             roleAdmin,
	"AddTorrent":             roleAdmin,
	"DeleteTorrent":          roleAdmin,
	"PauseTorrent":           roleAdmin,
	"ResumeTorrent":          roleAdmin,
	"SetTorrentFilePriority": roleAdmin,
	"SetTorrentListenPort":   roleAdmin,

	"ListUsers":              roleAdmin,
	"CreateUser":             roleAdmin,
	"GetUser":                roleAdmin,
	"UpdateUser":             roleAdmin,
	"DeleteUser":             roleAdmin,
	"ResetUserPassword":      roleAdmin,
	"RevokeUserApiKey":       roleAdmin,
	"RevokeUserConnectedApp": roleAdmin,
	"RevokeUserSession":      roleAdmin,
	"UnlockUser":             roleAdmin,

	"AddBook":                       roleMember,
	"AddBookSeries":                 roleMember,
	"BrowseMusicArtistReleases":     roleMember,
	"CreateBookQualityProfile":      roleAdmin,
	"DeleteBook":                    roleMember,
	"DeleteBookQualityProfile":      roleAdmin,
	"DeleteBookSeries":              roleMember,
	"DeleteMusicTrackFile":          roleMember,
	"GetBookCounts":                 roleRequestOnly,
	"GetBookLookup":                 roleRequestOnly,
	"GetBookSeries":                 roleRequestOnly,
	"GetMusicArtistCounts":          roleRequestOnly,
	"GetMusicArtistLookup":          roleRequestOnly,
	"GrabMusicArtistRelease":        roleMember,
	"ListBookQualityProfiles":       roleRequestOnly,
	"ListBooks":                     roleRequestOnly,
	"PatchBookSeries":               roleMember,
	"RefreshBook":                   roleMember,
	"RefreshBookSeries":             roleMember,
	"RenameBookFiles":               roleMember,
	"RenameBookSeriesFiles":         roleMember,
	"RenameMusicArtistFiles":        roleMember,
	"SearchBookNow":                 roleMember,
	"SendBook":                      roleRequestOnly,
	"SendBookSeries":                roleRequestOnly,
	"SearchBookSeriesNow":           roleMember,
	"SearchBooks":                   roleRequestOnly,
	"SearchMusicAlbumNow":           roleMember,
	"SearchMusicArtistNow":          roleMember,
	"SearchMusicTrackNow":           roleMember,
	"SetDefaultBookQualityProfile":  roleAdmin,
	"SetDefaultMusicQualityProfile": roleAdmin,
	"UpdateBookQualityProfile":      roleAdmin,
}

const (
	roleRequestOnly = "request_only"
	roleMember      = "member"
	roleAdmin       = "admin"
)

// roleGuard enforces minRole ahead of every strict handler. Writing the
// rejection itself and returning a nil response short-circuits the generated
// adapter, which only touches the ResponseWriter when the response is non-nil.
func roleGuard(f StrictHandlerFunc, operationID string) StrictHandlerFunc {
	return func(
		ctx context.Context,
		w http.ResponseWriter,
		r *http.Request,
		request any,
	) (any, error) {
		need, listed := minRole[operationID]
		if !listed {
			//nolint:sloglint // LogAttrs takes slog.Attr by API design
			slog.LogAttrs(ctx, observability.LevelCritical,
				"operation missing from the RBAC table, denying",
				slog.String("operation", operationID))
			denyJSON(ctx, w, http.StatusForbidden, "operation is not authorized")
			return nil, nil
		}
		c := auth.ClaimsFromContext(ctx)
		if c == nil {
			denyJSON(ctx, w, http.StatusUnauthorized, "authentication required")
			return nil, nil
		}
		if !auth.RoleAtLeast(c.Role, need) {
			// The 401s next door are all logged with a reason, and so are
			// these: unlogged, a member repeatedly probing admin routes and a
			// UI sending a stale role look identical to ordinary traffic —
			// which is to say, invisible.
			slog.InfoContext(ctx, "api request forbidden",
				"operation", operationID,
				"role.have", c.Role,
				"role.need", need)
			denyJSON(ctx, w, http.StatusForbidden, need+" role required")
			return nil, nil
		}
		return f(ctx, w, r, request)
	}
}

func denyJSON(
	ctx context.Context,
	w http.ResponseWriter,
	status int,
	message string,
) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(Error{Message: message}); err != nil {
		slog.ErrorContext(ctx, "json encode failed", "error", err)
	}
}
