# REST API

Streamline's API is the same one its own web UI uses — there's no privileged internal surface. Anything the SPA can do, you can do.

- [Interactive docs](#interactive-docs)
- [Authentication](#authentication)
- [Conventions](#conventions)
- [Endpoint map](#endpoint-map)
  - [Movies](#movies) · [Series](#series) · [Music](#music) · [Books](#books) · [People (cast)](#people-cast) · [Activity](#activity) · [Requests](#requests)
  - [Config-backed resources](#config-backed-resources) · [Torrents](#torrents-built-in-client) · [Transcoding endpoints](#transcoding-endpoints) · [Library](#library)
  - [Auth and users](#auth-and-users) · [Extensions](#extensions) · [Config, schedules, system](#config-schedules-system) · [Calendar](#calendar) · [Outside `/api/v1`](#outside-apiv1)
- [Media probe](#media-probe)
- [Transcoding](#transcoding)
- [Editing config](#editing-config)
- [Quality scoring](#quality-scoring)
- [Worked examples](#worked-examples)
- [Generating a client](#generating-a-client)

---

## Interactive docs

| URL | What |
| --- | --- |
| `/api/docs` | [Scalar](https://scalar.com) UI — browse and try endpoints |
| `/api/v1/openapi.yaml` | The raw OpenAPI 3.0.4 spec |

The spec is the source of truth: the Go server types are generated from it with `oapi-codegen`, so it can't drift from the implementation.

Base URL for everything below: `/api/v1`.

---

## Authentication

Two credentials work on `/api/v1/*`:

```bash
# API key — for scripts and long-lived integrations
curl -H "X-API-Key: $KEY" https://streamline.example.com/api/v1/movies

# Bearer JWT — for a session obtained by logging in
curl -H "Authorization: Bearer $JWT" https://streamline.example.com/api/v1/movies
```

Cookies are ignored on `/api/v1` **except** for same-origin browser requests (`Sec-Fetch-Site: same-origin`, or with that header absent a matching `Origin`, or for `GET`/`HEAD` a matching `Referer`) — that's how the SPA authenticates without holding a second credential. Anything outside a browser needs a key or a token.

Failures return `401` with a plain-text body, and `429` with `Retry-After` once one address has failed 20 times in 15 minutes. No redirects on the API surface.

> [!WARNING]
> API keys are **read-only on the identity surface**: any non-GET request under `/auth/me`, `/auth/password`, `/auth/invites`, `/auth/jwt`, `/account`, `/oauth`, `/users`, `/config/auth`, `/config/oidc` or `/extensions` (an extension's own `/extensions/{name}/api/...` excepted) returns `403` with a key — those actions need a session (Bearer JWT or the SPA cookie). `/account/extensions` needs one for its reads too, answering `401` to a key. The two credentials are otherwise equal on media and settings endpoints. That's why the key-creation example below authenticates with a JWT, not a key. `/backups` is closed to them entirely, reads included.

### Getting an API key

**Account settings → API keys**, or:

```bash
curl -X POST -H "Authorization: Bearer $JWT" -H 'Content-Type: application/json' \
  -d '{"name":"my-script","scope":"read","expires_in_days":90}' \
  https://streamline.example.com/api/v1/auth/me/api-keys
```

The raw key is returned **once**. `scope` is `read` (`GET` and `HEAD` only, whatever the owner's role — anything else answers `403`) or `full` (the owner's current role; an admin's full key is an admin key), and defaults to `full` when omitted. `expires_in_days` is `30`, `90` or `365`; omitted or `null`, the key never expires. Any other value answers `422`, as does a 21st unexpired key (`code: api_key_quota`). An expired key answers `401` like an unknown one. See [API keys](Authentication-and-SSO#api-keys).

### Getting a JWT

```bash
curl -c cookies.txt -X POST -H 'Content-Type: application/json' \
  -d '{"email":"you@example.com","password":"..."}' \
  https://streamline.example.com/auth/login
```

> [!IMPORTANT]
> Note the path: `/auth/login`, **not** `/api/v1/auth/login`. It returns `204` and sets `streamline_session`; the cookie's value is the JWT, so you can lift it out and use it as a Bearer token.

For anything non-interactive, use an API key instead.

---

### Calling the API from another website

A browser blocks a page on one address from reading an API on another unless the API allows that address. List the page's origin under `server.cors_origins` in the config file (`https://player.example.com`, no path, restart required) and Streamline answers its preflight requests and lets it read the answers, extension paths included. The page must sign in with `Authorization: Bearer` or `X-API-Key`: the session cookie is never accepted from another origin. Apps that are not browsers need none of this.

## Conventions

**Pagination.** Collection endpoints take `?page=` (default 1) and `?limit=` (default 20; 50 for requests, import rows, adoption proposals, metadata changes and missing files) and return an envelope (imports, adoption proposals, metadata changes and missing files answer `items` and `total` alone):

```json
{ "items": [ ... ], "total": 137, "page": 1, "limit": 20 }
```

`limit` must be **between 1 and 100** on every collection endpoint (200 for activity). A value outside that range is a `400` with a message naming the bound. Paginate against `total`, not against "fewer items came back than I asked for", or you will read the first page and stop.

```bash
# wrong: 400 "limit must be between 1 and 100"
curl ".../movies?page=1&limit=500"

# right: walk pages until you have `total`
curl ".../movies?page=1&limit=100"   # -> total: 621
curl ".../movies?page=2&limit=100"
# ...
```

Activity feeds use cursor pagination instead (`?cursor=`, `?limit=`), since they're append-only and time-ordered. `/users` (default limit 25), `/people`, `/episodes`, `/music/albums` and `/music/tracks` take a zero-based `?offset=` in place of `page`.

**Filtering and sorting.** `GET /movies` and `GET /series` filter, search and sort server-side — `?status=`, `?monitored=monitored|unmonitored`, `?query=` (substring over the titles, ignoring case and accents — `detective` finds `Détective Conan`, `coeur` finds `Cœur`), `?sort=` and `?order=`. `/series` additionally takes `?type=`. Doing this client-side means pulling the whole library first; these params exist so you don't have to.

**Movie list responses carry `file_summary`, not `media_files`.** The rollup gives you `file_count`, `size_bytes` and the largest file's parsed `resolution`/`codec` — enough for a list view, without a page of movies dragging in every file row it owns. Use `GET /movies/{id}` when you need the files themselves.

**Name-keyed resources.** Config-backed resources are addressed by name, not numeric ID:

```
/indexers/{name}          /download-clients/{name}
/media-servers/{name}     /quality-profiles/{name}
/schedules/{name}
```

Everything database-backed (movies, series, requests, users, imports) uses numeric IDs.

**Update verbs are not uniform.** Media servers use `PATCH`; indexers, download clients and quality profiles use `PUT`. This is a genuine inconsistency in the API, not a documentation error — check the spec if in doubt.

**Secrets are never returned.** Read views expose booleans — `api_key_set`, `password_set`, `client_secret_set` — instead of values. On update, sending a blank secret **preserves** the existing one rather than clearing it, so you can round-trip a config object without leaking or destroying credentials. The exception is a **move**: an update that sends a media server, download client or indexer to another address (or an OIDC provider to another issuer, where a path change counts too) (scheme, host or port — a path or letter-case change is not a move) must carry the secret again, or it is refused with `422` `code: secret_required`, so a typo in the host never hands a stored token to the wrong machine. A secret read from a `*_file` path cannot be moved through the API at all (`403` `code: secret_file_managed`): change the address in the config file. On a download client only the secret it authenticates with is asked for; the other one, unused, is dropped on a move.

**Sort direction follows the key.** `GET /series?sort=` defaults to the direction the key implies — `title` ascending, `year`, `rating`, `episodes` and `recent` descending, so "most episodes" means most. Pass `?order=asc|desc` to override. `sort=episodes` ranks by the same episode count the list response reports in `total_episodes` (monitored in a monitored show, or already on disk), not by every row the provider lists.

**Series counts leave the specials out.** `total_seasons`, `total_episodes`, `have_episodes` and `wanted_episodes` cover the numbered seasons only — season 0 is reported as its own entry in the detail response's `seasons` array, with its own counts, but never folded into the show's totals or into `status=missing`. `total_seasons` counts the seasons themselves, so a season the library follows no episode of still counts as one. A show whose only files are specials therefore reports `have_episodes: 0`: to ask whether it has files on disk, read the `seasons` array, not the rollup.

**`last_added` is the show's most recent import, not its add date.** `added_at` is when the show record was created; `last_added` (absent until a file has landed) summarises the newest batch — every file imported within an hour of the newest one — as `at`, `seasons`, `episodes` (within `seasons[0]`, omitted for a multi-season pack), `episode_title` for a single episode, `whole_season` when the batch filled its season, and `count`. Sort on `last_added.at` to order shows by arrival.

**The counts endpoints are faceted.** `GET /movies/counts` and `GET /series/counts` accept the same filter params as their list endpoints (`status`, `monitored`, `type`, `query`), and every tally comes back counted with the request's *other* filters applied and its own facet's filter left out. That is what lets a filter UI show how many titles each value would leave: counted against its own selection a facet zeroes every row but the chosen one, and nothing else can be picked. `query` is not a facet — it has no "all" row to keep selectable — so it narrows every tally.

Each facet carries its own `*_total` "all" row (`status_total`, `type_total`, `monitored_total`); the three diverge as soon as two facets are filtered, so read each from its own. `total` is separate again: the library, filtered by nothing. So are `wanted_episodes`, `downloading_episodes` and the movie `trend`. Called with no parameters the whole response is the unfiltered library, which is the shape older clients already expected.

**Errors** are `{"message": "..."}` with a conventional status: `400` bad request, `401` unauthenticated, `403` forbidden (usually not an admin), `404`, `409` conflict (already exists), `413` (`code: body_too_large`: a body over 1 MiB, or 24 MiB when an admin adds a torrent; the upload endpoints have no cap), `422` unprocessable, `500`. Some carry a stable `code` alongside the message when the caller needs to branch on the specific reason — `last_admin`, `self_delete_forbidden`, `email_exists`, `connection_failed` (a connection test's upstream diagnostic), `invalid_condition` (a custom-format condition that would not compile), `grab_rejected` (a grab the server refused — an untrusted download host, a release whose files match no wanted episode, a discography pack no folder of which matches an album that still wants a track, a built-in client at its `max_torrents` (500 by default) with nothing imported left to rotate out, a release that would not fit on the download client's disk (the [free-space check](First-Run-Setup#free-space-check)), a `.torrent` whose name the built-in engine refuses, an album `.torrent` that is one CUE disc image, a release the download client already holds, or a search result whose handle expired when the session secret rotated), `upload_rejected`, `upload_conflict` and `no_space` (an [upload](Uploading-files) the server refused, found busy or had no room for), `no_quality_profile`, `rate_limited` (a metadata provider's limit, with `Retry-After`), `provider_unavailable` (`502`, MusicBrainz cannot answer), `hardcover_not_configured` / `hardcover_key_rejected`, `indexers_unavailable` (a release search no enabled indexer answered: `504` when every one timed out, `502` otherwise; an indexer that fails while another answers only costs its own results). `connection_failed`, `invalid_condition`, `grab_rejected`, `indexers_unavailable`, `provider_unavailable`, `library_offline`, `library_online`, `library_accept_running`, `files_unknown`, `send_failed`, `not_sendable`, `no_device_email`, `assignment_rejected`, `edition_not_found`, `extension_unreadable` and the three upload codes carry a message composed for display, which the web UI shows verbatim (an `upload_conflict` also carries a `reason`, which the web UI translates instead); a coded error's `message` is otherwise still advisory.

A change to the files of an offline library root (rename, delete with files, upload, re-identify, applying album tags, import commit) answers `409` with `code: library_offline`. A book or series is refused only when a root holding its files is offline.

---

## Endpoint map

227 paths, grouped below. **Auth** is `Authenticated` (any logged-in user or valid credential, `request_only` included), `Member` (`admin` or `member` — a `request_only` caller gets 403) or `🔒 Admin`; the Requests group spells out the exact roles.

### Movies

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` | `/movies` | List movies (`?with_total=false` skips counting the matches and leaves `total` out) | Authenticated |
| `POST` | `/movies` | Add a movie | Member |
| `GET` | `/movies/counts` | Faceted counts (same filter params as the list) | Authenticated |
| `GET` | `/movies/selection` | Every movie `/movies` would list under the same filters (`?status=`, `?monitored=`, `?query=`), unpaged: `{ "items": [{ "id", "monitored", "file_count", "size_bytes" }] }`. What "select all" picks | Authenticated |
| `GET` | `/movies/{id}` | Fetch a movie | Authenticated |
| `PATCH` `DELETE` | `/movies/{id}` | Update / delete a movie (`?delete_files=true` also deletes its files) | Member |
| `POST` | `/movies/{id}/search` · `/search-now` · `/grab` · `/refresh-metadata` · `/rename` | Search, force a search (`/search-now` runs in the background and answers `202`; the outcome lands in the movie's history), grab, refresh metadata, or rename to the naming template (`?preview=true` returns the plan without applying it) | Member |
| `GET` | `/movies/{id}/play-on` | Links to play the movie on a media server | Member |
| `POST` | `/movies/{id}/reidentify` | Point the entry at a different TMDB title | 🔒 Admin |
| `GET` | `/movies/{id}/recommendations` | TMDB recommendations | Authenticated |
| `DELETE` | `/movies/{id}/files/{fileId}` | Delete a file (`409` `outside_library` when its stored path is outside the library root: nothing is deleted); a `{"remove_torrent": true}` body also removes the torrent it came from | Member |
| `GET` | `/search/movie?q=&year=` · `/search/movie/{tmdb_id}` | TMDB title lookup | Authenticated |

### Series

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` | `/series` | List (`?status=`, `?type=`, `?monitored=`, `?query=`, `?sort=`, `?order=`; `?with_total=false` skips counting the matches and leaves `total` out) | Authenticated |
| `POST` | `/series` | Add a series | Member |
| `GET` | `/series/counts` · `/series/lookup?query=` · `/series/lookup/{tvdb_id}` | Faceted counts (same filter params as the list), TVDB lookup | Authenticated |
| `GET` | `/series/selection` | Every show `/series` would list under the same filters (`?status=`, `?type=`, `?monitored=`, `?query=`), unpaged: `{ "items": [{ "id", "monitored", "have_episodes", "wanted_episodes" }] }`, specials left out of the counts. What "select all" picks | Authenticated |
| `GET` | `/episodes` | Episodes whose title holds `?query=` (accent-, case- and punctuation-folded), each naming its show, season and number; the exact title first, then titles starting with the query, then the rest, and within each the ones holding a file first, then most recently aired (`?limit=` 1-100, `?offset=`; no total, since only the search surfaces list them) | Authenticated |
| `POST` | `/series/specials/apply` | Apply `library.monitor_specials` to season 0 of every series, skipping seasons and episodes toggled by hand | 🔒 Admin |
| `GET` | `/series/{id}` | Fetch a series | Authenticated |
| `PATCH` `DELETE` | `/series/{id}` | Update (`monitored`, `quality_profile`, `preset`, `type`) / delete a series (`?delete_files=true` also deletes its files) | Member |
| `POST` | `/series/{id}/browse` · `/grab` | Search for complete/multi-season packs, or grab one | Member |
| `POST` | `/series/{id}/release-files` · `/series/{id}/seasons/{number}/release-files` | List a search item's files before grabbing it: the body is the item, unchanged. Fetches the `.torrent` from its indexer (one request) and answers each video file of at least 5 MiB with the `episode_id` its name points at (the matcher the import and file selection use), and every episode of the scope with `has_file`, `wanted` (what a grab without `replace_existing` fetches) and `in_release`. `404` for an unknown show or season; `422 code: files_unavailable` for a magnet whose file list could not be fetched from its peers (the built-in engine and Deluge ask them, for up to 30 seconds; qBittorrent and Transmission cannot), `torrent_unreadable` when the indexer does not hand the `.torrent` over | Member |
| `POST` | `/series/{id}/search` · `/refresh-metadata` · `/rename` | Search the wanted episodes in the background (`202`), refresh metadata, or rename (`?preview=true` as for movies) | Member |
| `GET` | `/series/{id}/play-on` | Links to play the series on a media server | Member |
| `POST` | `/series/{id}/reidentify` | Point the entry at a different TVDB show | 🔒 Admin |
| `PATCH` | `/series/{id}/seasons/{number}` | Update a season | Member |
| `POST` | `/series/{id}/seasons/{number}/search` · `/grab` | Search or grab a season | Member |
| `PATCH` | `/series/{id}/episodes/{episodeId}` | Update an episode | Member |
| `GET` | `/series/{id}/episodes/{episodeId}/credits` | The episode's guest stars and crew, read by the `tv-metadata-refresh` job | Authenticated |
| `POST` | `/series/{id}/episodes/{episodeId}/search` · `/grab` | Search or grab an episode | Member |
| `DELETE` | `/series/{id}/episodes/{episodeId}/file` | Delete the episode's file (`409` `outside_library` and `remove_torrent` as for movies; `404` when the episode is not one of series `{id}`'s) | Member |

Each of the three search scopes filters the indexer's answer to its own scope — an episode search returns that episode, a season search returns season packs of that season, a series search returns complete/multi-season packs. The episode search additionally carries `hidden_packs` (present only when non-zero): how many packs covering that episode it excluded, so an empty `items` can be told apart from "it only exists inside a pack".

### Music

| Method | Path | Description | Auth |
|--------|------|-------------|------|
| `GET` | `/music/search?query=` | Search MusicBrainz for artists; each hit carries `already_added`, `library_id`, `genre`, `area`, `since`. `429` (`code: rate_limited`, `Retry-After`) when MusicBrainz is limiting, `502` (`code: provider_unavailable`) when it cannot answer | Authenticated |
| `GET` | `/music/search/releases?query=&limit=` | Search MusicBrainz release groups by title or artist (2 to 200 characters, `limit` 1 to 20, `400` outside); each hit carries `mbid`, `title`, `artist`, `artist_mbid`, `year`, `type` and `already_added`. Memoised for 10 minutes. `429` (`code: rate_limited`) when MusicBrainz limits, `502` (`code: provider_unavailable`) when it cannot answer | Authenticated |
| `GET` | `/music/search/{mbid}` | The hit fields and the detail of one MusicBrainz artist: `overview` (`?lang=en\|fr`, English when that language has no article), `genres`, current `members`, `releases` | Authenticated |
| `GET` | `/music/artists` | Paginated list (`?page=`, `?limit=` 1-100, `?status=wanted\|downloading\|available`, `?monitored=monitored\|unmonitored`, `?genre=` as `/music/artists/counts` lists it, `?query=` accent-folded over name, sort name, aliases, genre and album titles and aliases, `?sort=recent\|name`, `?order=`); items carry their albums as tiles with no tracks; `?with_total=false` skips counting the matches and leaves `total` out | Authenticated |
| `GET` | `/music/artists/counts` | Faceted counts for the list's toolbar: each facet is counted with the other facets' filters applied, status and monitoring with their own `*_total` row; `genres` and `letters` (artists per letter under every filter) alongside; with no parameters, the whole library | Authenticated |
| `POST` | `/music/artists` | Add an artist by `mbid` (`monitor` defaults to `all`, optional `quality_profile`); `409` if already added, `422` for an unknown profile or policy, `429` when MusicBrainz is limiting, `502` (`code: provider_unavailable`) when it cannot answer | Member |
| `GET` | `/music/artists/{id}` | Fetch an artist with its discography: members, and every album with tracks, credits and personnel (a track's `artists` and `writers` come from `GET /music/artists/{id}/track-credits` or `GET /music/albums/{id}`) (`?lang=en\|fr` picks the overview) | Authenticated |
| `GET` | `/music/artists/{id}/track-credits` | The artists and writers of every track of the artist's discography, the per-track credits its detail leaves out; a track with neither is left out | Authenticated |
| `PATCH` | `/music/artists/{id}` | Update `monitor` (`all`, `future`, `manual`, `none`; re-applied to the existing albums, never touching their status; `all` and `future` monitor only the types in `library.music_monitored_types`) and `quality_profile` (`422` for an unknown name; empty clears to the default) | Member |
| `POST` | `/music/tags/retag` | Queue every file of every album with `tags_managed` on for a full rewrite of its tags by the `music-tag-sync` job (`202 {queued}`); `409 code: music_tags_off` when `library.music_tags.mode` is `off` | 🔒 Admin |
| `POST` | `/music/monitored-types/apply` | Re-apply every `all`/`future` artist's monitor policy under the current `library.music_monitored_types`, skipping albums whose flag was set by hand; answers `monitored`, `unmonitored` (albums changed) and `types` | 🔒 Admin |
| `DELETE` | `/music/artists/{id}` | Remove an artist; `?delete_files=true` also deletes files from disk | Member |
| `POST` | `/music/artists/{id}/refresh-metadata` | Re-fetch the artist and its release-group list from MusicBrainz, then every album in the background; new release groups follow the monitor policy, and a change that touches what an album's files are matched against is left for an admin under `/metadata-changes`. `429` and `502` as for an add | Member |
| `POST` | `/music/artists/{id}/rename` | Rename every track file of the artist to `library.music_naming` from database metadata (`?preview=true` returns the plan without applying it); `{artist_id, operations}` | Member |
| `POST` | `/music/artists/{id}/search-now` | Search and grab the artist's wanted, released albums in the background. `202` | Member |
| `POST` | `/music/artists/{id}/browse` | Search the indexers for the artist's discography packs; items are plain search results | Member |
| `POST` | `/music/artists/{id}/release-files` | List a discography pack's files before grabbing it: the body is a browse item, unchanged. Fetches the `.torrent` (one indexer request) and reads it as the pack import will: audio grouped by album folder (disc subfolders fold in), each folder matched by title, and year when it names one, to an album of the artist. `albums` is what the grab links and fills (monitored, released, hydrated, still wanted, paused or failed — empty means the grab would be refused), each with its tracks' `has_file` and `in_release`; `folders` marks each audio folder `waiting` or skipped. Folder to album is the import's own rule; file to track reads names, the import reads tags. Same `422` codes as the album route | Member |
| `POST` | `/music/artists/{id}/grab` | Grab a discography pack: the item of a browse, unchanged. `202`; `422 grab_rejected` when no album of the artist can take it | Member |
| `GET` | `/music/albums` | Albums whose title holds `?query=` (accent-, case- and punctuation-folded), each with its artist's id and name; the exact title first, then titles starting with the query, then the rest, and within each the ones holding a file first, then monitored, then newest (`?limit=` 1-100, `?offset=`; no total, since only the search surfaces list them; `?type=` keeps only those release types, repeated for several, `400` for an unknown one) | Authenticated |
| `GET` | `/music/tracks` | Tracks whose title holds `?query=` (accent-, case- and punctuation-folded), each with its album's id, title and type and its artist's id and name; the exact title first, then titles starting with the query, then the rest, and within each the ones holding a file first, then those of a monitored album, then the newest album (`?limit=` 1-100, `?offset=`; no total, since only the search surfaces list them) | Authenticated |
| `GET` | `/music/albums/{id}` | Fetch an album with its tracks, credits and personnel (the object an artist detail embeds) | Authenticated |
| `PATCH` | `/music/albums/{id}` | Update `monitored` (monitoring the album monitors every one of its tracks); never changes the artist's policy, and `/music/monitored-types/apply` leaves the album alone afterwards until the artist's `monitor` is next changed. Also the album's tag settings: `tags_managed`, and `tag_overrides` (tag name to values, written over the library's tags in every file; an empty list removes the tag; `422` for a key that is not a tag name); turning the first on, or sending the second, queues the album's files unless tagging is off | Member |
| `DELETE` | `/music/albums/{id}` | Remove an album MusicBrainz no longer has under its release group (a refresh recorded it removed or merged, or its release group now answers not found or as another one); `409 album_listed` for any other, which a refresh would add back. `?delete_files=true` also deletes its files from disk and its torrents with their data (`409 outside_root` when a file lies outside the music root, nothing deleted) | Member |
| `GET` `PUT` | `/music/albums/{id}/editions` | The releases the album can follow, oldest first, with `current` (the one its tracks came from) and `chosen` (the one a person picked, empty when Streamline picks) / make it follow one: `{release_mbid}`, empty for the automatic pick. The tracks are fetched again before the `204`, and a track holding a file is kept even when the release does not list it; `422 code: edition_not_found` for a release outside the album. Both ask MusicBrainz: `429`, or `502` when it cannot answer | Member |
| `GET` | `/music/albums/{id}/tags` | Read every file of the album and compare it, key by key, with what Streamline would write (`same`, `differs`, or `kept` for a key it leaves alone), in the format's own keys; with the file's writer state, the album's and track's overrides, and the instance's mode | Member |
| `POST` | `/music/albums/{id}/tags/apply` | Rewrite every file of the album now, managed or not (`202 {queued}`; a file a torrent still holds waits); `409 code: music_tags_off` when tagging is off | Member |
| `PATCH` | `/music/tracks/{id}` | `tag_overrides` replaces the track's own tags, written over the album's and the library's tags for its files. `monitored` monitors or stops monitoring the track: a track of an unmonitored album monitors the album with that track alone, and stopping the album's last monitored track stops monitoring the album; the album's status moves between `wanted`, `failed` and `available` to match. Either field or both, `422` with neither; `204` | Member |
| `POST` | `/music/albums/{id}/search` | Search the indexers for one album; plain search results, ranked, with the releases the profile rejects, and those whose name reads as another album or artist, kept at the end flagged `rejected` and `reject_reason` | Member |
| `POST` | `/music/albums/{id}/release-files` | List a search item's files before grabbing it: the body is the item, unchanged. Fetches the `.torrent` from its indexer (one request) and answers each file with the `track_id` its name points at, and every track of the album with `has_file` and `in_release`. Matched by name, where the import matches by tags, so a preview. `422 code: files_unavailable` for a magnet whose file list could not be fetched from its peers (the built-in engine and Deluge ask them, for up to 30 seconds; qBittorrent and Transmission cannot), `torrent_unreadable` when the indexer does not hand the `.torrent` over | Member |
| `POST` | `/music/albums/{id}/upload/preview` | Preview an upload before sending it: the body is `{files: [{path, size, tags}]}` (at most 5000), `tags` being the file's own as TagLib names them, each an array of values (`TITLE`, `ALBUM`, `TRACKNUMBER`, `DISCNUMBER`), optional. Answers like `release-files`: each file with the `track_id` it points at, and every track with `has_file` and `in_release`. `tracks_pending: true` and no per-track match for an album not hydrated yet. Matched as the import does, by tags then by name; without `tags`, by name only. Answers what the upload would refuse before anything is sent: `409 upload_conflict`, `422 no_space`, `422 upload_rejected`. `verdict` is what the import would decide: `outcome` `import`, `review` (it would hold the upload for `reasons`, the same items as `hold_reasons` on the queue) or `nothing` (it would place no file); only the audio quality is left to the import. Send the upload's own `?replace_existing=` | Member |
| `POST` | `/music/artists/{id}/upload/preview` | Same for a discography, `verdict` included: files grouped by album folder, each folder matched to any album of the artist (monitored or not, any type), or skipped | Member |
| `POST` | `/music/albums/{id}/upload` · `/music/tracks/{id}/upload` · `/music/artists/{id}/upload` | Upload files, `multipart/form-data` with one `file` part per file (its filename the path relative to the folder). Query: `replace_existing`, `title` (default `Upload`). A track takes exactly one audio file and needs `replace_existing` when it already has one. `202 {record_id}`, with `skipped_folders` for an artist; `409 upload_conflict`, `422 upload_rejected`, `422 no_space`. See [Uploading files](Uploading-files) | Member |
| `POST` | `/music/albums/{id}/grab` | Grab a chosen release: an item of a search, unchanged. Without `replace_existing` the import fills only the tracks that have no file and leaves the others in place; with it, the tracks the release covers are replaced once the new files are verified. `202` with no body | Member |
| `POST` | `/music/albums/{id}/search-now` · `/music/tracks/{id}/search-now` | Run one search-and-grab pass for the album (a track searches its album). `202`; a no-op for an album that is not wanted (available, failed or already downloading) or is upcoming | Member |
| `DELETE` | `/music/tracks/{id}/file` | Delete the track's files from disk and the library, and put an available album back to wanted when the track is monitored; `409` when a path is outside the music root | Member |
| `GET` `POST` | `/music/quality-profiles` | List / create music quality profiles | Authenticated / 🔒 Admin |
| `PUT` `DELETE` | `/music/quality-profiles/{name}` | Update / delete a music quality profile | 🔒 Admin |
| `POST` | `/music/quality-profiles/{name}/default` | Make this the default music profile; the way out of the `409` a delete of the default answers | 🔒 Admin |

Adding an artist is two-phase: the request fetches only the artist and its release-group list (`1 + ceil(n/100)` MusicBrainz requests) and answers `201` with one stub album per release group and `hydrating: true`. Tracks, credits, covers, the Wikipedia overview and the photo arrive in the background; poll the detail (`tracks_pending` marks an album still waiting) until `hydrating` is false. MusicBrainz allows one request per second process-wide, shared with every lookup, so the background work yields to interactive requests and spends at most half the budget, about four seconds per album. Poster URLs are not in the payloads: clients build `/posters/artists/{id}/poster.jpg` and `/posters/albums/{id}/poster.jpg` themselves, and `/posters/lookup/...` for a hit not yet added.

An album search or an artist browse answers `422` with `code: no_quality_profile` when there is no usable profile; a refused grab answers `422` with `code: grab_rejected`. A grab flips the album (or, for a pack, every album it links) to `downloading`. The `status` of an album is `upcoming` while it is wanted and dated after today; that of an artist is the rollup over its monitored, non-upcoming albums.

A music quality profile is `{name, tiers, preferred, upgrade_allowed, is_default}`: `tiers` are the quality tiers it accepts, drawn from `hires`, `lossless`, `high`, `standard`, `low` and returned best first, and `preferred` (one of `tiers`, else `422`) is the tier an upgrade stops at. `is_default` marks the profile an artist with an empty `quality_profile` resolves to; deleting it is a `409`, and the first profile created while none resolves becomes the default. `PUT` takes the same body as `POST` and ignores the name in the body.

A music release in a search result carries `source` as a display label (`FLAC 24/96`, `MP3 V0`, `AAC 256`) and `audio_tier` when the release name states its quality; a release that states none stays in the list with `rejected: true` and `reject_reason`. A grab body also accepts `replace_existing: true`: the old files of the tracks the release matches go only after the new ones are placed and verified (for an artist pack, only on the albums that already had files).

### Books

| Method | Path | Description | Auth |
|--------|------|-------------|------|
| `GET` | `/books/search?query=&type=` | Search Hardcover for books and series to add (`type` is `book`, `series` or `all`, the default; at least 2 characters). Three Hardcover requests (book search, series search, one batch over every candidate series), one with `type=book`, memoised for 5 minutes. A series is also found through any book whose title, in any language, is the query (searching "Fondation" lists Asimov's Foundation series); series with no volumes are left out. Series named like the query and series reached through a book of that exact title come first and are never cut, then books, then the other series, capped at 20. Each hit carries `already_added` and its `library_id`; a series hit also carries `slug` (for `https://hardcover.app/series/{slug}`), `cover_book_ids` (up to three Hardcover book ids for a fanned cover, via `/posters/lookup/books/{id}/poster.jpg`) and, when found through a translated title, `matched_title` | Authenticated |
| `GET` | `/books/search/{hardcover_id}?type=book\|series` | One hit plus its detail (overview, genres, pages, editions, `volume_book_ids`), memoised for 10 minutes; also the book arm of `GET /requests/{id}/metadata` | Authenticated |
| `GET` | `/books` | The shelf: standalone books and series merged into one paged list (`?page=`, `?limit=` 1-100, `?status=`, `?author=`, `?format=`, `?kind=` comma list, `?query=`, `?sort=added\|title\|year`, `?order=`). `type` says which an item is; ids are only unique per `type`. A series volume is never an item of its own; `?with_total=false` skips counting the matches and leaves `total` out | Authenticated |
| `GET` | `/books/counts` | Faceted counts (status, author, format), each with its own `*_total`; with no parameters the whole library | Authenticated |
| `POST` | `/books` | Add a book by `hardcover_id` (one Hardcover request; optional `monitor` `both\|ebook\|audiobook\|none` and `quality_profile`). `404` for an unknown Hardcover id, `409` if already in the library, `422` for an unknown monitor or profile, `429` with `Retry-After` and `code: rate_limited`, `503` without a Hardcover key | Member |
| `GET` | `/books/{id}` | A book with its contributors, editions and the two format slots (state, edition, file, live progress, a replacement under way) | Authenticated |
| `PATCH` | `/books/{id}` | `monitor`, `preferred_language`, `quality_profile` (empty clears), `kind`, and the pair `format` + `edition_id`; `422` for anything it cannot apply. Changing the edition of a slot that holds a file queues a replacement | Member |
| `DELETE` | `/books/{id}` | Remove a book; `?delete_files=true` also deletes files. A series volume answers `409` with `code: series_volume`: it goes with its series | Member |
| `POST` | `/books/{id}/refresh-metadata` | Re-read the book from Hardcover (one request); `404`, `429`, `503` | Member |
| `POST` | `/books/{id}/rename?preview=` | The rename plan of a book's files, applied unless `preview=true` | Member |
| `POST` | `/books/{id}/search?kind=ebook\|audiobook` | Interactive search; `kind` omitted searches both slots and merges them. Flat releases (`slot`, the upper-case container in `source`, `bitrate_kbps` for an audiobook), rejected ones kept at the end with `rejected` and `reject_reason`. The language tag of a release is shown, never filtered on | Member |
| `POST` | `/books/{id}/upload/preview` | Which of the files would be kept: `{files: [{path, size, outcome}]}` with `outcome` `kept`, `ignored` or `refused`. An ebook keeps the one file the quality profile prefers. The body is `{files: [{path, size}]}` and the `slot` query parameter is required | Member |
| `POST` | `/books/{id}/upload?slot=ebook\|audiobook` | Upload the slot's files, `multipart/form-data`; `slot` is required, `replace_existing` and `title` as on a music upload. `202 {record_id}`; same errors as the music upload, plus `422 upload_rejected` for a book not hydrated yet and `422 no_quality_profile` | Member |
| `POST` | `/books/{id}/grab` | Grab a release: a search item, unchanged (`slot` included). The slot is read from the release's container; a `slot` that disagrees answers `422` `code: grab_rejected`, and `?kind=` disagreeing with the body's `slot` answers `400`. `replace_existing: true` removes the slot's old files once the new ones are placed. `202` with no body | Member |
| `POST` | `/books/{id}/search-now?kind=` | Search the monitored wanted slots in the background and grab the best release; `202 {queued}` is how many slots, `400` for an unknown `kind` | Member |
| `POST` | `/books/series` | Add a series by `hardcover_id` (optional `monitor` `all\|future\|none`, `quality_profile`). Two Hardcover requests on the HTTP request, the first 20 volumes hydrated and a stub for every other position; the answer has `hydrating: true` and the rest is filled in the background | Member |
| `GET` | `/books/series/{id}` | A series with its volumes, contributors, `edition` and the `editions` it can be switched to; `hydrating` is true while a volume is still a stub (clients poll). `cover_ids` are the first three hydrated volumes, for a fanned cover; `hardcover_slug` builds `https://hardcover.app/series/{slug}` | Authenticated |
| `PATCH` | `/books/series/{id}` | `monitor` (applied to every volume's ebook slot), `quality_profile` (written through to every volume), `edition` (must be one of `editions`; re-picks only volumes without an ebook file) | Member |
| `DELETE` | `/books/series/{id}` | Remove a series with its volumes; `?delete_files=true` also deletes files | Member |
| `POST` | `/books/series/{id}/refresh-metadata` | Re-read the series and its volumes (`1 + ceil(N/20)` requests), adding volumes the skeleton gained | Member |
| `POST` | `/books/series/{id}/rename?preview=` | The rename plan over every volume | Member |
| `POST` | `/books/series/{id}/search-now` | Search the wanted volumes with one series query; `202 {queued}` | Member |
| `POST` | `/books/{id}/send` | Email the book's ebook (EPUB, else PDF) to the caller's `device_email`. `204`; `422` `not_sendable` or `no_device_email`, `503` `smtp_not_configured`, `502` `send_failed` with the mail server's reply | Authenticated |
| `POST` | `/books/series/{id}/send` | Plan the series' sendable volumes into emails (first fit under `smtp.max_message_size_mb` and 25 attachments), answer with the plan and the `skipped` volumes, and send in the background; a failed email is only logged. `422` `not_sendable` when no volume can be sent. See [Send to Kindle](Send-to-Kindle) | Authenticated |
| `GET` `POST` | `/books/quality-profiles` | List / create book quality profiles | Authenticated / 🔒 Admin |
| `PUT` `DELETE` | `/books/quality-profiles/{name}` | Update / delete a book quality profile | 🔒 Admin |
| `POST` | `/books/quality-profiles/{name}/default?kind=novel\|bd\|comic\|manga` | Make this the default profile for one book kind (`kind` is required) | 🔒 Admin |

A book quality profile is `{name, upgrade_allowed, ebook: {formats, preferred}, audiobook: {formats, preferred, min_bitrate}, default_for}`: one profile covers both slots, `upgrade_allowed` is one switch for both, ebook `formats` come from `EPUB`, `AZW3`, `MOBI`, `PDF`, `CBZ`, `CBR` and audiobook `formats` from `M4B`, `MP3`, `M4A`, `FLAC` (upper case, best first), `preferred` must be one of the slot's `formats` and `min_bitrate` is kbps from `0` (no floor) to `1024`, else `422`. A book with no profile of its own takes the default of its kind, so `default_for` lists the kinds a profile is the default of; deleting a profile that is any kind's default is a `409`. A grab body also accepts `replace_existing: true`: every file of the grabbed slot is replaced after the new one is placed and verified, and the other slot is never touched.

A slot with no usable quality profile answers `422` with `code: no_quality_profile`, and a refused grab `422` with `code: grab_rejected`. The grab flips the slot to `downloading`. A book's profile is its own, else its series', else the default of its kind.

Books come from Hardcover, which needs `metadata.hardcover_api_key`. Without it the search, add, refresh, request-approve and metadata-change follow endpoints answer `503` with `code: hardcover_not_configured`, and with `code: hardcover_key_rejected` when a key is set but Hardcover refused it, while browsing the library keeps working. A rate-limited Hardcover is a separate `429` (`code: rate_limited`). The key itself is `hardcover_api_key` on `PATCH /config/metadata` (write-only, restart required, like the TMDB and TVDB keys); the view carries `hardcover_api_key_set` and `hardcover_api_key_file_managed`. There are no authors to follow: people are credits on a book or a series. Poster URLs are not in the payloads: clients build `/posters/books/{id}/poster.jpg` (a series uses its `cover_ids`, shelf items included, a book its own id), `/posters/authors/{author_id}/poster.jpg` for the author, writer and artist credits, and `/posters/lookup/books/{hardcover_id}/poster.jpg` for a lookup hit not in the library yet.

### People (cast)

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` | `/people` | List the cast and crew credited on a movie or series of the library (`?query=`, `?limit=`, `?offset=`) | Authenticated |
| `GET` | `/people/{id}` | One person's movie and series credits | Authenticated |

People are rows of their own, related to titles through a `credits` table — one row per person-on-a-title, carrying the character (or the `job` of a crew member) and the billing order. **`id` is that person row, and the only key `/people/{id}` accepts.** It is not a provider id: series cast comes from TVDB and carries no TMDB id at all, so keying the endpoint on `tmdb_id` merged every such actor into a single fictitious person. `tmdb_id` and `tvdb_id` both ride along on the person as data — either is `0` when that provider never named them.

A person is listed only while something credits them. `credits` counts library items — movies plus series — not credit rows, so a person listed twice on one title counts once. The list is ordered by `credits` descending, then by name; `query` folds accents, case and punctuation on both sides, so `?query=beatrice` finds "Béatrice Dalle".

`/people` pages with `limit` (1..100, default 20) and a zero-based `offset` rather than `page`, and answers `{ "items": [...], "limit": N, "offset": N }` (no total: only the search surfaces list people). Each item:

```jsonc
{
  "id": 42,                                                // persons row — link with this
  "tmdb_id": 1234,                                          // 0 when TMDB never named them
  "tvdb_id": 0,                                             // 0 when TVDB never named them
  "name": "Béatrice Dalle",
  "profile_url": "https://image.tmdb.org/t/p/w185/…jpg",    // omitted when empty
  "credits": 3,

  // Biographical fields — every one optional, every one omitted when empty
  "biography": "French actress born in Brest…",
  "known_for": "Acting",                                    // TMDB only
  "birthday": "1964-12-19",
  "deathday": "1852-11-27",                                 // absent while alive
  "place_of_birth": "Brest, Finistère, France",
  "imdb_id": "nm0001102",
  "instagram_id": "beatricedalle",                          // handle, not a URL
  "twitter_id": "beatricedalle"                             // handle, not a URL
}
```

The biographical block is filled in from the person's own provider record when a title crediting them is ingested, and every field is optional. An empty value is **omitted**, never sent as `""`, so a client should treat absent and empty the same.

Two sources, two shapes of gap:

- **TMDB** (movie cast) supplies all of them, subject to what the provider itself holds.
- **TVDB** (series cast) has no known-for department at all — a series-sourced person never carries `known_for` — and usually no socials either. That is the provider, not a failed fetch; there is no fallback and nothing is synthesised.

`birthday` and `deathday` are the provider's own strings, normally `YYYY-MM-DD`. They are not `date`-typed: both providers return partial and malformed values ("1984", ""), and they are passed through as given rather than dropped.

The fetch happens **once per person, ever**. An actor credited on thirty titles costs one provider call, not thirty, and the pass runs after the title's write has committed, so it can never fail an add or a refresh; after an add it runs in the background, once the add has answered. A lookup that errors leaves the person unenriched and the next metadata refresh of a title crediting them retries — which is why a person can be listed with none of these fields for a while.

```jsonc
// GET /api/v1/people/42
{
  "id": 42,
  "tmdb_id": 1234,
  "tvdb_id": 0,
  "name": "Béatrice Dalle",
  "profile_url": "https://image.tmdb.org/t/p/w185/…jpg",  // omitted when empty
  // …the same optional biographical fields as the list item
  "biography": "French actress born in Brest…",
  "movies": [{ "movie": { /* Movie */ }, "character": "Betty" }],
  "series": [{ "series": { /* TVShow */ }, "character": "Herself" }]
}
```

`character` belongs to the pairing, not to the person: the same actor carries a different one per title. A crew credit carries `job` beside an empty `character`. An `id` no person row occupies is a `404`.

The series objects carry no `seasons` array — the credit query leaves the episode tree unloaded — but they do carry the same pre-aggregated rollup the series list sends (`total_seasons`, `have_episodes`, `total_episodes`, `wanted_episodes`, `downloading_episodes`, `importing_episodes`). Those counts are what a client badges a credit with, and sending the show without them is not the same as sending zeros: a client reading an absent count as zero labels a complete show as missing.

The `cast` array on a stored movie or series (`GET /movies/{id}`, `GET /series/{id}`), and the `crew` array beside it (`job` and `department` in place of `character`), are served from the same credits, in billing order, and each entry carries `person_id` — the key to `/people/{id}`. A cast entry from a **provider lookup** of a title the library does not hold (`/search/movie/{tmdb_id}`, `/series/lookup/{tvdb_id}`, an expanded request row) has no person row behind it and so omits `person_id`; it still carries `person_url` to the provider's own page.

### Activity

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` | `/activity` | Event feed (movies, episodes, series, artists, albums, books and book series; filter with `?movie_id=`, `?series_id=`, `?artist_id=`, `?book_id=` or `?book_series_id=` — a series, artist or book series also matches its episodes', albums' or volumes' events; also `?type=`, `?since=` and `?before=`). `download_id` names the download record an event came from (its grab, completion, failure, hold and import), set only while that record is on the queue or in the history | Authenticated |
| `GET` | `/activity/queue` · `/activity/history` | Queue and history views. A queue entry carries `idle_seconds` (how long it has received nothing), `can_replace`, and for a stalled one `next_step` (`replace`, `refuse`, `search_again`, `stays`, `unmarked`, `old_client`, `other_download`, `client_hold`, `limit`) with `next_step_at`, or for `client_hold` `next_step_release`; a history entry `replaced_by` (history is cursor-paged and carries `total`, every terminal record). Each entry names what it is for: `movie`, `episode` (show + season/episode of the one episode the record is filed under, and `scope`: `episode`, `season` or `series`, what the download covers; absent on a record made before the field existed), `album` (with its artist), `track` (beside its `album`, for an upload to one track), `artist` (a discography pack, with the number of albums it covers) or `book` (with the slot it fills and, for a volume, its series); `movie` is always present and is an empty placeholder on every non-movie record. `torrent_hash` is the record's lower-case info hash in its `download_client`, absent when it has none; under the built-in client it is the key of `/torrents/{hash}` | Authenticated |
| `GET` | `/activity/history/{id}` | One history entry (404 unless the record is completed or failed) — for a record further back than the loaded pages | Authenticated |
| `DELETE` | `/activity/queue/{id}` · `/activity/history/{id}` | Remove a queue or history entry. `?blocklist=true` on a queue entry also blocks its release for the title; removing the history entry of a blocked release allows it again | 🔒 Admin |
| `POST` | `/activity/queue/{id}/replace` | Replace a download with the best other release, whoever picked it, and block the current one. `200 {id, title}` once the client took the new one; on any error nothing changed: `422` `code: no_other_release` or `grab_rejected`, `409` `code: not_replaceable`, `replace_busy` or `still_downloading`, `502`/`504` `code: indexers_unavailable`. Takes as long as the indexers do | 🔒 Admin |
| `GET` | `/activity/blocklist` | The blocked releases, newest first (`page`, `limit` 1–100, `total`): history entries with `blocked_at` and `blocked_reason` (`held`, `by_hand`, `unusable`, `stalled`) | Authenticated |
| `POST` | `/activity/history/{id}/block` | Block a finished or failed download's release for its title (`409` when it is blocked already, or was an upload) | 🔒 Admin |
| `DELETE` | `/activity/blocklist/{id}` | Allow a blocked release again; its history entry stays (`404` when it is not blocked) | 🔒 Admin |
| `POST` | `/activity/queue/{id}/pause` · `/resume` · `/activity/history/clear-completed` | Pause/resume a download, or clear completed history (a record whose torrent a client still seeds is kept; `503` and nothing cleared when a client cannot be listed) | 🔒 Admin |
| `GET` | `/activity/pending` | List adoption proposals (`page`, `limit` 1–100, default 50; `total` counts them all) | Authenticated |
| `GET` | `/activity/pending/{id}/preview` | What importing a series proposal would do, file by file (`409` for any other, `422` `code: connection_failed` when its download client cannot list the files) | Authenticated |
| `POST` | `/activity/pending/{id}/import` · `/replace` · `/ignore` | Decide a proposal | 🔒 Admin |
| `POST` | `/activity/pending/{id}/identify` | Name the title behind an unidentified proposal: `kind` (`movie`, `series`, `album`, `book`) with `provider_id`, or `mbid` for an album; the title is added when the library lacks it. `409` when the proposal is already matched | 🔒 Admin |
| `DELETE` | `/activity/pending/{id}` | Forget a proposal so its torrent can be adopted again | 🔒 Admin |
| `POST` | `/downloads/{id}/resolve` | Release a held download (see [Resolving a held download](#resolving-a-held-download)) | 🔒 Admin |
| `GET` | `/downloads/{id}/track-plan` · `/folder-plan` | A held album's files, each with the track it would most likely fill / a held discography pack's folders, each with the album it names. `409` for a record that is not held or not of that kind | 🔒 Admin |
| `POST` | `/activity/history/{id}/retry` | Re-run a failed import — clears the attempt counter and re-queues the record (`409` when its release is blocked, and unless it failed and its files are still there: `retryable` on the history entry) | 🔒 Admin |
| `GET` | `/metadata-changes` | Provider changes a refresh left for you (`media=music\|series\|movies\|books`, `kind`, `page`, `limit` 1–100); each names its item (`owner`) and what changed (`details`) | 🔒 Admin |
| `GET` | `/metadata-changes/counts` | Pending changes by media and by kind | 🔒 Admin |
| `POST` | `/metadata-changes/{id}/follow` | Apply the provider's change; `409 not_followable` for an item the provider removed, `409 change_conflict` when it cannot be applied as it stands; a book's change answers `404` when Hardcover no longer has the book, and `429` or `503` as the other Hardcover calls, staying listed to follow again. `?delete_files=true` on a `tracks_unlisted` change removes the tracks' files from disk too (`409 outside_root` when one lies outside the music root, nothing deleted; `422 delete_files_unsupported` on any other kind) | 🔒 Admin |
| `POST` | `/metadata-changes/{id}/keep` | Keep the item as it is; the same change is not asked again | 🔒 Admin |

### Requests

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` `POST` | `/requests` | List (`?status=`, `?page=`, `?limit=` 1–100, default 50) / create requests (`409` `code: duplicate` for a title already requested or in the library). `?media_type=` takes a comma list (`book,book_series`; an unknown member is a `400`). A request is a `movie`, `tvshow`, `artist` (by `media_mbid`), `album` (by the release-group `media_mbid`, with `artist_mbid` and `artist_name` as display hints; the response carries the requester's wording as `requested_as` and the verified artist after approval, and approving answers `422` `code: album_not_found` when the release group is not on its artist), `track` (listed only: an extension files it, with the recording as `media_mbid` and the album's release group as `album_mbid`; approving answers `422` `code: track_not_found` when no edition of the album holds the recording, or when the album is already followed on an edition that lacks it), `book` or `book_series` (by Hardcover `media_id`) | Any (scoped for `request_only`) |
| `GET` | `/requests/counts` · `/requests/{id}/metadata` | Counts, request metadata (an artist, book or series request answers the same detail as its lookup, an album or a track request its artist's; `429` / `502` / `503` mean the provider is out of budget, not answering or unconfigured) | Any (scoped for `request_only`) |
| `POST` | `/requests/{id}/approve` | Approve a request with the reviewer's `quality_profile` (empty means the medium's default; a name outside the medium's profiles is a `422`; `429` with `Retry-After` when a book or series request hits Hardcover's limit, `503` without a Hardcover key; the request stays pending). An artist is added monitored `all`, a book `both`, a series `all`; the request turns `available` on the first imported album, or the first imported slot or volume | admin, member |
| `POST` | `/requests/{id}/deny` · `/reopen` | Deny a `pending` request, or reopen a `denied` one. Like approving, each starts from one status only: anything else is a `409` with `code: request_state`, as is reopening while another request for the title is open | admin, member |

### Config-backed resources

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` `POST` | `/indexers` · `/download-clients` · `/media-servers` | List / create | 🔒 Admin |
| `GET` | `/quality-profiles` · `/custom-formats` | List | Authenticated |
| `POST` | `/quality-profiles` · `/custom-formats` | Create | 🔒 Admin |
| `GET` | `/media-servers/{name}` · `/custom-formats/{name}` | Fetch by name; the other resources are read from their list | 🔒 Admin / Authenticated |
| `DELETE` | `/{resource}/{name}` | Delete by name | 🔒 Admin |
| `PUT` | `/indexers/{name}` · `/download-clients/{name}` · `/quality-profiles/{name}` · `/custom-formats/{name}` | Replace | 🔒 Admin |
| `PATCH` | `/media-servers/{name}` | Update | 🔒 Admin |
| `POST` | `/indexers/test` · `/download-clients/test` · `/media-servers/test` | Test an unsaved config. A download client answers `200` with a JSON object, see below | 🔒 Admin |
| `POST` | `/indexers/{name}/test` · `/download-clients/{name}/test` · `/media-servers/{name}/test` | Test a saved one. Same answer | 🔒 Admin |
| `POST` | `/custom-formats/test` | Evaluate a draft condition set against a sample release | 🔒 Admin |
| `POST` | `/media-servers/discover` | List libraries/sections for a draft (body carries the token) | 🔒 Admin |
| `POST` | `/media-servers/{name}/discover` | Same, for a saved server, using its stored token | 🔒 Admin |
| `POST` | `/quality-profiles/{name}/default` | Make this the default profile. `?media=movie\|series` picks which; absent sets both | 🔒 Admin |
| `GET` | `/cardigann/catalog` · `/cardigann/catalog/{file}` | The built-in tracker definitions read from Prowlarr/Indexers, and one definition with the settings an indexer running it takes (`?indexer=<name>` describes the version that indexer is pinned to). `503 catalog_unavailable` when GitHub cannot be reached | 🔒 Admin |
| `POST` | `/indexers/{name}/captcha` · `/indexers/{name}/login` | Load a built-in indexer's login captcha (`204` when none is shown), then log it in with `{token, answer}` — or log in straight away with no body | 🔒 Admin |
| `GET` | `/cardigann/updates` | Definition updates held for approval, each with its diff | 🔒 Admin |
| `POST` | `/cardigann/updates/{file}/approve` · `/reject` | Pin the indexers a held update is for to its commit, without the settings it drops, or keep the version they have. Approving answers `403` on a read-only configuration: set the update's `commit` as their `cardigann.commit` in the file instead, and remove what its `reasons` say it drops | 🔒 Admin |

A download client test that succeeds answers `{}`, or a `warning` when the connection works but new downloads would not be imported from where the client saves them (qBittorrent only). `code` is `manual_management`, `category_no_path`, `folder_unreachable` or `outside_allowed_roots`:

```json
{"warning": {"code": "manual_management", "client_path": "/downloads", "mapped_path": "/downloads", "download_path": "/data/torrents"}}
```

A built-in indexer (`protocol: cardigann`) is created with `definition` and `settings` instead of host, port and API key; Streamline pins it to the catalog's version of the definition (`definition_commit` in the response names the commit). Its secret settings never come back: the response lists their names under `secrets_set`, and an update that leaves one empty keeps it, unless it moves the indexer to another site or proxy (`422` `code: secret_required`). Changing its definition, site, proxy or settings retires its tracker session, so the next search logs in with what was saved.

Built-in custom formats are listed alongside user-defined ones (`builtin: true`); `PUT`/`DELETE` against a built-in, or a delete of a format still scored by a quality profile, is `409`. See [Quality Profiles and Custom Formats](Quality-Profiles-and-Custom-Formats).

`default_for` on a quality profile lists the media (`movie`, `series`) whose titles with an empty `quality_profile` resolve to it, and `is_default` is true when that list is not empty. Deleting it is a `409` while it holds either role, so `POST /quality-profiles/{name}/default` is both how you change the default and how you free the old one for deletion.

### Torrents (built-in client)

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` | `/torrents` · `/torrents/{hash}` | List / fetch a torrent (files, trackers, peers). The list also carries `pending_removals`: removed torrents whose files could not be deleted yet, each with its path and the last error. While the engine loads its torrents back after a start the list also carries `restoring` (`done`, `total`) and every item has the status `restoring`, with `size`, the speeds and the peer counts at 0; the field is absent afterwards. Meanwhile every other `/torrents` request about a torrent, and an add, waits for the restore to end before it answers. Every `/torrents` endpoint answers `404` without a built-in client | 🔒 Admin |
| `POST` | `/torrents` | Add a torrent by magnet link or base64 `.torrent` (body cap 24 MiB, `413` past it) | 🔒 Admin |
| `DELETE` | `/torrents/{hash}` | Remove a torrent, with its data under `?delete_files=true` (`409` `code: files_unknown` for a torrent whose metadata was never fetched, which is left in place). Also drops the download record tracking it and puts its media back to wanted at once, without waiting for the monitor's orphan sweep; `?blocklist=true` keeps the record, rejected, so the automatic searches skip that release for the title | 🔒 Admin |
| `POST` | `/torrents/{hash}/pause` · `/resume` | Pause / resume | 🔒 Admin |
| `PATCH` | `/torrents/{hash}/files/{index}` | Set a file's `priority`: `skip`, `normal` or `high` | 🔒 Admin |
| `PUT` | `/torrents/listen-port` | Move the running engine's peer sockets; not persisted | 🔒 Admin |

### Transcoding endpoints

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` | `/transcoding/queue` | Newest 200 jobs plus every rejected row, no filter | 🔒 Admin |
| `POST` | `/transcoding/jobs/{id}/cancel` · `/retry` | Cancel or retry a job | 🔒 Admin |
| `POST` | `/transcoding/scan` | Queue the existing library | 🔒 Admin |

All four answer `409` while `transcoding.enabled` is false.

### Library

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` | `/library/recent?limit=` | What landed in the library, newest first (`limit` 1–100, default 24): one `items` entry per import of a movie (`resolution`), a show (`addition`, the episodes it added), an album (`artist_id`, `artist_name`, `release_type`, `tracks`, and `track_title` when the import placed exactly one) or one format of a book (`author`, `book_kind`, `format`, and `series_id`/`volume` for a volume). An import is a title's files that landed within an hour of the newest of them; `at` is that newest file's import time. Bulk-import adoptions count | Authenticated |
| `GET` | `/library/summary` | What each library holds, wants and has on its way: `total`, `available`, `downloading` and `wanted` for `movies`, `series` (in episodes, plus `shows`), `music` (in releases that are out, plus `artists`) and `books` (in shelf titles, plus `books` and `series`). The figures follow the list endpoints; a release several artists share counts once | Authenticated |
| `GET` `POST` | `/library/imports` | List / start an import scan | 🔒 Admin |
| `GET` `DELETE` | `/library/imports/{id}` | Fetch / delete a scan | 🔒 Admin |
| `POST` | `/library/imports/{id}/cancel` · `/commit` | Cancel or commit a scan. A music commit takes an optional `{"write_tags": bool}` (default off: without it the adopted files are left exactly as they are) | 🔒 Admin |
| `GET` | `/library/imports/{id}/files` · `/shows` · `/albums` · `/books` | List scanned rows (`?classification=`, `?q=`, `?page=`, `?limit=`); an album row carries `seeding_files`, its files a torrent still serves | 🔒 Admin |
| `PATCH` | `/library/imports/{id}/files/{fileId}` · `/shows/{showId}` · `/albums/{albumId}` · `/books/{bookId}` | Update a row's match | 🔒 Admin |
| `POST` | `/library/imports/{id}/decisions` | Bulk decision | 🔒 Admin |
| `GET` `POST` | `/library/path-migration` | State of the running (or last) path migration / start one | 🔒 Admin |
| `GET` | `/library/path-migration/roots` | List the configured roots and how many stored paths sit under each | 🔒 Admin |
| `POST` | `/library/path-migration/preview` | Preview a migration | 🔒 Admin |
| `GET` | `/library/missing-files` | List the files confirmed missing from disk (`limit` 1–100, default 50, and `page`) | 🔒 Admin |
| `POST` | `/library/missing-files/forget` | Forget files deleted on purpose: `{ids}`, 1–100, answers `{forgotten}`. Each row goes and its title stops being monitored. A file back on disk, or not confirmed missing, keeps its row and is not counted. `409` `library_offline` when its root is offline | 🔒 Admin |
| `POST` | `/library/roots/{root}/accept-missing` | Remove the records of an offline root (`movies`, `series`, `music`, `ebooks` or `audiobooks`, `400` for any other) whose files are not found (`200 {removed}`; `409` `library_online` when the root is online, `409` `library_accept_running` during another walk). The request stays open for the whole walk, and the walk finishes even if the client leaves | 🔒 Admin |

An import scan's `kind` takes `movie`, `series`, `music` or `book`. `music` and `book` adopt in place only and reject `mode=rename` with `422`. `music` scans album folders against MusicBrainz; each row carries `tagged_year`, `format` (`FLAC 24/96`, `MP3 320`; the extension when ffprobe is off), `size`, `file_count` and a live `artist_id` (absent when the library lacks the artist, which a commit then adds), and each candidate its `type`. `book` scans ebook and audiobook items against Hardcover; each row carries `parsed_year`, `format`, `size`, `file_count` and `source_path`; starting or committing one without a Hardcover API key answers `503`. A row whose files joined an album or book the library already held ends `attached` rather than `created`. A scan that fails because Hardcover refused the key mid-run carries `failure_code: hardcover_key_rejected` (`hardcover_not_configured` if the key vanished before it ran); every other failure has the free-text `failure_reason` alone.

### Auth and users

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` `PATCH` | `/auth/me` | Fetch / update your profile (`display_name`, and `device_email`, the e-reader address [Send to Kindle](Send-to-Kindle) mails to; an empty string clears it; and `assistant_writes`, whether your [assistants](MCP) may make changes). `assistants` says what they may do here: `enabled`, `server_writes` (`mcp.writes`), `writes` (your own choice) and the `address` to give them | Any |
| `POST` | `/auth/password` | Change your password; revokes your other sessions, **every API key you hold and every connected app**. A wrong current password is a `401` with `code: current_password_invalid`, and the session stays valid | Any |
| `GET` `POST` | `/auth/me/api-keys` | List / create your API keys | Any |
| `GET` | `/auth/me/sessions` | List your sessions | Any |
| `DELETE` | `/auth/me/api-keys/{id}` · `/auth/me/sessions/{id}` | Revoke your own key or session | Any |
| `POST` | `/auth/jwt/rotate` | Rotate the JWT signing secret (logs everyone out) | 🔒 Admin |
| `GET` `POST` | `/auth/invites` | List / create invites | 🔒 Admin |
| `DELETE` | `/auth/invites/{id}` | Revoke an invite | 🔒 Admin |
| `GET` `POST` | `/users` | List (`?q=`, `?role=`, `?sort=name\|role\|auth\|created`, `?order=`, `?limit=` 1–100, default 25, `?offset=`) / create users | 🔒 Admin |
| `GET` `PATCH` `DELETE` | `/users/{uid}` | Fetch / update / delete a user; a `PATCH` may send any subset of `email`, `role`, `display_name` and `auth_method`. `auth_method` (`local` \| `oidc` \| `both`) decides which [sign-in method](Authentication-and-SSO#sign-in-method) the account accepts. `409` with `code: email_exists` for a taken address, `last_admin` for demoting or deleting the last admin, `self_delete_forbidden` for deleting yourself | 🔒 Admin |
| `POST` | `/users/{uid}/password-reset` · `/unlock` | Reset a password or clear a lockout | 🔒 Admin |
| `DELETE` | `/users/{uid}/api-keys/{kid}` · `/sessions/{sid}` | Revoke another user's key or session | 🔒 Admin |
| `GET` | `/account/connected-apps` | The [apps connected](Authentication-and-SSO#connected-apps) to your account, newest first; an empty list while apps cannot sign in | Any |
| `DELETE` | `/account/connected-apps/{id}` | Disconnect one of yours | 🔑 Session |
| `DELETE` | `/users/{uid}/connected-apps/{id}` | Disconnect another user's (`connected_apps` on `GET /users/{uid}` lists them) | 🔒 Admin |
| `GET` `POST` | `/oauth/consent` | What the approval page shows and answers. `404 oauth_disabled` while apps cannot sign in; `401 login_required` without an account; `422` with `code: invalid_client`, `invalid_redirect`, `connected_app_quota` (past 20) or `assistant_writes_off` | 🔑 Session |

### Extensions

See [Extensions](Extensions) for what these manage. The six on `/extensions` need an admin, and the write ones answer `403` on a `read_only` instance. The two on `/users/{uid}/extensions` need an admin too; they write to the extension's own database, not the config, so they work on a `read_only` instance.

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` `POST` | `/extensions` | List `items`, each entry with its `state` (`running`, `disabled`, `needs_approval`, `failed`, `starting`), `reason`, `version`, what its manifest `requested` and what the entry holds (`granted`), both as mounts with their `auth`, views with their description and `bundle` (`music`, `books`, `video`), services and folders, and the account `card` it declares / add an entry (`name`, `source`, `sha256`, `enabled`, `grants`: `mounts`, `views`, `services` and, optionally, `folders`). An unreadable source is saved and shown as `failed`, not refused | 🔒 Admin |
| `POST` | `/extensions/inspect` | Read a module without saving anything: `name`, `version`, what it asks for (`requested`) and its `card`. `422 extension_unreadable` when it cannot be fetched or read | 🔒 Admin |
| `PATCH` `DELETE` | `/extensions/{name}` | Update `source`, `sha256`, `enabled` or `grants` / remove the entry; `?purge=true` also deletes its data directory | 🔒 Admin |
| `POST` | `/extensions/{name}/approve` | Set the grants to exactly what the module's manifest asks for; a body is ignored. `422 extension_unreadable` when it cannot be read | 🔒 Admin |
| `GET` | `/account/extensions` | The credential cards running extensions declare, each with its `mount`, what a client signs in with (`username`: `email` or `none`) and whether you hold a secret for it (`enabled`) | 🔑 Session |
| `GET` `POST` `DELETE` | `/account/extensions/{name}/credential` | Your secret for an extension's card: state (never the secret) / generate or rotate (the only response carrying `secret`) / remove. `404` when the extension is not running or has no card, `502` when it does not answer | 🔑 Session |
| `GET` | `/users/{uid}/extensions` | A user's values on every `settings` card a running extension declares: `extension`, `card`, `title`, `fields` (`id`, `kind` `switch` or `number`, `label`, `min`, `max`) and `values`. A card whose extension does not answer is left out. `404` for an unknown user | 🔒 Admin |
| `PUT` | `/users/{uid}/extensions/{name}/cards/{card}` | Set a user's values on a settings card: `{"values": {"<field id>": …}}`, a switch `true` or `false`, a number a whole number within its `min` and `max`; a field left out is left as it is. `204` saved; `404` unknown user, or an extension that is not running or has no such card; `422 card_values_invalid` when a value does not fit its field (checked before the extension is called); `502` when the extension does not answer. Needs a session, not an API key | 🔒 Admin |

An extension serves its own routes beside these: `/api/v1/extensions/{name}/cards/...` (an extension's cards; signed-in users) and `/api/v1/extensions/{name}/api/...`, plus whatever it mounts below `/extensions/{name}`, such as the OPDS catalogue at `/extensions/opds`. Those are not in the OpenAPI spec; each extension documents its own. An API key reads everything under `/extensions` but writes only to an extension's own `/api/...`: adding, changing, approving or removing an extension, and its cards, need a session.

### Config, schedules, system

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` `PATCH` | `/config/auth` · `/config/library` · `/config/ffmpeg` · `/config/download` · `/config/metadata` · `/config/system` · `/config/transcoding` | Read / patch a config section | 🔒 Admin |
| `GET` `POST` | `/config/oidc` | List / add an OIDC provider | 🔒 Admin |
| `GET` `PATCH` `DELETE` | `/config/oidc/{name}` | Fetch / update / remove a provider | 🔒 Admin |
| `GET` | `/backups` | The database backups, newest first, with how many of each kind are kept and `run`, the manual backup being made or last made since the start (`state` `running`, `succeeded` or `failed`; with `error: no_space`, `needed_bytes` and `free_bytes`) | 🔒 Admin, no API key |
| `POST` | `/backups` | Back up now: `202` at once, then poll `GET /backups`. `409` with `code: backup_running` while one is being made | 🔒 Admin, no API key |
| `GET` | `/backups/{name}` | Download one; `Range` resumes | 🔒 Admin, no API key |
| `DELETE` | `/backups/{name}` | Delete one, of any kind | 🔒 Admin, no API key |
| `GET` | `/schedules` · `/schedules/{name}` | List / fetch a schedule | 🔒 Admin |
| `GET` | `/schedules/events` | Server-sent events: the full list on connect and on every change (see [Scheduled Jobs](Scheduled-Jobs#live-updates)) | 🔒 Admin |
| `PATCH` | `/schedules/{name}` | Set a schedule's interval; `404` for a job whose interval is set in the config file only (see [Scheduled Jobs](Scheduled-Jobs)), `403` for a system job, `422` under `10s` | 🔒 Admin |
| `POST` | `/schedules/{name}/pause` · `/resume` · `/run` | Pause, resume, or run a schedule now; `409` when it is already paused, not paused or already running; run also answers `409` with `code: scheduler_starting` on every job while the [jobs that run once](Scheduled-Jobs#jobs-that-run-once) are still running at startup, and with `code: scheduler_stopping` once Streamline is shutting down; `403` for a system job | 🔒 Admin |
| `GET` | `/system/info` | Server info | 🔒 Admin |
| `GET` | `/stats` | The stats page: what the library holds, how the pipeline filled it, who asked for what, over `range=7d`, `30d` or `90d` | 🔒 Admin |

### Calendar

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` | `/calendar/upcoming?from=&to=` | Movie releases (digital, or theatrical when TMDB has no digital date — see `release_type`), episode air dates, monitored album releases (`albums`: `id`, `title`, `type`, `artist_id`, `artist_name`, `release_date` as `YYYY-MM-DD`, `status`) and monitored book releases (`books`: `id`, `title`, `author`, `release_date`, `status`, and `series_id`/`series_title`/`position` for a volume; either slot monitored). Albums and books are listed whatever their status; a book's `status` folds its monitored slots (downloading, wanted, paused, available; `skipped` when no monitored slot is left) | Authenticated |

### Outside `/api/v1`

| Method | Path | What it does | Auth |
| --- | --- | --- | --- |
| `GET` | `/health` | Unauthenticated probe. Bare JSON, deliberately not in the spec | None |
| `POST` | `/auth/login` · `/auth/register` | Cookie-based, `204` on success; a JSON body is required (`415` otherwise) | None |
| `POST` | `/auth/logout` | Revoke the session and clear its cookie, `204` | Session |
| `GET` | `/auth/config` · `/auth/invite/{token}` | Pre-auth SPA bootstrap | None |
| `GET` | `/auth/oidc/{id}/start` · `/callback` | The OIDC flow | None |
| `POST` | `/mcp` | The [MCP server](MCP) assistants call. `404` while `mcp.enabled` is off | API key or access token |
| `POST` | `/oauth/token` | OAuth token endpoint of `/mcp` | None |
| `GET` | `/.well-known/oauth-protected-resource` · `/.well-known/oauth-protected-resource/mcp` · `/.well-known/oauth-authorization-server` | Where an app finds how to sign in | None |
| `GET` | `/posters/{kind}/{id}/poster.jpg` | Poster proxy; `kind` is `movies`, `tvshows`, `artists`, `albums`, `books`, `authors` or `people` | Session |
| `GET` | `/posters/lookup/{kind}/{key}/poster.jpg` | Art for a title that is not in the library yet: `kind` is `artists` or `albums` (a MusicBrainz id, a release-group id for albums) or `books` (a Hardcover book id). The server fetches it from a source it remembered while serving the lookup, so a tile listed before a restart answers `404` until its search runs again | Session |
| `POST` | `/settings/media-servers/plex/pin` | Start a Plex sign-in: `flow_id`, `auth_url` to open and `client_id` | 🔒 Admin session |
| `GET` | `/settings/media-servers/plex/pin/{flowID}` | Poll it: `auth_token` once the user signed in, `expired` when they did not in time | 🔒 Admin session |

---

## Media probe

Technical details read from your files with `ffprobe` — resolution, codecs, duration, bitrate, stream languages. See [Configuration Reference](Configuration-Reference#ffmpeg) for the config side.

**`media_info`** is a nullable object on `MediaFile` (movies) and `Episode` responses:

<details>
<summary><b>Example <code>media_info</code> object</b></summary>

```json
{
  "container": "matroska",
  "video_codec": "hevc",
  "width": 3840,
  "height": 1608,
  "duration_seconds": 8130,
  "audio_codec": "eac3",
  "audio_channels": 6,
  "bitrate": 24500000,
  "audio_track_count": 3,
  "audio_languages": ["eng", "fra", "jpn"],
  "subtitle_languages": ["eng", "fra"],
  "probed_at": "2026-08-18T12:00:00Z"
}
```

</details>

It's absent until the file has been probed, and absent again if the probe failed — check for the key, don't assume it's always there. An upgrade of Streamline that adds a new probed field also clears the stamp on files probed before that field existed, so `media_info` goes absent for them until the backfill job gets to them again: a partial probe result read as a complete one would be wrong everywhere, including in [upgrade decisions](Quality-Profiles-and-Custom-Formats#what-a-file-can-be-scored-on).

Stream data is **aggregate, not per-track**: a count and two language sets. There is no per-stream breakdown, so which track holds which language, its codec, and whether it is default or forced are not exposed — do not reconstruct a track list from these, the mapping isn't in the data. Three audio tracks can be two languages. Languages are ISO 639-2/T, deduped and sorted, canonicalised server-side (a file tagged `fre` reports `fra`); `subtitle_languages` excludes forced tracks. Both arrays are omitted when empty, and `audio_track_count` when zero.

`audio_track_count`, `audio_languages` and `subtitle_languages` are also the only probed values a [custom format condition](Quality-Profiles-and-Custom-Formats#what-the-probe-knows-that-you-cannot-match-on) can read, alongside width and video codec.

It describes the file's **main** video track and its first audio track. Embedded cover art and poster thumbnails are video streams as far as ffprobe is concerned, so the largest one wins — a 4K film carrying a 300×300 poster reports `3840`, not `300`.

**`ffmpeg_warn`** on `GET /system/info` is `true` when `ffmpeg.enabled` is true but ffprobe wasn't found on this process — a misconfigured `ffmpeg.path` or a custom build missing the binaries. The key is absent when `ffmpeg.enabled` is false; the operator opted out, so it's not a warning.

**`library_offline`** on `GET /system/info` lists the library roots that look gone, each with `root`, `path`, `tracked` and `reason` (`path_missing`, `path_empty` or `files_missing`), and is absent while every root is online. The health pill turns red. See [A library root is offline](Troubleshooting#a-library-root-is-offline).

**`hardcover_auth_warn`** on `GET /system/info` is `true` when Hardcover's most recent answer was HTTP 401, which means the configured token was rejected or has expired. The health pill lists it under **Needs attention** and Settings → General shows a notice; the flag clears on the next successful Hardcover call. Absent when no 401 is outstanding.

**`GET`/`PATCH /config/ffmpeg`** (admin) reads and edits the runtime config:

```bash
api "$SL/api/v1/config/ffmpeg"
# {"enabled":true,"path":"","found":true,"resolved_path":"/usr/local/bin/ffprobe",
#  "version":"6.1.1","restart_required":false}

api -X PATCH -d '{"enabled":false}' "$SL/api/v1/config/ffmpeg"
```

`found` and `resolved_path` are derived from the current process's live prober, not the config file — read-only, sending them in the `PATCH` body has no effect. `version` comes from `ffmpeg -version` and is present only when the **ffmpeg** binary resolves and answers; `found` is ffprobe's and does not imply it, which matters because [transcoding](#transcoding) needs the encoder rather than the prober. `path` only takes effect on the next restart, since the prober is built once at boot: a `PATCH` that changes it comes back with `restart_required: true`, and `found` in that same response still describes the old path. Re-sending the path it already has changes nothing and does not raise the flag.

**Import verification** reads the probe result before an import happens: `library.probe.always_ask` and `library.probe.min_duration_ratio` (via `GET`/`PATCH /config/library`) and `allowed_codecs` on a quality profile decide whether a finished download is imported or [held](#resolving-a-held-download) for a decision. See [Configuration Reference](Configuration-Reference#import-verification) for the checks.

---

## Transcoding

Background re-encoding of imported files, driven by the `transcode` block on a [quality profile](Quality-Profiles-and-Custom-Formats#transcoding-a-profiles-files). The queue is admin-only, and **every endpoint here answers `409` while `transcoding.enabled` is false** — a feature that is off returns a conflict, not an empty list, so a client can tell the two apart.

**`GET /transcoding/queue`** returns the newest 200 jobs, plus every `rejected` row regardless of age, newest first. There is no `status` filter; filter client-side.

<details>
<summary><b>Example queue response</b></summary>

```json
[
  {
    "id": 41,
    "status": "running",
    "attempts": 1,
    "file_path": "/srv/streamline/movies/Heat (1995)/Heat (1995).mkv",
    "media_title": "Heat (1995)",
    "movie_id": 12,
    "percent": 42.5,
    "eta_seconds": 1980,
    "speed": 1.8,
    "created_at": "2026-09-07T09:00:00Z",
    "started_at": "2026-09-07T09:01:12Z"
  },
  {
    "id": 40,
    "status": "succeeded",
    "attempts": 1,
    "file_path": "/srv/streamline/movies/Alien (1979)/Alien (1979).mkv",
    "media_title": "Alien (1979)",
    "movie_id": 9,
    "size_before": 37580963840,
    "size_after": 12884901888,
    "created_at": "2026-09-07T08:00:00Z",
    "started_at": "2026-09-07T08:00:05Z",
    "finished_at": "2026-09-07T08:44:31Z"
  }
]
```

</details>

`status` is `queued` · `running` · `succeeded` · `failed` · `canceled` · `rejected`. `movie_id`, or `series_id` + `episode_id`, links the row back to the item — exactly one pair is set. `error` carries the tail of ffmpeg's stderr from the last failed attempt. `rejected` means the output failed verification — a verdict on the encode, terminal, with `error` naming the check and its numbers.

**`attempts` counts claims, not failures**, so a `running` row is always at 1 or more — the claim that started it is what incremented it. **`size_before` and `size_after` are written together, only when a job succeeds or is rejected**, so neither is present on a queued, running, failed or canceled row; the size of a file mid-encode is not in this payload. `finished_at` likewise appears only once the job reaches a terminal status. `deferred_until` is when a job held back can be claimed again: by `transcoding.defer_seeding`, by `hw_accel: vaapi` without its device, or by a file that is missing or whose library root is offline.

**`percent`, `eta_seconds` and `speed` are live and in-memory only.** They come from the encoder running in *this* process, so they are absent for every status but `running` — and absent for a `running` row whose encode belonged to a process that has since restarted (that row is reset to `queued` on the next boot anyway). Don't treat their absence as zero progress.

**`POST /transcoding/jobs/{id}/cancel`** (204) stops a running encode or drops a queued one. A cancel that arrives after the file has already been swapped in is too late — the job completes. **`POST /transcoding/jobs/{id}/retry`** (204) puts a `failed` or `rejected` job back in the queue with `attempts`, `error` and `finished_at` cleared.

Both answer `409` for a job in the wrong state, **and there is no `404`**: each is a single conditional update, so an id naming no job at all is indistinguishable from one that has already finished.

**`POST /transcoding/scan`** (202) walks the library, re-probes every file whose profile carries a `transcode` block (files already transcoded, and those with a rejected job, left out), and queues the non-compliant ones. It returns as soon as the scan is dispatched — there is no scan-status endpoint; watch the queue. `409` while a scan is already running, and `409` with `code: worker_unavailable` when the worker could not run the jobs anyway (`ffmpeg.enabled: false`, or the ffmpeg or ffprobe binary not found in this process) rather than queueing work nothing would drain — the code is how a client tells the two refusals apart.

**`transcoded_at` and `size_before`** appear on `MediaFile` and flat on `Episode` once a file has been re-encoded — `size` names the file as it is now, so the pair is what renders "35 GB → 12 GB". Both are absent for a file that has never been transcoded. The file's [`media_info`](#media-probe) is rewritten in the same update, from the probe the worker took to verify the encode — so it describes the new bytes right away rather than going missing until the backfill catches up.

**`GET`/`PATCH /config/transcoding`** (admin) reads and edits the switch and the budget:

```bash
api "$SL/api/v1/config/transcoding"
# {"enabled":false,"max_concurrent":1,"max_failures":3,"hw_accel":"auto",
#  "hw_device":"/dev/dri/renderD128","hw_status":"ready","defer_seeding":false,
#  "verify":{"max_size_percent":100,"min_size_percent":5,"health_check":false,"min_vmaf":0}}

api -X PATCH -d '{"enabled":true,"max_concurrent":2}' "$SL/api/v1/config/transcoding"

api -X PATCH -d '{"verify":{"max_size_percent":110,"health_check":true}}' "$SL/api/v1/config/transcoding"
```

Every key here, the `verify` block included, takes effect on the next worker tick — no restart. `hw_status` (`off`, `ready` or `unavailable`, the last with a `hw_reason`) is the live hardware probe and read-only. The binaries come from [`/config/ffmpeg`](#media-probe); this section carries no path of its own.

---

## Editing config

Seven sections are readable and patchable over the API; [Configuration Reference](Configuration-Reference#whats-editable-at-runtime) has the full table of what is hot and what needs a restart. Every one is admin-only, takes a partial body (an omitted field keeps its stored value), and answers with the section's new state.

```bash
api -X PATCH -d '{"import_mode":"copy","max_grab_failures":5}' "$SL/api/v1/config/library"
api -X PATCH -d '{"selective_files":true}'                     "$SL/api/v1/config/download"
api -X PATCH -d '{"lockout":{"threshold":5}}'                  "$SL/api/v1/config/auth"
```

**`/config/library`** also returns `movie_path`, `series_path`, `music_path`, `ebook_path`, `audiobook_path` and `download_path` — read-only, because a root only moves through [path migration](GitOps-and-Kubernetes#library-path-migration), which rewrites every stored path before it repoints the config. Sending them in the body has no effect. `missing_file_redownload_after` takes a Go duration, `0` or `off`, and answers `422` for anything else. The bounded counters (`max_grab_failures`, `import_max_attempts` 1–255; `drift_grace_ticks` 1–20) answer `422` outside their range rather than wrapping.

**`/config/metadata`** never echoes an api key. The read view carries `tmdb_api_key_set`/`tvdb_api_key_set`/`hardcover_api_key_set` and, when the key comes from a `*_file` path, `tmdb_api_key_file_managed`/`tvdb_api_key_file_managed`/`hardcover_api_key_file_managed`. On a `PATCH`, a blank or omitted key **keeps the stored one** — there's no way to clear a key over the API — and setting one inline while the matching `*_file` is configured is a `422`: the file is the source of truth. `musicbrainz_url` (an http(s) server root, without `/ws/2`) and `musicbrainz_interval` (a non-negative Go duration, `0s` for no limit) are plain fields; anything else for either is a `422`. Every field here is read once at boot, so a real change comes back with `restart_required: true`.

```bash
api "$SL/api/v1/config/metadata"
# {"language":"en","tmdb_region":"US","tmdb_api_key_set":true,"tvdb_api_key_set":true,
#  "hardcover_api_key_set":false,"tmdb_api_key_file_managed":false,"tvdb_api_key_file_managed":false,
#  "hardcover_api_key_file_managed":false,"musicbrainz_url":"https://musicbrainz.org",
#  "musicbrainz_interval":"1s","restart_required":false}

api -X PATCH -d '{"language":"fr","tmdb_region":"FR"}' "$SL/api/v1/config/metadata"
```

**`/config/system`** carries the server's own bookkeeping — application and HTTP logging, the OTLP endpoint, and how long media events are kept. `log` nests partially at every level, so patching one field leaves its siblings alone:

```bash
api -X PATCH -d '{"log":{"app":{"level":"debug"}}}' "$SL/api/v1/config/system"
# app.format, app.output and the whole http section keep their stored values
```

`events_retention` is the only field here that reaches this process on its own — the cleanup job reads it per tick. Everything else is read once at boot, so changing it comes back with `restart_required: true`; a patch that only moves retention does not raise the flag.

`log.app.output` and `log.http.output` are each `stderr` or a file path (a relative one lands under `data_dir`; `stdout` is not special and is read as a file name). `log.*.rotate` applies only to a file path, and `0` on any of its bounds disables that bound — the settings page shows the rotation fields only once the output is a file, for the same reason.

---

## Quality scoring

Full mental model, condition types and the built-in format library: [Quality Profiles and Custom Formats](Quality-Profiles-and-Custom-Formats). This section is the API shape only.

**`QualityProfile`** carries `formats`, `min_score` and `upgrade_until_score` beside `preferred_resolution`/`min_resolution`/`upgrade_allowed`/`allowed_codecs`, the default markers and an optional [`transcode`](Quality-Profiles-and-Custom-Formats#transcoding-a-profiles-files) block:

<details>
<summary><b>Example <code>QualityProfile</code></b></summary>

```json
{
  "name": "default",
  "preferred_resolution": "2160p",
  "min_resolution": "1080p",
  "upgrade_allowed": true,
  "formats": [
    { "name": "x265", "score": 100 },
    { "name": "hdr", "score": 50 }
  ],
  "min_score": 100,
  "upgrade_until_score": 500,
  "is_default": true,
  "default_for": ["movie", "series"]
}
```

</details>

`formats[].name` accepts either a built-in name or a `custom_formats` entry name; an unresolvable name is `422`. `min_score` and `upgrade_until_score` are each **omitted from the response when `0`**; absent reads as `0`.

**Browse-releases responses** (`POST /movies/{id}/search`, the series browse endpoints) annotate each `SearchResult` with the item's own profile:

<details>
<summary><b>Example <code>SearchResult</code></b></summary>

```json
{
  "title": "Movie.Title.2024.2160p.UHD.BluRay.REMUX-GROUP",
  "seeders": 40,
  "score": 300,
  "rejected": false,
  "matched_formats": ["remux", "hdr"],
  "indexer": "my-tracker",
  "indexer_private": true,
  "previously_grabbed_at": "2026-09-20T18:04:11Z",
  "blocked_at": "2026-09-21T07:12:40Z"
}
```

</details>

`blocked_at` is there only when the release is [blocked](Activity-and-Calendar#blocked-releases) for the title: the automatic searches skip it, a grab of it still works.

Results are sorted `score` descending, ties broken by seeders — not by seeders alone. `rejected: true` releases (resolution outside the profile band, or score below `min_score`) are still returned with a `reject_reason`, so an operator can grab one deliberately; `score`/`rejected`/`reject_reason`/`matched_formats` are all ignored if sent back on a grab request body.

Every browse result also carries two history-and-source facts, both ignored on a grab body:

- **`indexer_private`** — the `private` setting of the configured indexer the release came through. For a tracker behind Prowlarr, `indexer` names that tracker but the flag is the Prowlarr entry's, since Prowlarr does not report privacy on a release. Absent only when that indexer has been removed from the config since.
- **`previously_grabbed_at`** — when this exact release was last grabbed for the queried item: the movie, or, for an episode, season or series search, any episode of the show. A release matches a download record on info hash when both carry one, and otherwise on title, case-insensitively — so a record whose hash differs is a different upload even under the same name. Failed grabs count; adoption proposals (pending or dismissed) do not. Absent when it was never grabbed.

A result's `download_url` is **not** the indexer's link: that link carries the indexer's API key, so search responses return an opaque handle (`slr1.…`) instead, and `info_url` comes back with its query string stripped. Send the result back unchanged to grab it. Handles stop working when the session secret rotates, so search again after a rotation. A grab body may still carry a plain magnet or a link to one of your configured indexers.

**`MediaFile.file_score`** is the file's computed score against its movie's current profile — **movie detail responses only**, omitted from list responses same as the rest of that eager-loaded shape. A file outside the profile's band reports `file_score: 0`, the same number the automatic-upgrade decision reads. One below `min_score` reports its own total. There's no separate `rejected` flag on a file. The key is absent entirely when no quality profile is configured at all. `Episode` carries the same field flat (`Episode.file_score`), against the series' profile, on `GET /series/{id}` — the series list response has no `seasons`/`episodes` at all.

**`/custom-formats/test`** evaluates an unsaved condition set against a synthetic sample — `POST /api/v1/custom-formats/test` with `{conditions, sample: {title, size, seeders, episodes}}` (`episodes` defaults to 1 and scales the size bounds). Worked example: [Quality Profiles and Custom Formats § The tester](Quality-Profiles-and-Custom-Formats#the-tester).

---

## Worked examples

```bash
export SL=https://streamline.example.com
export KEY=your-api-key
api() { curl -sS -H "X-API-Key: $KEY" -H 'Content-Type: application/json' "$@"; }
```

**Add a movie by TMDB ID:**

```bash
api -X POST -d '{"tmdb_id":603,"quality_profile":"default"}' "$SL/api/v1/movies"
```

**Find everything still wanted:**

```bash
api "$SL/api/v1/movies?status=wanted&limit=100" | jq '.items[].title'
```

**Trigger a search for every wanted movie:**

```bash
api -X POST "$SL/api/v1/schedules/movie-missing-search/run"
```

**Add a show, monitoring only missing episodes:**

```bash
api -X POST -d '{"tvdb_id":81189,"preset":"missing"}' "$SL/api/v1/series"
```

`preset` is one of `all`, `future`, `missing`, `existing`, `pilot`, `none`, and is applied once at add time to the season/episode tree.

**Correcting a show's type:**

A series' `type` (`standard`, `anime`, `daily`) is inferred from its TVDB genres
and origin, and it decides how episode files are matched — `anime` matches on
absolute number, everything else on season + episode. A wrong inference
mis-matches every file in the show, so it can be overridden:

```bash
api -X PATCH -d '{"type":"anime"}' "$SL/api/v1/series/86"
```

The override is durable: a metadata refresh does not re-derive `type`, so it
is never silently undone. `422` for a value outside the three.

**Does an episode have a file?** `Episode` carries a `has_file` boolean
alongside `path`, so presence does not have to be inferred from an empty string
or from `status`.

**Approve the pending requests, up to 100 at a time** (run it again while any are left):

```bash
api "$SL/api/v1/requests?status=pending&limit=100" \
  | jq -r '.items[].id' \
  | xargs -I{} curl -sS -X POST -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
      -d '{}' "$SL/api/v1/requests/{}/approve"
```

**Nagios/Prometheus-style health check:**

```bash
curl -fsS "$SL/health" >/dev/null && echo OK
```

**Watch the download queue:**

```bash
watch -n5 "curl -sS -H 'X-API-Key: $KEY' $SL/api/v1/activity/queue \
  | jq -r '.items[] | \"\(.status)\t\(.progress)\t\(.title)\"'"
```

### Resolving a held download

A download that fails import verification sits in the queue with
`"status": "held"` and a `hold_reasons` array — one entry per failed check,
each naming the file, what was expected and what was found. `corrupt`,
`resolution`, `duration` and `codec` are the video checks; `always_ask` holds
any import that passed the rest; `tier`
(a measured audio tier the profile does not tick), `album` (files tagged as
another album), `track` (a file titled differently from the track its number
lands on, or matching no track), `missing` (tracks the album would be left
without a file for) and `folder` (a pack folder that names no album of the
artist, or one another folder already took) hold a music download; `format`,
`bitrate` and `metadata` (a series placeholder, or a book with no author yet)
hold a book. `location` holds any completed download whose files are not where
Streamline looks: it is released on its own once they appear, and `import`
answers `409` until then. See [Configuration Reference](Configuration-Reference#import-verification) for the
rules and the knobs.

```bash
api "$SL/api/v1/activity/queue" \
  | jq '.items[] | select(.status=="held") | {id, title, hold_reasons}'
```

Every other hold needs a decision:

```bash
# Import it anyway — verification is skipped on the re-run
api -X POST -d '{"action":"import"}' "$SL/api/v1/downloads/42/resolve"

# Check it again: imported if it now passes, else held with fresh reasons
api -X POST -d '{"action":"reverify"}' "$SL/api/v1/downloads/42/resolve"

# Bin it and search again for a replacement
api -X POST -d '{"action":"regrab"}' "$SL/api/v1/downloads/42/resolve"

# Bin it and stop
api -X POST -d '{"action":"delete"}' "$SL/api/v1/downloads/42/resolve"
```

On a held album, `import` can carry `track_assignments` (`file` and `track_id`,
read from `GET /downloads/{id}/track-plan`); on a held discography pack,
`folder_assignments` (`folder` and `album_id`, read from
`GET /downloads/{id}/folder-plan`). The list is the whole plan: a file or folder
left out is not imported. One naming anything outside the download, or one track
or album twice, answers `422` with `code: assignment_rejected`.

`regrab` and `delete` both remove the torrent **and its files** from the download
client; they differ only in whether the title goes back to wanted for another
search. Both mark the release **rejected**: the missing searches and the RSS
feeds skip it for that title from then on — matched by info hash, or by title
when either side has none — so a `regrab` takes the next-best release instead
of the same one. A manual search still lists it and a manual grab still takes
it, with `blocked_at` on the result. The release is then listed by
`GET /activity/blocklist`; `DELETE /activity/blocklist/{id}` or deleting the
history entry lets it be grabbed again, and the automatic history cleanup
leaves blocked entries alone. A blocked entry cannot be retried. Admin only. `204` on
success, `400` for an action other than the four above or a `reverify` carrying
assignments, `409` when the record exists but is not held, `409` on `import` or
`reverify` for a location hold, and `409` on `reverify` when its files are gone
or when a check it failed needs ffprobe and ffprobe is off or missing, or
cannot read the file a `tier` or `bitrate` reason names. Every boot of a new
version also re-verifies the holds an earlier version made, the same way, in
the background, skipping location and `always_ask` holds, a replacing grab
whose title holds a file now, and a movie or single-episode grab that replaces
nothing while its movie or episode holds a file. A held record also answers `409` to the queue
verbs (pause, resume, `DELETE /activity/queue/{id}`) — its download is
finished, so resolving is the only action it accepts.

### Driving a bulk import from the API

Start a scan, wait for `awaiting_review`, then decide in bulk rather than one
row at a time:

```bash
scan=$(api -X POST -d '{"source_path":"/srv/Films","mode":"rename","import_mode":"hardlink"}' \
  "$SL/api/v1/library/imports" | jq -r .id)

# poll until awaiting_review
until [ "$(api "$SL/api/v1/library/imports/$scan" | jq -r .status)" = awaiting_review ]; do sleep 5; done

# see the shape of the review
for c in confirmed ambiguous existing unmatched; do
  printf '%s=%s\n' "$c" "$(api "$SL/api/v1/library/imports/$scan/files?limit=1&classification=$c" | jq -r .total)"
done

# accept every confident match in one call
api -X POST -d '{"decision":"accept","classification":"confirmed"}' \
  "$SL/api/v1/library/imports/$scan/decisions"

# park the ones with no match so they do not block the commit
api -X POST -d '{"decision":"skip","classification":"unmatched"}' \
  "$SL/api/v1/library/imports/$scan/decisions"

api -X POST "$SL/api/v1/library/imports/$scan/commit"
```

`POST .../decisions` returns `{"updated": N}` and dispatches on the scan's kind,
so the same call covers movie files, series shows, albums and books. Omit `classification` to
hit the whole scan, or pass `ids` to name specific rows; both together are an
AND. The ambiguous rows are the ones that still need a human — resolve those
with the per-row `PATCH`, supplying `tmdb_id`, `tvdb_id`, `release_group_mbid` or
`book_hardcover_id`.

**Finding files that are not where the naming template puts them:**

`POST /movies/{id}/rename?preview=true` is a safe probe — it returns
`{"movie_id":N,"operations":[]}` when the file is already where the naming
template says it belongs, and a non-empty `operations` array, with nothing
moved, when it is not.

```bash
api -X POST "$SL/api/v1/movies/105/rename?preview=true" | jq '.operations | length'
```

**Add an indexer:**

```bash
api -X POST -d '{
  "name":"prowlarr",
  "protocol":"prowlarr",
  "host":"prowlarr",
  "port":9696,
  "api_key":"...",
  "enabled":true
}' "$SL/api/v1/indexers"

api -X POST "$SL/api/v1/indexers/prowlarr/test"
```

---

## Generating a client

The spec is standard OpenAPI 3.0.4, so any generator works:

```bash
curl -fsSL -o openapi.yaml https://streamline.example.com/api/v1/openapi.yaml

# TypeScript
npx openapi-typescript openapi.yaml -o streamline.d.ts

# Python / Kotlin / Swift / …
npx @openapitools/openapi-generator-cli generate \
  -i openapi.yaml -g python -o ./client
```

Building a mobile client is an explicitly supported use case — the API was designed for it, which is why every UI capability has an endpoint behind it.
