package restapi

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"

	"github.com/datahearth/streamline/internal/config"
	"github.com/datahearth/streamline/internal/indexer"
	"github.com/datahearth/streamline/internal/media/book"
	"github.com/datahearth/streamline/internal/metadata"
)

// internalErrorMessage is the only 500 body the API hands back. The real error
// carries ent/SQLite fragments, filesystem paths and internal hostnames, so it
// goes to the log — where the request id ties it back to this call — and never
// to the client.
const internalErrorMessage = "internal error"

var (
	// errNotAdmin is the canonical "caller is not an admin" sentinel returned by
	// requireAdmin. Handlers wrap notAdminResp in their per-route 403 envelope.
	errNotAdmin = errors.New("admin role required")
	// notAdminResp is the shared 403 payload returned when requireAdmin rejects.
	notAdminResp = ForbiddenJSONResponse{Message: errNotAdmin.Error()}

	// errRequestOnly is returned by requireNotRequestOnly when a request_only user
	// attempts a direct library add; they may only submit a request.
	errRequestOnly = errors.New(
		"request-only role cannot add directly; submit a request instead",
	)
	// requestOnlyResp is the shared 403 payload returned when requireNotRequestOnly rejects.
	requestOnlyResp = ForbiddenJSONResponse{Message: errRequestOnly.Error()}

	errSearchNotConfigured   = errors.New("search not configured")
	errTVSearchNotConfigured = errors.New("tv search not configured")
	errRenamerNotConfigured  = errors.New("renamer not configured")
	errPlayOnNotConfigured   = errors.New("play-on resolver not configured")
)

func errBadRequest(msg string) BadRequestJSONResponse {
	return BadRequestJSONResponse{Message: msg}
}

func errInternal(ctx context.Context, err error) InternalErrorJSONResponse {
	slog.ErrorContext(ctx, "api request failed", "error", err)
	return InternalErrorJSONResponse{Message: internalErrorMessage}
}

func errNotFound(msg string) NotFoundJSONResponse {
	return NotFoundJSONResponse{Message: msg}
}

func errConflict(msg string) ConflictJSONResponse {
	return ConflictJSONResponse{Message: msg}
}

func errServiceUnavailable(msg string) ServiceUnavailableJSONResponse {
	return ServiceUnavailableJSONResponse{Message: msg}
}

func errUnprocessable(msg string) UnprocessableEntityJSONResponse {
	return UnprocessableEntityJSONResponse{Message: msg}
}

// codeConnectionFailed marks a 422 whose message is an upstream connection
// diagnostic ("plex: unexpected status 401") rather than input validation.
// Without it the SPA renders every 422 as "some of those values weren't
// accepted", which points at the credentials when the credentials are fine.
const codeConnectionFailed = "connection_failed"

// errConnectionFailed is errUnprocessable for a connection test. The message is
// composed by our own client code, not a raw driver string, so it is safe to
// show verbatim — and it is the only place the upstream status appears.
func errConnectionFailed(msg string) UnprocessableEntityJSONResponse {
	code := codeConnectionFailed
	return UnprocessableEntityJSONResponse{Message: msg, Code: &code}
}

// codeCatalogUnavailable marks a 503, or a 422 on an indexer write, raised
// because the definition catalog could not be read from upstream: the fix is
// this server reaching GitHub, not anything in the request.
const codeCatalogUnavailable = "catalog_unavailable"

func errCatalogUnavailableResp(msg string) ServiceUnavailableJSONResponse {
	code := codeCatalogUnavailable
	return ServiceUnavailableJSONResponse{Message: msg, Code: &code}
}

// errCardigannPin is the 422 for a built-in indexer whose definition could not
// be read from the catalog.
func errCardigannPin(err error) UnprocessableEntityJSONResponse {
	if errors.Is(err, errCatalogUnavailable) {
		code := codeCatalogUnavailable
		return UnprocessableEntityJSONResponse{Message: err.Error(), Code: &code}
	}
	return errUnprocessable(err.Error())
}

