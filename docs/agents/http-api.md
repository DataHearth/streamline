# HTTP routes & API conventions

> **Read before touching** `internal/server/`, a `/api/v1` handler or its error answers, `internal/artwork/`, `api/openapi.yaml`.
>
> **Covers**: the routes outside the spec, the poster proxies, the streaming endpoint and the write deadline, the side effects of removing a torrent or a queue item, cross-origin access, the paths auth skips, and the error codes the SPA words or renders verbatim.
>
> **Load-bearing**: a 4xx whose message is a diagnostic carries a `code`; no answer carries an indexer's key; bounds in the spec are enforced by the handlers.

## HTTP routes

- `/health` — pre-auth bare JSON endpoint (NOT in OpenAPI), for k8s probes + load balancers.
  Registered in `internal/server/server.go`.
- `/api/docs` — Scalar UI shell (`web.Handler.APIDocs`).
  `/api/v1/openapi.yaml` — embedded spec.
  REST API mounted via `restapi.Mount`.
- SPA fallback: `s.router.NotFound` → `web.Handler.SPAShell`, which writes the embedded `web/app/index.html` for every non-API, non-static path; Routify owns client-side routing incl. its own 404.
  Static assets served at `/static/*` from `fs.Sub(web.Assets, "static")` (wired in `web.Mount`), text ones gzipped; a file linked with `?v=<hash>` and every SPA chunk under `dist/chunks/` (named after its content) is `immutable`, anything else revalidates by ETag.
- `/posters/{kind}/{id}/poster.jpg` — poster proxy via `s.posters.Serve`, `no-cache` with `Last-Modified`: the same URL holds another picture after a refresh or once a deleted title's id is reused, so the browser revalidates and gets a 304 while it is unchanged; `kind` is `movies`, `tvshows`, `artists`, `albums`, `books`, `authors` or `people`.
  A person's photo is fetched on its first miss from the provider link the row keeps (`fetchPersonPhoto`); the metadata refresh jobs copy every credited person's, which is what extensions read.
  An artist with no photo is served the cover of its newest released album that has one (`artistPosterSource`, `db.ArtistCoverAlbums`), and a 404 only when none does, which is the SPA's cue for the monogram.
- `/posters/lookup/{kind}/{key}/poster.jpg` — the **only** proxy for art of a title that is not in the library (`internal/artwork`, behind the session middleware, not in OpenAPI): `kind` is `artists`, `albums` or `editions` (an MBID: the artist's, a release-group's, a release's) or `books` (a Hardcover book id), 404 means no art and the SPA draws its placeholder.
  The client never supplies a URL or a name: the lookup services remember the provider's own reference as they serve a payload (`artwork.Remember(kind, key, artwork.Source{URL | DeezerID | Name})`, a bounded in-memory map, 2000 entries, 24 h, lost on restart) and the proxy resolves from that — an artist by a Deezer name search accepted only with **exactly one** hit that folds equal (no MusicBrainz request), else through what MusicBrainz links for **that** artist (`ArtistLinks`: one `url-rels` call, since a search hit never carries them, at `metadata.Prefetch` priority): its Deezer page unless another MusicBrainz artist links the same page (`DeezerArtistShared`, one `/url` call memoised 24 h per page — Deezer files namesakes under one page, and MusicBrainz links the grunge Nirvana and the 60s UK band to the same 415), else its own Commons `image` rel; a namesake gets no face rather than a wrong one.
  An album or one of its editions resolves through the Cover Art Archive front, a book through the Hardcover image URL the payload already carried.
  It **never spends a Hardcover request**.
  Every fetched URL and every redirect hop must be https on `dzcdn.net`, `coverartarchive.org`, `archive.org`, `assets.hardcover.app`, `commons.wikimedia.org` or `upload.wikimedia.org` (Wikimedia refuses Go's default User-Agent, so the fetch sends streamline's); a key that is already a library row serves that row's file instead; a copy older than 24 h is refetched (and served stale if the refetch fails); the on-disk cache under `posters/lookup/` drops its 200 oldest entries past 2000; a failed resolve is remembered for an hour in memory, keyed on the key **and the source it was tried with** (a MusicBrainz `rate_limited` miss is not remembered at all), so a Deezer link a detail lookup remembers later is tried at once (and `Remember` keeps a live entry's fields a new source leaves empty, so a search listing the artist again does not forget it); concurrent requests for one key share one fetch.
  The metric label is `lookup-artists|lookup-albums|lookup-editions|lookup-books` on the existing `streamline.posters.*` counters.
- `POST /api/v1/schedules/{name}/run` marks its run with `scheduler.Manual(ctx)`, and the throttled jobs waive their own windows on it — the missing searches take `unthrottledWindow()` (no cooldown, no failure cap), the metadata refreshes take a cutoff of now.
  Without it a manual run walked the list, touched nothing, and read as a trigger that did not fire.
