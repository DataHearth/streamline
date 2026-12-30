# Metadata changes

> **Read before touching** `internal/db/metadata_change.go`, `internal/media/*/changes.go`, the `/metadata-changes` handlers, `web/app/lib/metadata-changes.ts` or `web/app/components/changes/`.
>
> **Covers** — what a refresh applies on its own and what it asks about, the `MetadataChange` row and its contract, following a change, and the SPA surfaces.

## The rule

A metadata refresh, for every type, writes what it can by itself: text, dates, lengths, art, credits, merged recording ids, and anything about an item holding no files. **It stops and asks only when a change would alter what an item's files are matched against, or take the item out of the library.** Nothing in that second set changes until an admin decides.

| Owner | Kinds | Detected in |
|---|---|---|
| album | `edition_removed`, `edition_merged`, `edition_preferred`, `tracks_unlisted`, `album_removed`, `album_merged` | `music.hydrateAlbum` (`reviewAlbum`, `reviewTracks`, `reportAlbumGone`), only for an album holding files |
| artist | `artist_removed`, `artist_merged` | `music.RefreshOne` (`reviewArtist`): a 404, or an MBID other than the stored one |
| tv_show | `series_removed`, `episodes_unlisted` | `tvshow.RefreshOne`: a TVDB 404, and the episodes holding files `ReconcileEpisodes(…, keepHeld=true)` kept |
| movie | `movie_removed` | `movie.refreshOne`: a TMDB 404 |
| book | `book_removed`, `edition_removed` | `book.RefreshBook` / `refreshBooks` / `RefreshSeries` (its held volumes): missing from the batch, and `reviewEditions` (`ExistingEditions`) |

TMDB and TVDB answer a 404 as `metadata.ErrNotFound`; a merge is MusicBrainz answering a lookup with another id (`ResolveRelease` tells a merged release from a deleted one). Hardcover exposes no merges, so a book has no `*_merged` kind.

**MusicBrainz answers a merged id with a 301, and the client follows it on its own server** (`MusicBrainz.fetchHop`, `redirectedPath`): only the path after `/ws/2/` is taken from `Location`, at most `maxMBRedirects` hops. A mirror builds that address from the host name it was configured with, which the pod may not reach or which may not serve the web service; followed as given, the merge read as a 404 and the album as `album_removed`. A redirect that leaves `/ws/2/` is an error, never `ErrNotFound`.

**A release group that answers 404 is a merge when its release sits elsewhere** (`reportAlbumGone`): an editor can move a group's releases to another group, and the emptied one is then removed without a redirect. The release the album follows is asked for its group (`ReleaseGroupOf`, one call, only on that 404); another group is `album_merged` with that target, the same group or a release gone too is `album_removed`, and a rate limit records nothing. `album_removed` and `album_merged` never stand together: reporting one clears the other.

**A merged album holding no files moves on its own** (`followMergedAlbum`, from `hydrateAlbum`; `followMovedAlbum` for the emptied group that answers 404): it takes the group MusicBrainz files it under, the library's unused stub for that group giving way (`RepointAlbum`). When the library already uses that group's album (`ErrAlbumInUse`), this one is the duplicate and is deleted with its pending changes (`db.DeleteAlbum`, cover included): no row would be left to ask about it, and `pruneUnlistedAlbums` keeps an album with history, so it would stay in the discography with no way out but the API. A `downloading` or `paused` album is left as it is, its record deciding.

## The row

`MetadataChange`: `kind`, `state` (`pending|kept`), `fingerprint`, `payload` (what the SPA shows: `files`, `albums` for an artist, `current`/`upstream` edition summaries, `items` with `id`/`label`/`title`, `target`, `slots`, `seasons`), one owner edge, cascading with its owner. **One row per owner and kind** (a unique index per owner edge). `db.ReportChange` inserts a pending row, refreshes a pending one, leaves a kept one alone **for the same fingerprint** and makes it pending again for another — that is "Keep as is, asked again only when the provider changes the same thing differently". `db.ClearChange` deletes the row whatever its state once the condition is gone, so its return is a new change. The fingerprint is what identifies the change: the target MBID of a merge, the canonical release, the followed release an `edition_removed` is about, the track ids in disc and position order or the episode ids in season and number order, `kind:edition` pairs for a book, empty for an item removed.