// codeAPIKeyQuota marks a 422 raised because the caller already holds the
// maximum number of unexpired API keys. The generic 422 would blame the name
// just typed; the fix is revoking a key.
const codeAPIKeyQuota = "api_key_quota" //nolint:gosec // an error code, not a credential

// What a consent to connect an app is refused for. The SPA words each: the
// request came from another site, so a generic 422 would blame the user for
// values they never typed.
const (
	codeLoginRequired      = "login_required"
	codeOAuthDisabled      = "oauth_disabled"
	codeInvalidClient      = "invalid_client"
	codeInvalidRedirect    = "invalid_redirect"
	codeConnectedAppQuota  = "connected_app_quota"
	codeAssistantWritesOff = "assistant_writes_off"
)

func errLoginRequired() UnauthorizedJSONResponse {
	code := codeLoginRequired
	return UnauthorizedJSONResponse{
		Message: "sign in with an account to connect an app", Code: &code,
	}
}

func errOAuthDisabled() NotFoundJSONResponse {
	code := codeOAuthDisabled
	return NotFoundJSONResponse{
		Message: "this server does not let apps connect", Code: &code,
	}
}

// codeSecretRequired marks a 422 raised because an edit moved a media server,
// download client, indexer or OIDC provider to another address without its
// secret. The form keeps a blank secret field as "unchanged", so the generic
// 422 says nothing about the one field the operator has to fill in.
const codeSecretRequired = "secret_required"

// codeSecretFileManaged marks a 403 raised because the secret the edit would
// set, or send to a new address, is read from a *_file path. Without it the
// SPA says "you don't have permission" to an admin who has every permission
// and needs to edit the config file instead.
const codeSecretFileManaged = "secret_file_managed"

// errResourceUpdate maps a media server, download client, indexer or OIDC
// provider update error that is not a 404 onto its 403 or its 422; exactly one
// is non-nil.
func errResourceUpdate(
	err error,
) (forbidden *ForbiddenJSONResponse, unprocessable *UnprocessableEntityJSONResponse) {
	switch {
	case errors.Is(err, config.ErrSecretFileManaged),
		errors.Is(err, config.ErrSecretFileDestination):
		code := codeSecretFileManaged
		return &ForbiddenJSONResponse{Message: err.Error(), Code: &code}, nil
	case configLocked(err):
		r := forbiddenResp(err.Error())
		return &r, nil
	case errors.Is(err, config.ErrSecretRequired):
		code := codeSecretRequired
		return nil, &UnprocessableEntityJSONResponse{
			Message: err.Error(),
			Code:    &code,
		}
	default:
		r := errUnprocessable(err.Error())
		return nil, &r
	}
}

// codeInvalidCondition marks a 422 whose message names the custom-format
// condition that failed to compile. The SPA has no client-side regex gate — it
// renders this message verbatim, which is the only place the offending
// condition's index and the regexp package's diagnostic appear.
const codeInvalidCondition = "invalid_condition"

// errInvalidCondition is errUnprocessable for a condition-compile failure. The
// message comes from quality.NewFormat — a condition index plus a regexp/enum
// diagnostic, all of it derived from the caller's own request body.
func errInvalidCondition(msg string) UnprocessableEntityJSONResponse {
	code := codeInvalidCondition
	return UnprocessableEntityJSONResponse{Message: msg, Code: &code}
}

// codeGrabRejected marks a 422 raised because the grab itself was refused —
// an untrusted download host, or a release whose files match no wanted
// episode. Nothing about the request body is wrong, so the generic 422 ("some
// of those values weren't accepted") sends the operator looking at the release
// they picked instead of at the reason, which the message already names.
const codeGrabRejected = "grab_rejected"

// codeFilesUnknown marks a removal with data refused because the torrent has
// no metadata to name its folder. The SPA renders the message verbatim.
const codeFilesUnknown = "files_unknown"