- `GET /api/v1/schedules/events` is the one streaming endpoint: `text/event-stream`, a full `ScheduleList` frame on connect and on every `scheduler.Subscribe` nudge, coalesced to 250ms, keepalive comment every 15s.
  It is a strict-handler response type (`scheduleStream`) that writes the stream from its own `Visit` method, and it clears the listener's 2min `WriteTimeout` on its connection via `http.ResponseController`.
  The other code that moves that deadline: an upload's body (`idleBody` in `internal/server/middleware/body_limit.go`), which pushes the read and write deadlines 2min ahead of every read, so a long upload can still be answered and a stalled one is still cut; the library path browser (`handler_library_paths.go`), which clears it; and an extension's file and ffmpeg answers and a backup download (`handler_backups.go`), which push it 2min ahead of every write.
  A job reports progress with `scheduler.Progress(ctx, done, total)` on the ctx the scheduler handed it (a no-op on any other ctx); `total` 0 means "counting without a known size" and the SPA shows a bare count with no bar.
- `DELETE /api/v1/torrents/{hash}` also calls `downloads.PurgeRecordForHash`, dropping the live download record behind that torrent and reverting its media.
  The monitor's orphan sweep would eventually do it, but only after `monitorOrphanGrace` (2 min) — a window that exists to tolerate a client that hasn't caught up with its own listing, which a removal issued through streamline is not.
  The Torrents page invalidates `["activity","queue"]` on success for the same reason.
  `blocklist=true` keeps the record instead, rejected (`RejectRecordForHash`), so the automatic picks skip that release for the title; the removal otherwise sends the title back to `wanted` with nothing against the release, and a dead release that still scores best is grabbed again.
  With `delete_files=true`, a torrent that has no metadata answers `409 code: files_unknown` and stays: the engine places data by the info name, so the removal used to answer 204 and leave the folder.
  `DELETE /api/v1/activity/queue/{id}` (`CancelQueueItem`) runs the same `ReconcileStrandedMedia` pass after deleting the record, so a cancelled episode, album or book is back to `wanted` in the same request, like a movie; `blocklist=true` there rejects the record instead of deleting it.
- **Cross-origin access is one file-only allow-list**, `server.cors_origins` (exact `scheme://host[:port]`, checked by `checkInvariants`): `middleware.CORS` sits just before auth, answers a listed origin's preflight with `204` itself (a preflight carries no credentials, so auth would refuse it) and stamps `Access-Control-Allow-Origin` on every answer to that origin, extension mounts included.
  It never sends `Access-Control-Allow-Credentials`: the session cookie stays same-origin (`sameOriginAPIRequest`), so a cross-origin page signs in with Bearer or `X-API-Key`.
  An empty list installs nothing.
- The auth middleware's exclude list is the package-level `authExcludePaths` in `internal/server/wire.go`, handed to `middleware.NewAuth` (`/health`, `/api/docs`, `/api/v1/openapi.yaml`, `/static/`, `/login`, `/register`, `/auth/login`, `/auth/register`, `/auth/config`, `/auth/invite/`, `/auth/oidc/`); matcher in `internal/server/middleware/auth.go`, paths ending `/` match as prefix and everything else exactly.
  A path under a live extension mount whose `auth` is `self` passes the middleware through its fourth parameter, `selfAuth` (`extension.Manager.SelfAuthenticated`).

## API conventions

- **A change to the files of an offline library root answers `409` with `code: library_offline`**, built in `responseError` from `*roothealth.OfflineError`, so a handler only returns the error.
  The message names the root and never its path, which is admin-only.
  Book and series operations go by the roots they actually hold (`db.BookFileRoots`).
  The SPA renders it verbatim.
- **The upload endpoints carry three codes the SPA words from the answer itself**: `422 upload_rejected` (a bad path, wrong-kind media, no media, a stub book, nothing in a discography matched), `409 upload_conflict` (the target already has a live download record) and `422 no_space` (the download volume cannot hold it).
  The first and last are rendered verbatim; an `upload_conflict` carries a `reason` (`upload.BusyError`) the SPA translates, its message being the fallback for a reason the SPA does not know.
  `no_quality_profile` applies as on a grab.
  Like `grab_rejected`, they need a code or the SPA falls through to the generic 422 line.