## Following

`POST /metadata-changes/{id}/follow` dispatches by owner to each service's `FollowChange`:

- album: `edition_removed`/`edition_preferred` → `SetAlbumEdition("")` (canonical); `edition_merged` → `SetAlbumEdition(target)`; `tracks_unlisted` → `DeleteAlbumTracks` (files stay on disk, untracked), or with `?delete_files=true` `FollowUnlistedDeletingFiles`, which removes the tracks' files first under `library.LockAlbumFiles`, every path checked against the music root before anything goes (`409 outside_root`; `409 library_offline` from `roothealth.Require`), refreshes the media servers and leaves the album's status alone — `DeleteTrackFile` would send the album back to `wanted`, and `ListWantedAlbums` searches any wanted album, complete or not (the one exception is an album the deletion leaves with no monitored track, which `DeleteAlbumTracks` unmonitors and settles, see music.md); any other kind with `delete_files` is `422 delete_files_unsupported`. The SPA's Follow on such a change opens `DeleteTitleDialog`, files unticked; `album_merged` → `RepointAlbum` (drops the target's stub when nothing was done with it, else `409 change_conflict`) then `hydrateFollow`.
- artist: `artist_merged` → `RepointArtist`: the MBID moves, or every album is handed to the artist already in the library and this one is deleted.
- tv_show: `episodes_unlisted` → `DeleteUnlistedEpisodes` (files stay on disk, untracked), then the seasons the provider no longer lists that are left empty.
- book: `edition_removed` → `SetBookSlotEdition(…, 0)` for each format, then `RefreshBook` picks a new one.
- every `*_removed` of an item: `409 not_followable` — find it again (re-identify, movies and series), remove it, or keep it.

**An album leaves through `DELETE /music/albums/{id}`** (`music.DeleteAlbum`, `db.DeleteAlbum`), and only one MusicBrainz no longer has under its release group (`albumGone`): it carries an `album_removed` or `album_merged` row, pending or kept, or a lookup now answers not found or another group. Any other is `409 album_listed`, because the artist's next refresh would add it back under the monitor policy. That is the way out of an `album_merged` whose target the library already uses (`change_conflict`), and of the leftover `pruneUnlistedAlbums` keeps for its history. `?delete_files=true` checks every path against the music root before anything goes (`409 outside_root`), holds `library.LockAlbumFiles`, and removes the album's torrents with their data (`db.TitleAlbum`: the records naming the album or one of its tracks, never an artist pack's).

Picking an edition, re-identifying and removing go through the existing endpoints; `SetAlbumEdition` (`hydrateFollow`) and the re-identify paths clear the owner's changes; a `hydrateFollow` that leaves files on tracks the release does not list records `tracks_unlisted` again. Admins only, everywhere.

## SPA

`/metadata-changes` (Activity group, sidebar count, top-bar title, palette page, dashboard "Needs you" chip) lists every pending change, filtered client-side by media and kind group. `pendingChangesQuery` (`["metadata-changes","list"]`, every page through `apiAllPages`) is the one source for the list, the cover marks (`markIndex`: an artist also carries its albums' changes) and the banners (`ChangeBanners` on the movie, series, book and artist pages and the album panel, where the three `edition_*` kinds are asked on the album's card instead, `EditionQuestion`). `["metadata-changes"]` is a nav-count key, so every mutation refreshes it. `ChangeCard` is both the list row and the banner and owns follow, keep, find-again (`ReidentifyDialog`) and removal (`DeleteTitleDialog`); its "Pick another edition" goes to the item's page. `album_removed` and `album_merged` offer removal through `DELETE /music/albums/{id}`, and a banner then returns to the artist's page.