// codeLibraryOffline marks a change refused because the library root it touches
// looks gone. The SPA renders the message verbatim.
const codeLibraryOffline = "library_offline"

// codeSchedulerStarting and codeSchedulerStopping mark a run the scheduler
// refuses for a state of its own, not of the job asked for: the once jobs are
// still running at startup, or streamline is shutting down. The bare 409
// reads "conflicts with something that already exists" in the SPA, which
// names neither; it words each code itself.
const (
	codeSchedulerStarting = "scheduler_starting"
	codeSchedulerStopping = "scheduler_stopping"
)

// errSchedulerRefused is errConflict for a run the scheduler refuses under
// one of the two codes above.
func errSchedulerRefused(code, msg string) ConflictJSONResponse {
	return ConflictJSONResponse{Message: msg, Code: &code}
}

// codeIndexersUnavailable marks a release search no enabled indexer answered:
// a 504 when every one of them timed out, a 502 otherwise. An empty 200 there
// read as "No releases found" from a search that never heard back from
// anyone. The message names each indexer and what went wrong with it — words
// of our own, never a transport error's text — and the SPA renders it
// verbatim.
const codeIndexersUnavailable = "indexers_unavailable"

// indexerSearchFailed reports an indexer search error a handler hands to
// responseError rather than answering itself: an outage, which has its own
// status and code, or a caller that left before the answer.
func indexerSearchFailed(err error) bool {
	return indexer.Unavailable(err) || errors.Is(err, context.Canceled)
}

// errGrabRejected is errUnprocessable for a refused grab. The message is a
// download-package sentinel plus the release title the caller submitted, so it
// is safe to show verbatim and is the only place the refusal's reason appears.
func errGrabRejected(msg string) UnprocessableEntityJSONResponse {
	code := codeGrabRejected
	return UnprocessableEntityJSONResponse{Message: msg, Code: &code}
}

// errAssignmentRejected names what is wrong with a held download's chosen
// tracks or albums. The SPA renders it verbatim.
func errAssignmentRejected(msg string) UnprocessableEntityJSONResponse {
	code := "assignment_rejected"
	return UnprocessableEntityJSONResponse{Message: msg, Code: &code}
}

// errAlreadyInClient is the grab_rejected answer to
// download.ErrTorrentAlreadyExists: the client already holds that torrent, or
// a live record of streamline's already tracks its hash. Nothing failed and
// nothing was added, so it is a refusal like the others, never a 500, which
// would leave the SPA showing "internal error" for a release the person can
// see downloading in the queue.
func errAlreadyInClient(title string) UnprocessableEntityJSONResponse {
	return errGrabRejected(
		fmt.Sprintf("%s is already in the download client", title),
	)
}

// codeNoQualityProfile marks a 422 raised because the album or book slot has
// no quality profile to judge releases against. Nothing in the request is
// wrong, and a diagnostic 422 without a code falls to the SPA's generic
// "some of those values weren't accepted".
const codeNoQualityProfile = "no_quality_profile"

// errNoQualityProfile is errUnprocessable for a title with no usable quality
// profile.
func errNoQualityProfile(msg string) UnprocessableEntityJSONResponse {
	code := codeNoQualityProfile
	return UnprocessableEntityJSONResponse{Message: msg, Code: &code}
}

// codeAlbumNotFound marks the 422 of approving an album request whose release
// group is not among its artist's: nothing in the request body is wrong.
const codeAlbumNotFound = "album_not_found"

func errAlbumNotFound(msg string) UnprocessableEntityJSONResponse {
	code := codeAlbumNotFound
	return UnprocessableEntityJSONResponse{Message: msg, Code: &code}
}

// codeTrackNotFound marks a 422 from approving a track request whose recording
// is not on the edition of its album the library follows; the request stays
// pending.
const codeTrackNotFound = "track_not_found"