- Every list endpoint bounds `limit` to `[1, 100]` (200 for activity) and **400s** a value outside it (`pagination.go` `limitOr` — there is no request-validation middleware, so the spec's bounds are enforced there).
  The SPA's `apiAllPages` (`web/app/lib/api.ts`) walks pages at `PAGE_LIMIT = 100` against `total`; the handlers used to clamp silently, and asking for `limit=500` — which nine call sites did — showed 100 of 621 movies with no indication anything was missing.
- `otelx.RecordSpanError(span, nil)` returns nil and leaves the span alone.
  It used to deref the error for `SetStatus`, so a missing `if err != nil` was a panic the handler reported as a 500 nowhere near the mistake — which is exactly how `BulkDecide` shipped and how the dev server caught it.
- Connection-test 422s carry `code: connection_failed` and the SPA renders their message verbatim — it is composed by our own client code and is the only place the upstream status appears.
  A plain 422 reads "some of those values weren't accepted", which blames credentials that are fine.
- **A download client's connection test answers `200` with an optional `warning`** (`code` + `client_path`, `mapped_path`, `download_path`), when the connection works but new downloads would not be imported from where qBittorrent saves them.
  It warns only on proof, never fails the test, and the SPA words the code (`lib/save-warning.ts`).
  Rules in `docs/agents/downloads-and-imports.md`.
- **A search result's `download_url` is a sealed handle, not the indexer's link** (`restapi/release_handle.go`): AES-GCM under a key derived from the session secret, prefixed `slr1.`, opened by `toIndexerResult` on the way back in.
  The link carries the indexer's API key and search is a member endpoint.
  A plain link in a grab body still passes, held to the indexer allowlist by `checkReleaseSource`; `info_url` goes out through `otelx.RedactURL`.
  Rotating the JWT secret retires every outstanding handle; a grab carrying one answers `grab_rejected` saying to search again, not the missing-field 422.
- **A refused grab answers `422` with `code: grab_rejected`**, and the SPA renders that message verbatim (`errorText`, same arm as `connection_failed`).
  All seven grab handlers share it — `GrabMovieRelease`, `GrabEpisodeRelease`, `GrabSeasonRelease`, `GrabSeriesRelease`, `GrabMusicAlbumRelease`, `GrabMusicArtistRelease`, `GrabBookRelease` — over `download.ErrUntrustedSource`, `ErrNoWantedFiles` (video, and a discography pack none of whose folders matches a linked album that still wants a track; an album or book grab takes the whole torrent rather than refuse), `ErrClientFull` (the builtin engine at its `max_torrents`, 500 by default, with no imported torrent left to rotate out, or over it), `ErrNoSpace` (the free-space check, `download.space_check`), `ErrUnsafeTorrentName` (a `.torrent` whose name the engine's path guard refuses) and `ErrTorrentAlreadyExists` (the client already holds the torrent, or a live record tracks its hash; `errAlreadyInClient` names the release — it fell through to a bare 500 "internal error" until a re-grab of a season the queue showed downloading surfaced it).
  Without a code the SPA falls through `BY_CODE` to `byStatus(422)` and shows its generic "some of those values weren't accepted", which blames the request body: on the homelab, two anime episodes refused for `ErrNoWantedFiles` (the `SxxE<absolute>` keep-set gap) were indistinguishable from a malformed release payload, and the message naming the actual reason — the sentinel plus the caller's own release title — was discarded before it reached the screen.
  `errUnprocessable` still has no code by design; a 422 whose message is a *diagnostic* rather than field validation needs one, or the message never renders.
- **`replace_existing: true` on a music or book grab sets the record's `replace_mode = all`** (the field the importer already honours; the RSS upgrade arm sets `upgrades`).
  The old files go only **after** the new ones are placed and verified: per matched track for an album, per linked album that already had files for an artist pack, every file of the grabbed slot for a book (a replaced audiobook folder is removed whole, the other slot is never touched).
  A held or failed import leaves the originals.
  Accepted and a no-op on a title with no files.
- **`GET /requests/{id}/metadata` for an artist, book or series calls the same handler method as its lookup detail** (`GetMusicArtistLookup`, `GetBookLookup`), so the request panel and the add flow share one cache and one provider budget; 429 and 503 pass through and the SPA falls back to the title without retrying.
- **A release search no enabled indexer answered answers `502` (`504` when every one timed out) with `code: indexers_unavailable`**, never an empty `200`: the search handlers hand `indexer.Unavailable` errors to `responseError`, which builds the response, and the SPA renders the message (indexer names and what went wrong) verbatim.
  An indexer failing while another answers costs only its own results.
  The automatic missing searches stop their pass at the first such search and stamp no cooldown.
  A caller that hung up (the SPA aborts a release search nothing is watching) is logged as `499` at debug, not as a 500.
  Rules in `docs/agents/quality-scoring.md`.
- **A 422 for a title with no usable quality profile carries `code: no_quality_profile`** (`errNoQualityProfile`), for the same reason: the album and book-slot search/grab endpoints would otherwise fall to the SPA's generic 422 line.
- **A Hardcover `503` carries `code: hardcover_not_configured` or `code: hardcover_key_rejected`**, distinct from `rate_limited` (429).
  One helper builds it (`errHardcoverUnavailable`); a handler that returns the book provider's 503 with `errServiceUnavailable` leaves the SPA unable to tell a missing key from a refused one from an outage.
  Approving a book or series request answers the same codes (and `429`) and the request stays pending.