func errTrackNotFound(msg string) UnprocessableEntityJSONResponse {
	code := codeTrackNotFound
	return UnprocessableEntityJSONResponse{Message: msg, Code: &code}
}

// codeRateLimited marks a 429 raised because Hardcover's rate limit or daily
// request budget is spent. Retry-After carries the wait; the message names the
// provider, which the SPA cannot otherwise tell from a rate-limited login.
const codeRateLimited = "rate_limited"

// errRateLimited builds the shared 429 for an err wrapping
// metadata.ErrRateLimited, with Retry-After rounded up to whole seconds.
func errRateLimited(err error) RateLimitedJSONResponse {
	var wait int
	if rl, ok := errors.AsType[*metadata.RateLimitedError](err); ok {
		wait = int(math.Ceil(rl.RetryAfter.Seconds()))
	}
	code := codeRateLimited
	return RateLimitedJSONResponse{
		Body: Error{
			Message: fmt.Sprintf(
				"Hardcover is rate limiting requests; try again in %d seconds.",
				wait,
			),
			Code: &code,
		},
		Headers: RateLimitedResponseHeaders{RetryAfter: &wait},
	}
}

// codeProviderUnavailable marks the 502 of a metadata provider that could not
// answer, which the SPA must not present as a limit with a wait.
const codeProviderUnavailable = "provider_unavailable"

// codeWorkerUnavailable marks a 409 from POST /transcoding/scan raised because
// the worker cannot run (ffmpeg disabled, or ffmpeg/ffprobe not found), as
// opposed to the plain 409 for a scan already in flight. The SPA reads both
// scan 409s as "already running" without it, and its Scan button then latches
// into "scan started" for a scan that never began.
const codeWorkerUnavailable = "worker_unavailable"

// errWorkerUnavailable is errConflict for a scan the worker cannot serve.
func errWorkerUnavailable(msg string) ConflictJSONResponse {
	code := codeWorkerUnavailable
	return ConflictJSONResponse{Message: msg, Code: &code}
}

const (
	codeNotSendable       = "not_sendable"
	codeNoDeviceEmail     = "no_device_email"
	codeSMTPNotConfigured = "smtp_not_configured"
	codeSendFailed        = "send_failed"
)

func errNotSendable(err error) UnprocessableEntityJSONResponse {
	code := codeNotSendable
	return UnprocessableEntityJSONResponse{
		Message: strings.TrimPrefix(err.Error(), book.ErrNotSendable.Error()+": "),
		Code:    &code,
	}
}

func errNoDeviceEmail(err error) UnprocessableEntityJSONResponse {
	code := codeNoDeviceEmail
	return UnprocessableEntityJSONResponse{Message: err.Error(), Code: &code}
}

func errSMTPNotConfigured(err error) ServiceUnavailableJSONResponse {
	code := codeSMTPNotConfigured
	return ServiceUnavailableJSONResponse{Message: err.Error(), Code: &code}
}

func errSendFailed(err error) BadGatewayJSONResponse {
	code := codeSendFailed
	return BadGatewayJSONResponse{Message: err.Error(), Code: &code}
}

// codeFilesUnavailable marks a 422 raised because a release is a magnet,
// whose file list only peers hold; codeTorrentUnreadable one raised because
// the indexer did not hand a readable .torrent over. The request is fine
// either way, and the SPA words each in the reader's language.
const (
	codeFilesUnavailable  = "files_unavailable"
	codeTorrentUnreadable = "torrent_unreadable"
)

func errFilesUnavailable(msg string) UnprocessableEntityJSONResponse {
	code := codeFilesUnavailable
	return UnprocessableEntityJSONResponse{Message: msg, Code: &code}
}

func errTorrentUnreadable(msg string) UnprocessableEntityJSONResponse {
	code := codeTorrentUnreadable
	return UnprocessableEntityJSONResponse{Message: msg, Code: &code}
}
