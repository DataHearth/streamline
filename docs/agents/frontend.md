# Frontend (Svelte 5 SPA)

> **Read before touching** `web/app/**`, `web/static/**`, `routify.config.js`, or `web/embed.go`.
>
> **Covers** — routing and layout conventions, data/forms/toast/icon stack, the two settings save models, server-side pagination and the facets that were dropped for it, accent-folded search, bulk actions, the PWA surface, and the bundling pipeline.
>
> **Not here** — REST shapes the SPA consumes (`http-api.md`), quality/profile UI semantics (`quality-scoring.md`).

## Frontend
- Svelte 5 SPA in `web/app/` (TypeScript everywhere — `<script lang="ts">`, `.ts` lib files).
  Entry `web/app/main.ts` + `App.svelte`; shell `web/app/index.html` (embedded as `web.SPAShell`).
- Routing: Routify v3 (`routify.config.js`) scans `web/app/routes/` → generated `web/app/.routify/` (gitignored, never hand-edit).
  A section's wrapping layout MUST be `_module.svelte` — a `_layout.svelte` renders as a sibling route, not a wrapper.
- Data/forms: `@tanstack/svelte-query` (`lib/query.ts`, `lib/api.ts`), `@tanstack/svelte-form`, `valibot` schemas (`lib/schemas.ts`).
  Toasts: `svelte-sonner` (`lib/toast.ts`), bottom-right, swiped away left, right or down (`swipeDirections` on the one `<Toaster>` in `App.svelte`: sonner derives right and down only from the position, and on the full-width phone toast the natural flick is horizontal either way); **an action whose result belongs to the thing on screen answers on its own button instead** (`components/shared/OutcomeButton.svelte`, state from `createOutcome()` in `lib/outcome.svelte.ts`): a spinner while it runs, green with a check on success for 1.6 s before the footer moves on ("Open in library", "Requested"), red with a cross on failure.
  The failure's reason goes as the next attempt starts: an error toast from md, and below md, where a toast would land on the sheet's footer and its add button, a bubble above the button that lies over what is there and lets taps through, gone at the first touch anywhere or after 4 s.
  Neither changes the footer's size: a line of text under the button would make it taller and move the centred modal, or the phone sheet, which sizes itself from its footer.
  The add and request flows use it, so nothing lands on a sheet's footer, the phone's included, and the phone add screens stay on the title they added.
  The button is one element through every phase, so the footer's held and requested branches yield to it while `outcome.showing(key)`.
  Icons: `@lucide/svelte`.
  Class merge: `twMerge` from `tailwind-merge` (strings, falsy values and arrays; for the object form use Svelte's own `class={{…}}`) — never duplicate elements in `{#if}/{:else}` just to swap classes.
- **A day is not an instant, and `lib/dates.ts` is where that is decided.**
  A provider's air or release date is a day.
  It reaches the SPA as ten characters (`2022-08-08`) or as exactly UTC midnight (`2022-08-08T00:00:00Z`, how `air_date` and an upcoming movie's `digital_release_date` are sent), and `dayOf` recognises both.
  `parseDay` reads one as local midnight of that day, so it formats as that day in every time zone; `formatDateTime` shows no time for one and `formatRelative` counts it in calendar days.
  An instant is counted the same way once it is 24 hours away (`calendarDays`): "yesterday" and "2 days ago" name days, and elapsed hours rounded to days call yesterday morning "2 days ago" from noon on.
  Read with `new Date(iso)` instead, it is the day before for every viewer west of UTC, with a time of day nobody announced.
  `lib/calendar.ts` builds every event date through `parseDay`, and its windows (`next30Range`, `monthGridRange`) are bounded by UTC midnight of the viewer's local day (`utcDay`), the terms such a date is stored in: the agenda starts with today, not with now, so a release dated today stays listed all day.
- **The month grid never scrolls from `lg`, so a cell shows the rows its height holds.**
  `MonthGrid`'s weeks share the height the viewport leaves (`minmax(0, 1fr)`), and `slots` derives from the grid's measured height how many rows a cell has, three at most and two at least: a day's releases show as chips while they fit, and one more than fits spends the last row on "+N", which opens the day's popover.
  **Two is the floor because a day with releases always shows the first of them, with "+N" under it**; a count and no title says nothing.
  Where two rows do not fit at the usual spacing the cell goes `tight` (2px gaps, 4px of vertical padding), the weeks keep the 74px that costs (`minmax(74px, 1fr)`), and a window shorter than that scrolls the grid inside its panel.
  The 108px floor three rows need clipped the last weeks of a six-week month on a short window, with nothing to scroll (#316).
  The constants beside `slots` are the cell's own metrics (border, padding, date line, chip and gap) and move with its classes; the "+N" label stays on one line.
  Below `lg` a cell grows with its content and always has three rows.
- **The top bar carries the page's title as its `h1`; a section page draws none of its own.**
  `TopBar.svelte` shows the section's name (`SECTIONS`) at a section root, ends a settings page's breadcrumb on its title as the `h1` (`SETTINGS_TITLES`), and on a record's detail page keeps a plain breadcrumb, since the hero there carries the `h1`.
  It is one fixed 22px row the header centres, so the bar keeps its height whichever it holds.
  A title in the bar on some tabs and an in-page `h1` on others put the heading in two different places between tabs (#73).
  A page whose heading follows its own state claims the bar's title with `pageTitle.claim(path, title)` (`lib/page-title.svelte.ts`: a books shelf, the activity view); the claim names its path, so it cannot outlive the page.
  The library lists (Movies, Series, Music, Books) put their count line first in the page, `md:hidden`, since from md the row under the toolbar carries the same counts.
  A new section needs a `SECTIONS` entry (`lib/page-title.svelte.ts`) or it has no heading and no document title.
- **The document title has one writer, `components/layout/DocumentTitle.svelte`, and no page sets `<svelte:head><title>` or `document.title`.**
  Mounted by the root `_module.svelte`, so it runs with and without the shell, it writes `<part> · <part> · Streamline` for the route `activeRoute` resolved, the parts coming from `documentTitle.partsFor(path)` in `lib/page-title.svelte.ts`: at a section root what the top bar shows (the `SECTIONS` label, or the page's `pageTitle` claim, so `/activity` is "Queue & History"), on a settings page `Settings › <its SETTINGS_TITLES title>` (the deepest named path, so a user's page is "Settings › Users"), under any other section the section's label, and plain `Streamline` outside every section.
  A page showing one record claims the parts itself, most specific first: `$effect(() => documentTitle.claim(path, [movie?.title]))`, `[album, artist]` on an artist page while `?release=` names an album, `["“query”", "Search"]` on `/search?q=`.
  The claim is keyed by path like `pageTitle`'s and read back only on that path (the next page mounts before the URL changes); empty parts are dropped and an empty claim leaves the derived title, which is what shows while the record loads.
  Only the 404 claims with a `null` path, which holds on any path while the page is mounted, since it cannot know its own.
  Every part is a Paraglide message or a record's own name; the separators and the app's name are not translated.
- **Manual search reads in plain words by default** (`components/shared/ReleasesTable.svelte`, facts in `lib/release-facts.ts`); the table is the « Technical details » switch, remembered per browser as `streamline:releases:technical`.
  Release language is parsed client-side from the name (MULTi/DUAL, VOSTFR, VF/FRENCH…, else VO) because the search API does not carry it yet — it belongs in the backend parser eventually, and then `langOf` reads that field.
  A file already on disk is described from its probe, never its renamed filename.
  Grabbing over existing files is a confirmation on **Select** (`existing` / `existingCount` props), not a toggle: a confirmed grab is what sends `replace_existing`.
  With `missingCount` above zero as well (the music modal passes an album's missing tracks, or for the discography those of the albums a pack would link — monitored, hydrated, not upcoming, wanted/paused/failed, `ListPackAlbums`' rule; `SeriesReleaseSearchModal` takes `missingCounts` per scope from the series page, counted as the server's `wantedAiredEpisodes` — wanted and not dated in the future — so the number is what a grab without replace is actually for) the confirmation gains a third, decisive answer, *Download missing tracks only*, which grabs **without** `replace_existing` — the importer already leaves a track holding a file alone in that case.
  `filesPath` (an album, a discography, a season or the whole show; not an episode) adds a *Files* toggle per release, one open at a time, and the same panel inside the confirmation: `components/shared/ReleaseFilesPanel.svelte` POSTs the release to `/music/albums/{id}/release-files`, `/music/artists/{id}/release-files` or `/series/{id}[/seasons/{n}]/release-files` and `ReleaseFilesView` (which the upload sheet draws a discography's preview with too) folds the answers into a flat list or, for a discography (`filesKind="discography"`), the waiting albums the pack fills — sorted filled first — plus the folders the import skips (`kind` tracks, episodes or discography; "missing" is a track with no file, or an episode the server marks `wanted`, i.e. wanted and aired) lazily, `retry: false` and no focus refetch, since every call is a `.torrent` fetch from the indexer.
  Never fetch it for the whole result list.
  `indexer_private` and `previously_grabbed_at` are stamped server-side on every search result (`quality-scoring.md` has the `ConfiguredIndexer` lookup).
- **The artist page's sections carry their own bookmark, and from md they collapse.**
  The bookmark (`ReleaseList`, `ReleaseAccordion`) PATCHes each album that differs through `runBulk`, so every flag it moves is `monitor_pinned`, as a release's own bookmark is.
  A section starts open when `library.music_monitored_types` names one of its types or when a release in it is monitored, holds a file or is selected; `/config/library` is admin-only, so for anyone else the config simply adds nothing.
  Open state is per mount, `{#key artist.id}` resets it between artists, and the phone accordion does not collapse.
- **Queue, history and torrent rows link to the title they are for**, with the events feed's targets (`eventSubject`): `mediaHref` in `lib/activity-touch.ts` (an album opens its artist with `?release=`, an episode its show).
  A queue/history row reads its media refs (`EpisodeRef.series_id` is set there too); a torrent reads `Torrent.media` (`TorrentMedia`, from its newest record through `db.DownloadRecordsByHash`, asked only for the hashes the engine lists).
  On desktop the row's title (activity) or the torrent's name (torrents) is the link, `stopPropagation` keeping the row's own click; the expanded detail, the phone sheet and the torrent drawer carry a "Voir la fiche" action.
- **Queue & History has four views in one page** (`ActivityViewSwitch`, `?view=history|events|blocked`).
  The strip scrolls like the filter chips (`filter-chips`, `dragScroll`), the active cell kept in view, and below `md` a count over 99 reads `99+`, which is what lets the four cells fit a 360 px phone in French.
  **Blocked** (`BlockedList.svelte`) lists `GET /activity/blocklist`; block, allow, cancel and remove all go through the one `DownloadConfirmDialog`, whose *Block this release* box starts ticked only for a stalled download.
  A blocked release in a manual search carries its mark in place of the grabbed-before one and is never the recommended pick (`lib/release-facts.ts`).
  Between `md` and `lg` an expanded row's buttons sit under its details.
  A stalled queue entry says how long it has received nothing (`stalledLabel`, `formatIdle`) and what comes next (`nextStep`, from `next_step`), and **Replace** is offered on any downloading, stalled or paused entry with `can_replace`.
  A release blocked as `stalled` is worded from `idle_seconds` and `replaced_by` (`failureText`), never from the server's English `failure_reason`.
- **Torrents, transcoding, metadata changes and imports are top-level routes** (`/torrents`, `/transcoding`, `/metadata-changes`, `/imports`), not `/activity/*` and `/library/*`.
  The Activity nav group therefore cannot rely on a recursive `isActive("/activity")` for its highlight — `activityGroupActive` (`lib/activity-nav.ts`) names its four routes (`ACTIVITY_ROUTES`: `/activity` and the first three).
  `[...404].svelte` `location.replace`s the old URLs before rendering, for bookmarks and an installed app's history.
  The API paths (`/api/v1/library/imports`, `/api/v1/torrents`) did not move.
- **Torrents and Transcoding are in the nav only while their feature is on** (`activityFeatures()` in `lib/activity-nav.ts`, read by `Sidebar`, `SidebarRail`, `BottomNav` and the search pages in `lib/search-model.svelte.ts`).
  Torrents needs an enabled `builtin` download client (the page lists that engine only, and `/torrents` 404s without one); Transcoding needs `transcoding.enabled` (`/transcoding/*` 409s while off).
  Both read the settings pages' own query keys (`["download-clients"]`, `["config","transcoding"]`), so a toggle there updates the nav at once, and both count as off until the config has answered, so a disabled row never flashes in at load.
  `transcodeCountsQuery` is gated on the same flag and does not send the nav's `/transcoding/queue` request to collect a 409.
  The routes themselves stay reachable by URL and still explain the off state; the Transcoding *settings* section stays in search, since that is where it is switched on.
- **In-flight work is visible app-wide from one component.**
  `components/layout/GlobalActivityBar.svelte` sits in `App.svelte` inside the `QueryClientProvider` and shows a 2px indeterminate bar whenever `useIsFetching() + useIsMutating() > 0`, after a 300ms delay so cache hits don't flash.
  Queries carrying `meta.silent` (sidebar badges, the dashboard's background polls) are excluded from the fetching count so a poll never raises the bar.
  It is `z-[300]` — above the modal layer (`z-50`) and the `Select` portal (`z-[200]`) — because the case that made it necessary was an indexer search taking ~15s *inside* a modal, which read as a stall.
  Per-view skeletons stay; this covers everything they don't, including background refetches that leave stale data on screen.
- **Every remote image goes through `components/shared/Img.svelte`, which reveals it only once it has decoded.**
  The `<img>` renders `opacity-0` and drops that class after `load` resolves `img.decode()`, so a slow connection shows the container background and then the finished image instead of painting it in bands (#62).
  Three ordering rules carry the whole design: the `transition-opacity duration-200 motion-reduce:transition-none` classes come **first** so a caller that animates the element keeps its own timing (`MovieDetailSimilar`'s `transition duration-300` hover zoom would otherwise be rewritten to opacity-only by tailwind-merge); `opacity-0` comes **last** so it beats a caller's own opacity; and the reveal *removes* `opacity-0` rather than adding `opacity-100`, so the blurred hero backdrops settle back to their `opacity-70` instead of being forced opaque.
  A `decode()` rejection calls the caller's `onerror` — guarded on the element still holding the src that was decoding, since `decode()` also rejects when `src` changes under it — and reveals anyway, so a caller without an error path gets the browser's broken-image behavior rather than an element hidden forever.
  `Poster.svelte` keeps only the 404 retry loop and passes `handleError` down; its `visible` flip remounts `Img` per attempt, which is what resets the reveal state.
  The four brand/logo `<img>`s (`AuthCard`, `BrandLogo`, `Sidebar`, `SidebarRail`) stay raw — local assets that never stream, and `BrandLogo` owns its own fallback.
  So does the tracker captcha in `IndexerLoginDialog`.
  No skeleton and no BlurHash: the fixed aspect-ratio container every caller provides is the placeholder.
- **The system health pill and its panel say what `/system/info` measured, and which settings page fixes it** (#184).
  `lib/system-health.svelte.ts` derives everything: `healthCauses(info)` is the list, `createSystemHealth()` the state, and the server sends no status of its own.
  Four states: `action` (a data or database volume at 90 % or more, an offline library root), `attention` (such a volume from 70 %, `ffmpeg_warn`, `hardcover_auth_warn`), `ok`, and `unknown` while there is no answer, the first load and a failed one alike; an answer kept from an earlier fetch still counts.
  **`https_warn` is information**: it is listed under "Good to know" and never counts, since it holds on every install without `STREAMLINE_PUBLIC_URL` and would keep the pill amber for good.
  The data and database volumes are one cause when they have the same size and free space within 64 MiB, the API not naming volumes.
  From md it is `HealthPill.svelte`, a button opening a non-modal `role="dialog"` drawn in place (not portalled, so Tab goes from the pill into the panel and closes it on the way out); the visible number shows from two causes, the accessible name always carries it.
  Below md the bottom nav's More button carries a dot (`action` and `attention` only, ahead of the pending-requests dot, and named in the button's label) and its menu a "System status" line that swaps the sheet for the panel's.
  Both draw `HealthHeading` and `HealthCauses`.
  Admin-only, like the endpoint.
  Nothing polls: the answer is fetched again on window focus, on an invalidation, when another observer of `["system", "info"]` mounts, or by "Check again".
  The query sets `notifyOnChangeProps: "all"`, because the panel first reads the failure and the times long after the pill read `data`, and TanStack Query only reports properties already read.
  `e2e/web/health_pill_test.go` covers the states, the order, the keyboard and the phone.
- **A detail hero's blurred backdrop is `components/shared/HeroBackdrop.svelte`** (movie, series, `MediaHero`; the person page passes a fixed height).
  Its art is `object-cover` over the section, so it follows the section's height except while text in the hero is open.
  The hero calls `provideHeroHold()` (`lib/hero-hold.svelte.ts`); an expanded `ClampedText` opens the hold from a pre-effect, before the text grows, which measures the backdrop layer, and closes it on collapse or unmount.
  A new layout width drops the hold.
  `ClampedText`'s grid-row pin also drops only on a layout-width change, never on a pinch-zoom or a phone toolbar's `resize`.
  `e2e/web/movies_test.go` covers the hold, its release on a width change and a second expand.
- **`GET /movies` filters, sorts and pages in SQL, and carries a `file_summary` rollup instead of `media_files`.**
  `movie.FilterList` + `db.FilterMovies` had existed as dead code since the series push-down; the handler still called the unfiltered `List` and the SPA pulled the whole library to filter in the browser.
  The rollup (`db.MovieFileSummaries`, one lean scan over the page's ids — the same trade `EpisodeCounts` makes for series) carries `file_count`, `size_bytes` and the *largest* file's parsed `resolution`/`codec`, which is everything the grid's size and quality columns, `MovieActionsMenu`'s file count and the bulk-action totals need.
  `media_files` is **detail-only**; `MovieActionsMenu` reads `file_summary?.file_count ?? media_files?.length` because it opens from both.
- **Cast is not a column on a title.**
  It lives in `persons` + `credits` and is read only by the two detail handlers, through `db.TitleCredits`, in the credit's billing `order`, split into `cast` and `crew`.
  The list paths carry no cast at all, which is why they need no projection to avoid one: `movieListColumns`/`tvShowListColumns`/`withLeanMovie` existed solely to subtract the old `cast` JSON blob — ent decoded it into a `[]CastMember` per scanned row, and one page walk of a 610-movie library put 480 MB of garbage on that single `Unmarshal` for a field no list response emits — and died with the column.
  **The lesson survives them**: a JSON field on `Movie`/`TVShow` is decoded on every row of every list and drift sweep, so a new one needs that cost measured before it lands.
  `overview` was measured too and deliberately kept — a plain string column has no decode cost, and it *is* emitted.
- **Both library lists paginate server-side with an appending infinite query** (`routes/{movies,series}/index.svelte`), not through `apiAllPages`.
  The typed filter is debounced 250 ms before it reaches the query key, and both queries carry `placeholderData: keepPreviousData` — a new key otherwise falls back to `isLoading`, which unmounts the toolbar the user is typing in and takes the caret with it, so every keystroke read as a page reload.
  Consequences, all deliberate: the **browser-side monitored tabs are gone** (`MonitorFilterTabs`, `MonitorFilter`), and monitoring is a server facet like the others (`monitored=` on the lists, the counts and the selection); the movies footer's "N GB monitored" was dropped rather than rebuilt.
  Tab counts come from `/movies/counts` and `/series/counts`; the latter carries `missing` for exactly this, and `missing` reuses `db.missingEpisode` so the tab's count and the tab's contents cannot drift.
  The "N of M" line from md is what has been loaded out of what matches; **Select all** (toolbar, bulk bar and list header alike) selects every match through one request, `GET /movies/selection` or `/series/selection` with the list's filters: each match as a slim row (`MovieSelectionRow`/`SeriesSelectionRow` — id, monitored, file or episode counts), which is all the bulk bar reads.
  A hand-picked selection maps the loaded cards to the same rows (`movieSelectionRow`/`seriesSelectionRow`), so the bar never needs a full title.
  A filter change while the request is in flight cancels it (`selectionEpoch`), or it would select the next filter's rows.
- **The dashboard's Library card always draws its four lines, in one order** (`components/dashboard/LibraryLedger.svelte`, fed by `ledgerEntries` in `lib/dashboard.ts`): movies, series, music, books.
  All four come from one request, `GET /library/summary` (the counting rules are in `media-lifecycle.md`, "Library summary").
  While it is on its way each line is a skeleton in its place, a failure with nothing cached makes each a line naming its library with a Retry that asks again, and figures once read stay through a failed refetch.
  While its last answer is a failure the summary is asked again every 15 s (`pollWhileFailed` in `lib/query.ts`, a `refetchInterval` that is off otherwise), and so are the failed movies.
  TanStack puts a query without data back to `pending` on every attempt, so the card reads a failure off `errorUpdateCount`: through an automatic attempt the error lines stay mounted, or their `role="alert"` would be announced every 15 s, and only a press on Retry shows the skeletons.
  The query is `meta: SILENT` and raises no toast: the lines are where the failure shows.
  No line is ever hidden, since no vertical can be switched off.
- **The summary is refreshed by the query client, not by its callers.**
  It depends on four query families and a query has one key, so `LibraryQueryClient` (`lib/query.ts`) invalidates `["library", "summary"]` whenever `["movies"]`, `["series"]`, `["music"]` or `["books"]` is invalidated, once per run of calls (`QueueWatcher` invalidates the four in a row).
  A write that changes a library invalidates its family as every page does and the dashboard follows.
  A narrower key (`["movies", "counts"]`, one show) does not refresh it.
- **The dashboard's failed movies are their own query**, `GET /movies?status=failed` under `["movies", "failed"]`: the count is `total`, the titles named are the first page's, and only a member who can act on them asks.
- **`?query=` matches accent-folded, in SQLite, through a registered `fold()` function** (`internal/db/fold.go`, used by `FilterMovies` and `FilterTVShows` over title *and* original_title).
  `LIKE` folds ASCII case only, so `detective` matched none of `Détective Conan` — a French library was unsearchable without typing the accents.
  A Go callback per row costs nothing extra: a leading-wildcard `LIKE` scans the column either way, so no normalized column and no backfill.
  Both spell the Latin letters NFD leaves whole as they are typed (`coeur` finds `Cœur`) from one table, `internal/utils/latin` on the server and `LATIN_SPELLINGS` in `lib/text.ts`, which must stay equal, and both `sortLetter`s file `Œuvre` under O. It mirrors the SPA's `fold()` (`lib/text.ts`), which is the only client-side matcher — both search surfaces (`lib/search-model.svelte.ts`) query `/movies`, `/series`, `/episodes`, `/music/artists`, `/music/albums`, `/music/tracks`, `/books` and `/people` with `query=` instead of pulling the libraries through `apiAllPages` and filtering `title` in the browser; pages and actions are still folded locally.
  **The search surfaces never ask for a total**: `/movies`, `/series`, `/music/artists` and `/books` get `with_total=false` (they count for the library pages unless told not to), and `/episodes`, `/music/albums`, `/music/tracks` and `/people` answer none at all, since nothing but search lists them; the count was a second pass over every match per keystroke, for an "N of M" hint only the phone and tablet layouts showed, and the hint is gone.
  Each search passes its query's `signal`, so the next keystroke cancels it on the server: four left running hold every database reader (`readConns`) and stall the whole app.
  `model.pending` is true from the keystroke until every one of those searches has answered for the typed text (the 200ms debounce, then any `isFetching`): the field's search icon becomes a spinner and an empty list reads "Searching…", since "No matches" shown before the server was asked read as a verdict.
  Albums, singles and EPs are three `/music/albums` searches filtered by `type=` (live, compilation and other count as albums), each its own section with its own limit, or an artist's dozen singles pushed every album out of one shared list.
  An album, a track and an episode have no page of their own: an album hit opens `/music/{artist}?release={album}` (the discography tab on that release), a track hit its album the same way, an episode hit `/series/{id}?tab=episodes&season=N&episode=ID`, which `routes/series/[id].svelte` reads off the route **params** (`window.location` still names the outgoing page at mount, so its `?tab=` writer only writes once the location is the series' own) and answers with one route-level `EpisodeDetailModal` — the phone accordion and the md+ table are both mounted, so opening the sheet inside each showed two; closing it strips `season`/`episode`.
  An artist matches on its MusicBrainz aliases and on an album's title or aliases too (`foldAliasContains`, each alias read through `json_each`, never a LIKE over the JSON text, which escapes `&`), and albums and tracks match on their aliases as well, so a Japanese or Cyrillic library is found by its Latin names; an artist is ranked by the server behind every artist whose name, sort name, genre or alias matches (`byArtistMatch`, only while no `sort` is sent), or the five newest artists with a matching album took every row ahead of the one named the query: one found only through an album whose own row is listed is left out of the list (`foldedArtists`), and otherwise says which album matched (`via “…”`); a book series says its volume count where a book says its year.
  For an admin, every settings section (`SETTINGS_SECTIONS` in `lib/settings-nav.svelte.ts`, the one table the sidebar, the touch index and the top bar also read) joins the pages as `Settings · <section>` once something is typed — listed on an empty palette they buried every other page.
- **A cast member is a route, not an outbound link.**
  `DetailCast` links each member to `/people/{person_id}` (`routes/people/[id].svelte`), which renders the person's library credits as two `PosterCard` grids — the character goes in the card's `detail` slot.
  **`person_id` on the cast entry is the only key that works**: a series actor comes from TVDB with `tmdb_id: 0`, so a link built from the provider id sent every one of them to the same page.
  `LookupDetailPanel` passes `external` to keep the provider link there instead: its cast belongs to a title that is not in the library yet, so those entries carry no `person_id` at all, and the panel lives inside the add/request modal, which a route change tears down.
  The endpoint 404s a row id no person occupies, so the page treats a 404 as an empty state rather than a failure and sets `retry: false`.
  `lib/people.ts` holds the initials monogram both the grid and the page fall back to; `lib/status.ts` grew `seriesStatus` so the credits grid and `SeriesGrid` badge a show the same way.
  Both search surfaces also fetch `/people` on the same `titleSearch` gating as the two libraries, in a `people` section ordered under the title hits — people are deliberately **out** of `TitleItem`/`isTitleItem`, which describe the libraries.
- **A poster's caption overlay clamps the same way on every card that draws one** (`PosterCard`, `ShelfCard`, the movie page's "More like this" row, each with its own markup): the title and the line under it take one line each (`line-clamp-1`), and hovering the card or focusing it with the keyboard lifts both clamps (`group-hover:line-clamp-none` and the focus twin), so the full title is readable before the click.
  The overlay is anchored to the poster's bottom edge and grows upward over the art, so nothing around the card moves.
  A touch screen has no hover and keeps the one-line title.
  A change to one card's clamp goes to the other two, and a new card with a caption over its art takes the same classes rather than `truncate`.
- **Every search surface pins a way out of the library.**
  From `TITLE_MIN` characters `createSearchModel` returns `lookups`, one `LookupItem` per add flow (movies, series, artists, books), and `LookupStrip.svelte` draws them as "Not in your library?
  Add" (or "Request") followed by four kind chips with their icons, **on one line at every width**: the strip is an `@container` that sheds the question below `@xl`, and the chips follow the verb and never shrink.
  **The visible text never carries the query** — it is in the field right above, and in each chip's accessible name.
  A sentence holding the query pushed the chips along with every keystroke and, on a phone, left no room for their icons.
  They are the app's `h-8` secondary button, which the touch floor in `input.css` grows to 44px below lg; below `@md` they tighten to `px-2` so the icons fit a 390px phone in both locales.
  **The strip is pinned outside the scrolling list, never a section in it**: as trailing rows it sat 900–1000 px down every surface as soon as the library matched a dozen titles, which is exactly when the title you meant is the one not there.
  The palette pins it at the bottom, the search page (`routes/search.svelte`) under the field, because the on-screen keyboard covers the bottom of a full-screen view while you type.
  It shows whether or not anything matched, **except while the query is the start of an add/request action's label** ("add", "add movie", « ajouter un f »): that is someone typing toward the existing "Add movie…" action, and the strip would offer to add a title named "add movie".
  Only the start of the label counts (`addActions()` in the model), so a title called "Movie" still gets the strip.
  The lookups still close `model.flat`, so the palette's ↑/↓ cursor walks rows then chips (↑ from the first row lands on the last chip), and Enter (the phone's Search key on `/search`) takes the first chip when the library has nothing — **but not while `model.pending`**: until every library search has answered, an empty list is no verdict, and a fast Enter sent people to the add flow for a title they held.
  **It names the kind of title, never the provider** (not "Search TMDB…"): which source answers is the backend's business, and it may change or be several sources aggregated.
  A chip's accessible name is the whole action ("Add movie “…”…", or "Request movie “…”…" on `auth.canAddDirectly` false).
  A chip calls no provider.
  `searchNav` hands it to `openAdd(kind, query)` (`lib/add-flow.ts`), which dispatches the existing `streamline:open-add-{kind}` event with the query in `detail`; every opener (the + button and menu, the library empty states, the palette's actions) goes through `openAdd`, and AppShell listens through `onOpenAdd`, so the event name lives in that one file.
  AppShell keeps the query in one `addQuery` for all four flows and overwrites it on every open; an opener with no query sends `""`, which clears it.
  The per-kind wording (action, chip, lookup label, request variants) and icon are one `ADD_FLOWS` table in the search model.
  The modal or screen (`seedQuery`) then opens already searching it, skipping its debounce, and on a phone leaves the keyboard down over the grid it came for.
  The chips read the live query rather than the 200 ms-debounced one, since nothing is fetched until a pick.
  The empty state says "No matches in your library" when the strip is there, plain "No matches" for a query too short to have it.
  Provider results inlined on a debounce were considered and left out: that is a provider call per pause in typing against rate-limited APIs (#70).
- **The palette runs an action or a lookup row only once it has closed** (`hide(then)` in `CommandPalette.svelte`).
  It is a modal `<dialog>`, so everything outside it is inert until `close()`: an add modal opened during the exit animation could not take focus, and the palette's focus restore then parked focus on `<body>`.
  Escape and typing never reached the add modal, which is how every palette action had shipped.
  Navigation items still close and navigate at once.
- **The bulk bar's `⋯` covers the per-title kebab minus what the bar already promotes, and minus what has no bulk meaning.**
  `{Movie,Series}BulkActions` promote Monitor/Unmonitor/Search/Quality to buttons, so the kebab holds only Rename/Refresh/Delete.
  **Change match** is per-title by construction — it repoints one row at one provider id — and correctly has no bulk form; **Rename files…** was the one real gap, and it is the action a naming-template change needs across a whole library.
  It applies without a preview (one per selected title is a request each to render a list nobody reads at that length — the per-title kebab keeps its preview modal), behind a confirm, over the subset with files on disk (the selection row's `file_count` / `have_episodes`) so the toast's count is what was acted on.
  `run()` in both components takes that subset as an optional last argument; everything else still defaults to the whole selection.
- **Music and Books select too, through one shared bar** (`components/shared/LibraryBulkActions.svelte`, the twin of `{Movie,Series}BulkActions`, fed `BulkRow`s: a key, the title's REST `base` as in `LibraryActions`, `hasFiles`, and the `monitor` values its two buttons write).
  `LibraryToolbar` takes the page's `selection` and draws the toggle, **Select all** and, below md, `SelectionTopBar`; `ArtistCard` and `ShelfCard` carry `PosterCard`'s contract (`onSelect`, `selectionActive`, a long press through `lib/long-press.ts`), `ArtistTable` a `SelectBox` column.
  State is a `Selection<string>` (`shelfKey` on the shelves, where a book and a series can share an id).
  **Monitor writes only what is not followed** (`all` on an artist at `none`), so an artist on `future` or `manual` keeps its policy, and the toast counts what was written; **the books bar has no monitor buttons**, since a book follows two formats and one switch names neither.
  There is no `/selection` endpoint for these lists: **Select all** walks the list's own pages with the page's filters (`apiAllPages`).
- **Torrents and Activity (queue and history) carry bulk selection too, admin-only, and each action runs on the subset it applies to.**
  `TorrentBulkActions` and `DownloadBulkActions` reuse `BulkActionBar`/`BulkTouchBar` and `runBulk` (there are still no batch endpoints).
  Pause takes what can be paused (the drawer's own `canPause` set for a torrent; anything not paused for a record), Resume takes only paused rows, and a **held** record is left out of pause, resume and cancel alike — the server 409s all three on it, so counting it as a failure would read as a bug.
  The toast counts what was acted on, not the selection.
  Selection state is `lib/selection.svelte.ts` (`Selection<K>`, keyed by hash or record id so the 2 s poll cannot strand a stale row; pruned when a row leaves the list, cleared on any filter or view change).
  The tables grow a `SelectBox` column; below md there is no checkbox, so a press and hold on a `TouchRow` (`lib/long-press.ts`) starts selecting, every tap then toggles, and the top bar becomes the selection: `SelectionTopBar` draws nothing in place and claims `lib/selection-header.svelte.ts`, which `TopBar` renders below md as close · count · select all over its own row (made `invisible`, not unmounted, so the header keeps its height).
  This is the contextual app bar Gmail, Photos and iOS Mail use.
  It replaced a band pinned under the top bar, which pushed the list down as selecting began, hid the toolbar or chips it took the line of, and sat between the rounded cards as a strip belonging to neither; the toolbar and chips stay on screen throughout, on Movies and Series too.
  The long press swallows the following click on the **window**, not the row: entering selection mode re-renders the row, so the element that saw the hold is not the one the click lands on.
- **The open torrent is in the URL (`/torrents?hash=<info hash>`), and a queue or history record links to it.**
  The Torrents page reads `selectedHash` from `?hash=` and writes it back as the drawer opens and closes, through `syncRouteQuery` beside its chips, search and sort, so the drawer survives a reload and anything can deep-link it.
  A hash missing from a *settled* listing (`isSuccess && !isFetching`, so the nav's cached copy cannot drop a hash the refetch on arrival brings in) clears the selection, which also stops the detail query polling a 404 after a torrent is removed elsewhere.
  Queue and history entries carry `torrent_hash` (lower-cased server-side); `ExpandedRowDetail` and `ActivityDetailSheet` show **Open torrent** when `torrentHref` (`lib/activity-nav.ts`) finds it in the builtin engine's list — `builtinTorrentsQuery()`, the same `["activity","torrents"]` entry the nav counts already poll, so the Activity page adds an observer, not a request.
  The page shows that engine only, so a record held by qBittorrent, Transmission or Deluge, or whose torrent is gone, gets no link rather than a drawer that cannot open.
  The link shows on a held record too: its torrent is still there to inspect, and the verbs it hides are the record's.
- **The Activity and Torrents touch rows swipe: right for the row's start action, left for its end action** (`TouchRow`'s `swipeStart`/`swipeEnd`, gesture in `lib/swipe-row.ts`).
  Queue: pause or resume / cancel; history: retry import (failed only) / remove; torrents: pause or resume (the drawer's `canPause` set) / remove.
  Each list derives its swipes from the same rules its sheet uses for buttons, so a swipe never offers a verb the sheet hides; a held record has none, and none exist for a non-admin or while selecting.
  Pause and resume run at once, like the sheet's buttons; cancel, retry and remove open **the same dialog** the sheet or drawer opens (`DownloadConfirmDialog`, `TorrentRemoveDialog`, both extracted for this), so a swipe never destroys anything on its own.
  The row keeps `touch-action: pan-y`: a gesture becomes a swipe only once it has moved 10px and clearly sideways, a vertical start stays a scroll, and the move cancels the long press first.
  Letting go past 30% of the row (capped at 112px) commits, the revealed action filling with its colour at that point; the lift's click is swallowed (`swallowNextClick`, shared with `long-press.ts`) so a swipe never also opens the sheet.
  The divider moves to a wrapper around a swipeable row, because `last:` has to see the list's own children.
- **The dashboard's arrivals shelf mixes the four media in one order the server gives** (`GET /library/recent`, `db.RecentArrivals`, drawn by `components/dashboard/ArrivalsShelf.svelte` through `lib/dashboard.ts`).
  The page cannot order the kinds itself from the library lists: each sorts *within its own kind* (movies and series on `create_time DESC` by default), which says nothing about how they interleave.
  An arrival is an import, not a record: the files of one movie, show, album or book format that landed within `additionWindow` (1h) of the newest of them, at that file's import time.
- **A series arrival is dated by its import, not `added_at`, and the card names the batch** (`additionLabel`, `lib/additions.ts`).
  `added_at` is when the show record was created; a show followed since March that took an episode this morning is one of today's arrivals.
  `last_added` on a series list row (`EpisodeCounts.LastAdded`, `media-lifecycle.md`) is the same rollup, for API clients: the SPA reads neither field.
- **Settings pages pick one of two save models, never both on a page.**
  Save-per-control with no form and no Save button (`series`, `music`, `media-probe`, `library`, `logs`, `transcoding`): checkboxes and selects fire on change, text inputs commit on blur, and a `drafts` record keyed by field name is what stops a focus-refetch from overwriting what is being typed.
  Or a TanStack form with a valibot schema and one Save (`auth`, `metadata`, the resource modals), whose `$effect` re-seeds *only while the form is clean*.
  `settings/library.svelte` is per-control precisely because it straddles two endpoints (`/config/library` + `/config/download`) that one form could not submit together; `settings/metadata.svelte` is a form because its password fields want an explicit commit.
  A new page adds its route, a `SETTINGS_SECTIONS` entry (`SETTINGS_TITLES` is derived from it) and a `createSettingsNav` item — the sidebar and the touch index read the same list.
- **Every config page calls `markConfigForm()`, whichever save model it uses.**
  `readOnlyLock()` returns false outside that context, so the field primitives (`TextField`, `Select`, `Checkbox`, `RadioCards`, `TogglePill`, `TypePicker`, `SubmitButton`) lock themselves only inside it.
  Settings → Extensions is the exception: its flows read `config.readOnly` themselves and end on YAML to paste.
  The form pages get it free from `ReadOnlyFieldset`; the save-per-control pages (`advanced`, `general`, `library`, `logs`, `media-probe`, `music`, `series`, `transcoding`) call it themselves.
  Before they did, nothing established it, so they hand-rolled `readonly={config.readOnly}` onto each raw `<input>` — and every `<Select>` on them stayed live on a read-only instance, opening a dropdown whose choice the server would reject.
  The call at the top of each page is the fix for the primitives; the hand-rolled attributes stay, since a raw `<input>` reads no context and `FieldLock` only draws the lock it is told to.
  The one settings page that does not call it is `backups`: nothing on it writes the config, and it must stay usable on a read-only instance.
- **A keyboard hint names the platform's modifier.**
  `lib/platform.ts` exports `modKey`, "⌘" on Apple devices (macOS, iPhone, iPad) and "Ctrl" everywhere else; the top bar's search hint reads `{modKey} K`.
  It used to say "⌘ K" on every platform, a key Windows and Linux keyboards do not have.
  The handlers keep accepting both modifiers, so this only changes what is shown.
- **A `type="search"` input draws its own clear button; the native one is hidden globally.**
  `input.css` strips `::-webkit-search-cancel-button` in `@layer base`, because every search field also rendered a themed lucide `X` and Chrome Android paints the native cancel as a full-size white glyph beside it — two crosses doing one job (#72).
  The type stays for the phone keyboard's Search key.
  The flip side is that a new search field with no `{#if q}` clear button has no way to clear at all; three (the two import-scan filters and the users list) had relied on the native one and grew a button with the rule.
- **Every visible string is a Paraglide message, and a message is a whole sentence.**
  Gluing English around a value is what left French screens reading "Valider 3 files" and "636 titles · scan cette minute-ci": a noun with an `s` appended, or a translated first half followed by a hard-coded second half.
  Three helpers carry the rule.
  `lib/nouns.ts` holds a `Noun` per counted thing (`NOUN_TITLE`, `NOUN_SERIES`, `NOUN_FILE`, `NOUN_SHOW`, `NOUN_ARTIST`, `NOUN_ALBUM`, `NOUN_BOOK`, `NOUN_EPISODE`, `NOUN_TORRENT`, `NOUN_DOWNLOAD`) with `count(n)` from an `_one`/`_other` pair and `items`, the whole set with its article ("titles" / "les titres"); `BulkActionBar`, `BulkTouchBar`, `SelectionTopBar`, `MediaFilterSheet` and the import `DecisionStrip` take a `Noun`, never a string, and the status tallies (`countWanted`, `countMissing`, …) live there too.
  `lib/message-parts.ts` keeps a sentence whole while one or more slots carry markup: `around()` for one highlighted word, `parts()` for several, returned in the translation's own slot order so a language may reorder them.
  `lib/roles.ts` `roleLabel()` is the only way a role is displayed.
  Counts pick `_one` vs `_other` on `count === 1`, the convention `nav-counts.ts` set.
  Brand names, codec names (Mono/Stereo included — see `media-info.ts`), config snippets and example placeholders stay literal.
- **The global `:focus-visible` outline lives in `@layer base`, so a component's own focus treatment overrides it.**
  Unlayered, it outranked every Tailwind utility: the pill search fields (an `outline-none` input inside a wrapper that lights up with `focus-within:border-accent`) drew a rectangle inside the pill on every tap, since Chrome matches `:focus-visible` on any focus of a text field.
  An element that sets `outline-none` or `focus:outline-none` must therefore show focus some other way — a wrapper `focus-within:` border or ring, `focus-visible:underline`, or the poster card's `has-[:focus-visible]` shadow — because the global ring does not rescue it.
- **On a touch screen and below md, search is a page — `/search` (`routes/search.svelte`) — not an overlay** (#140).
  It was a screen AppShell drew over the current page, which put nothing in history: Back left the page underneath and the search stayed on top of the next one.
  The top bar's phone button is a plain link to it; the typed query is its `?q=`, so Back from a picked result lands on the same results; Cancel and Escape go back when the page was opened from inside the app and replace it with `/` when it was loaded from the URL (`activeRoute.prevRoute` at mount); an action row (add, sign out) leaves first and runs once the previous page is back, so the add flow opens over that page rather than over search.
  From md the top bar's search bar is two controls picked by CSS on one media query, `pointer-fine` (`(pointer: fine)`, the *primary* input, so a tablet with a mouse attached counts as touch): with a mouse or trackpad a button that opens the command palette, on any other pointer (`not-pointer-fine`) a plain link to `/search`.
  A landscape tablet is ≈1180px wide, past lg, and its on-screen keyboard covers most of the palette's box; the page keeps its field at the top.
  The predicate is never written in JS, so the search bar and the page's own layout cannot disagree about what is a touch screen.
  **Ctrl/⌘+K opens the palette on any pointer**: a shortcut means a hardware keyboard, so no on-screen keyboard rises, and the palette is a top-layer dialog — routing the shortcut to `/search` instead pushed a duplicate entry when pressed on the page and, through `closeOnBack`'s path rule, closed an open add flow.
  On `/search` itself Ctrl/⌘+K focuses the page's own field (the page prevents it and the palette skips a prevented shortcut), so a search page never gets a second search box over it.
  The page's Escape leaves only when nothing else owns it: never while a modal layer is open (`dialog[open], [aria-modal="true"]` — `:modal` throws on engines without it), never during an IME conversion, only from inside the page (or `body`), and only once the dispatch has finished without anyone preventing it (`setTimeout`), since a menu over the page — the top bar's add menu, `DropdownMenu` — closes on Escape from a `document` listener added after the page's and prevents it.
  The shared `Modal`'s `stopPropagation` runs in Svelte's delegated listener on that same `document` node, so it never kept the page from leaving behind an add modal.
  On a touch screen the page covers the whole screen at any width (from md, its field and results in one centred `max-w-2xl` column — inside the full-width scroller, so the margins still scroll); loaded with a mouse from md it renders inline, and the shortcut hint shows from lg on the palette button only.
  A layer that is a destination of its own belongs in a route like this one; a layer over a page (a sheet) uses `closeOnBack` below.
  Neither fakes a history entry: a `pushState` behind Routify's back has to bypass its patched `history` (`useRoutify: false`) and is rewritten by every list page's own `replaceState` of its query, so Back reverted the filters picked in a filter sheet.
- **A held download is reviewed on a page or in a window, and `holdNeedsPage` (`lib/hold-resolve.ts`) says which.**
  An album with more than two files in doubt and a discography with a folder in doubt take `/activity/held/[id]`; the rest (films, episodes, books, one or two files, a hold with nothing to place) opens `HoldWindow` over Activity.
  Both read one `HoldReview` (`lib/hold-review.svelte.ts`): the server's plan plus what the reviewer changed, read back as rows, groups and counts, a track and its file or a discography's album and its folder being the same `Slot` and `Piece`.
  The rules of what is sure, in doubt or left aside are the server's (`docs/agents/downloads-and-imports.md`); this side only words them.
  Settling goes through `resolveHold`, and a refused import stays on the page as a banner beside untouched choices.
  The page takes 404 and 409 on its plan as "settled elsewhere".
- **An album's edition is shown and changed in one place** (`components/music/ReleaseEdition.svelte`, in the album panel and, `compact`, in the phone's accordion): the edition and why it is followed, the held import that waits on it, and what MusicBrainz asks about it.
  `EditionCompare` is the one dialog that changes it, shared with both hold surfaces, a modal from `md` and a sheet below.
  It opens at once on what the album already stores of its edition, since the other ones cost a MusicBrainz request, and keeps that row when the request fails or the edition is gone.
  What an edition changes (`lib/album-editions.ts`) compares songs by the server's `track_id`, by folded title only for a song the album has no row for.
  A held import's reason was written against the edition of its day: `importReason` says to check again when the album's list no longer matches it.
- **A page may take the whole window**: `AppShell`'s `full` drops the sidebar, the top bar and the bottom navigation, and `#main` stops scrolling, for a page with panes of its own.
  `routes/_module.svelte` decides it from `activeRoute`, not `window.location`, which Routify writes a tick later.
  Its layers' Back still closes them.
- **A page holding work that leaving loses calls `guardLeave`** (`lib/leave-guard.ts`): links and Back ask through the page's own dialog, a reload through the browser's.
  Routify's `goto` takes a route's file path with its params (`"/activity/held/[id]", { id }`), and throws on the address of a page with an id.
- **Every bottom sheet and full-screen layer closes on Back and never outlives its page** (`closeOnBack(isOpen, close)` in `lib/close-on-back.svelte.ts`, called at init; a sheet mounted only while open passes `() => true`).
  Back is Chromium's `CloseWatcher` (Android's system Back button and gesture, standalone PWA included): the topmost watcher gets it, so nested layers close one at a time — a lookup result's details sheet, then the add flow — and `LookupSheet` drops an expanded sheet to its peek first, as its Escape does; a watcher fires once, so one whose layer stays open is armed again.
  **Escape stays with each layer's own handler**: Chromium also routes Escape to the topmost watcher, and a watcher spent by an Escape keydown does nothing, or one Escape would act twice (and close a sheet whose Escape only collapses it).
  `Modal` and `ConfigFormShell` register too, though they are centred dialogs, so a confirm opened over a sheet is the layer Back closes.
  Where `CloseWatcher` is missing (Safari, Firefox) Back stays a page navigation, and the second rule closes the layer: **an open layer closes when the route's path moves off the one it opened on** — the path only, since a filter sheet rewrites the query on every tap.
  That rule is what keeps AppShell's layers (the add flow, the bottom nav's More sheet) off the next page; a route's own sheets unmount with it anyway.
  A new sheet or covering layer calls `closeOnBack`.
  **A sheet opened from a full-screen `ConfigFormShell` is rendered inside its panel** (as `TestConnectionButton` does): both are `z-50` and the shell is portalled last, so a sheet outside it is covered; and the shell leaves Escape alone while its panel holds another `aria-modal`, or one press would close both.
- **A connection test's result shows by layout** (`components/settings/TestConnectionButton.svelte`): `inline` in the desktop modal's footer, `block` under the fields of the full-screen form (below lg), `card` in a list, whose badge takes a row of its own when the card is under 22rem wide.
  A download client's save folder warning is the full panel in both forms from md; below md the form shows one line that opens `SaveWarningSheet`.
  In the list it is a badge and a toast, whose *Details* opens the client's form on the warning from md and the sheet over the list below it.
  It is never fetched on page load and never stored.
- **A scrimmed bottom sheet drags down to dismiss through the `sheetSwipe` action** (`lib/sheet-swipe.ts`, the physics of plein's `ModalSheet`), and its scrim carries `data-sheet-scrim` as the sheet's sibling, so it fades with the travel.
  `LookupSheet`, which has two heights to settle at, drives its own drag.
  The release reads the finger's speed over the last 100 ms of samples (none if it was held still for 150 ms before letting go, and cut at a turn, since a finger reversing without slowing down leaves no pause to end the window), never the average since the press: a flick past 0.45 px/ms goes its own way — a flick back up keeps the sheet — and anything slower dismisses past half the sheet's height.
  The average let a fast start lend a stopped pull enough speed to dismiss.
  A dismissal slides the sheet off from where the finger left it and calls `onDismiss` only once it is off screen, so the `fly` outro runs on an invisible node; handing the exit to that outro at release snapped the sheet back to its rest and faded it out from there.
  A press on a sheet springing back catches it where it is, and a drag the touch stream claimed ends with the touch, not on a late `pointercancel`.
- **Three template syntaxes are deprecated by Svelte and fail CI** (`lint:ts` runs with `--fail-on-warnings`): a block-local value is a declaration tag, `{const x = $derived(…)}`, never `{@const}`; a conditional class goes in the `class` attribute's object or array, never `class:`; and an action is attached with `{@attach fromAction(action, () => params)}` (`svelte/attachments`), never `use:`.
  `fromAction` keeps the action contract — set up once, `update` when what the params function reads changes, `destroy` on unmount — which the gesture helpers in `lib/` rely on to survive a parameter change mid-drag; a bare `{@attach action(params)}` would tear the listeners down and set them up again.
- **Every width breakpoint a component switches on is read through `createMediaQuery` (`lib/viewport.svelte.ts`), never a hand-rolled `matchMedia` listener.**
  It ignores a change while the page is hidden and, once the page shows again, reads the query only after 250 ms.
  A page in the background, or just back from it, can be told of a size it does not keep, and a phone that reads past `md` for a moment swaps its shell and its sheets for the desktop ones and back: an open torrent sheet turned into the side drawer under the finger coming back to it.
  `BottomSheet` hides itself past `hideFrom` the same way, never with `md:hidden`: CSS follows the passing width, so an open sheet blinks out and comes back.
  A one-off read in an event handler (`lib/outcome.svelte.ts`) still asks `matchMedia` directly, and `lib/swipe-tabs.ts` keeps a listener of its own, which swaps nothing on screen.
- **Back and Forward restore `#main`'s scroll position** (`lib/scroll-restore.ts`, installed by `AppShell`).
  Routify scrolls `#main` to the top after every render and `#main` outlives every route, so Back from a detail page used to land at the top of a list scrolled a hundred posters deep — and making search a route would have done the same to Cancel.
  Positions are keyed by the route URL with its query (a list's filters are its query), saved when the store moves (the outgoing page is still in the DOM then), restored only for `popState`, re-applied every frame for 1s so it outlasts Routify's own scroll-to-top and a cached list's first paint, and abandoned at the user's first wheel, touch, pointer or key.
  A link or a redirect to another path starts at the top, set here too, since Routify's own scroll-to-top did not always reach `#main`; a page's own `replaceState` of its query keeps its place.
  A page with a scroller of its own passes it under its own name — the phone search page's results list does (`restoreScrollOnBack(listEl, "search")`), so Back from a picked result lands on the same row; it mounts with its route, so the store's first emission is the traversal that brought it back.
  A page whose list is not cached by the time it renders comes back as high as it has grown within that second.
- **A page's filters, search, sort and tab live in its query string, through one helper** (`syncRouteQuery(path, apply, serialize, onSync?)` in `lib/url-state.svelte.ts`, called at init; #134).
  `apply` sets the page from the query its route is rendered for (`activeRoute`, since Routify mounts the route before `window.location` catches up) and runs again on Back/Forward and on a link to the same path; the page's own `replaceState` coming back round is skipped, or it would revert a keystroke typed since.
  `serialize` is the write-back, and it writes only once the address bar shows the route `apply` last read: on a navigation into the page, from one title to another (`path` may be a pattern, `/^\/movies\/\d+$/`) or by a link to the same page, the outgoing URL lingers.
  A write then cancels the navigation, or on the same path turns the link's history entry into a replace of the one before it, and Back loses the view the link left.
  The write the page owes runs as soon as the route has landed (Routify sets the active route first and writes history from a timer after it; the helper's `landed` flips behind that timer), so a page reached by a link still rewrites a query it spells another way — a default, a remembered sort — in the link's own history entry, and `onSync` gets the arrival's query.
  The history state passed is `null` on purpose — Routify patches `history.replaceState` and ignores a call whose data carries a `routify` key, so a copy of `history.state` would silently stop the address bar following the page.
  Values are read through `oneOf`/`listOf` against what the page offers (a stale or hand-edited URL falls back to the default) and written through `setParam`, which leaves a default out, so an untouched page is its bare path.
  **One vocabulary**: `q` search; `status` the status facet, a comma list where the chips multi-select (activity, torrents, transcoding); `monitored`; `kind` a family of media (books' shelves, requests, quality profiles, the calendar) — series `type` is another axis, standard/anime/daily; `sort` + `order`, the order left out when it is the sort's own starting direction (music and books: names A→Z, `recent` newest first; users: `created` newest first), except transcoding, whose chips each pin a direction and so carry `sort` alone; `view` a layout or sub-view; `tab` a detail page's tab; `events` the History tab's chip, written only on that tab.
  Paging is never in the URL.
  A renamed parameter is still read under its old name and rewritten on the first write (`param(p, "kind", "media")`; music `sort=name` → `title`, books `sort=added` → `recent`).
  The four library lists remember the last sort picked (`streamline:{movies,series,music,books}:sort`, `<key>-<order>`) for a URL naming none.
  Quirks: `/activity` reads `view` before `status`, since the chips are the view's own; `/requests` has one `tab` for both bands, written as the one on screen against that band's own default (Pending from lg, All below); `/calendar` writes `month=YYYY-MM` only off the current month, by `replaceState`, so swipes do not fill history; series detail writes `season` on the episodes tab when it is not the default (the latest numbered season), and `season=none` when the phone accordion has every season collapsed, so Back from another page shows the seasons as they were left, and `episode` only while the episode sheet it opened is open, and an `episode` naming no season, or one the show lacks, selects the season holding it, while a Back to an entry naming no episode closes the sheet; the artist page writes `release` only with the discography open, since `release` alone opens the discography.
- **`#main` (`AppShell.svelte`) is `relative`, and must stay positioned.**
  It is the app's one scroller (the shell is `100dvh` less `--keyboard-inset` tall, `overflow-hidden`), and a scroller clips an absolute descendant only when it, or something between them, is that descendant's containing block.
  Unpositioned, every `sr-only` label with no positioned ancestor resolved against `<body>`, escaped the clip and stretched the document: the book detail page's editions table (one `LangChip` label per row) grew it to ~3600px and the browser drew a second scrollbar beside `#main`'s.
- **`text-fg-subtle` is the lowest grey text takes, and only on a flat surface; `text-fg-faint` is never text.**
  Faint is for icons, separator glyphs and `disabled:` states (`design-system/MASTER.md`, Text).
  Subtle clears 4.5:1 on `bg-bg-deep` through `bg-bg-hover` (4.54:1 at worst) but not on a translucent overlay over `bg-bg-card` or lighter: 4.45:1 on `bg-surface`/`bg-white/[0.04]` over `bg-bg-card`, 4.19:1 on 6%.
  Text on such an overlay, or over an image, is `text-fg-muted` (the count pill of an active tab in `routes/requests/index.svelte`, the type pill over the series hero).
  Never dim text with `opacity-*` to make it quieter: step down by weight or one grey (`DotGrid`'s out-of-month days are `font-normal text-fg-subtle`).
  Where a whole container has to recede, 60% is the floor and anything `text-fg-subtle` inside it moves up to `text-fg-muted` (`MonthGrid`'s out-of-month cells).
  When two colour utilities could land on one element, merge them with `twMerge()` so one wins by intent rather than by stylesheet order.
- **`INPUT_CLASS` (`lib/form.ts`) is the one class for a raw settings `<input>`**, after six byte-identical copies; `TextField` carries its own, with the error border.
  A read-only field keeps its colours — it still has to be readable and selectable — but drops the I-beam and the focus ring, both of which invite an edit that cannot land.
- **The counts endpoints are faceted, and each facet reads its own `*_total`.**
  `/movies/counts` and `/series/counts` take the list's own filter params, and every tally arrives counted with the *other* facets applied and its own left out.
  Sharing one `total` across the status, type and monitoring "all" rows is wrong the moment two facets are filtered — and counting a facet against its own selection is worse: it zeroes every row but the chosen one, so the dropdown can never be changed back.
  `total` stays the unfiltered library, which is what the page's count line and the empty state want (`libraryTotal` on Series, `counts.total` on Movies, never an `all` row).
- **`series_status` is two values, not three — `upcoming` is gone end to end.**
  The tab read `0` forever while staying clickable, which is indistinguishable from a filter that does not work, and it was reported as one in the same breath as `importing`, which genuinely was.
  `continuing` already answers "is this show still on", and TVDB only reports `Upcoming` before a premiere — a state a library of shows someone chose to follow never holds.
  Removed from the ent enum, `TVShowFacets`, `tvshow.Counts`, the `TVShowCounts` response and its `required` list, the `series_status` response enum, `SeriesStatus`/`TVShowCounts` in `types.ts`, and the toolbar.
  `normalizeStatus` folds `Upcoming`/`Planned`/`In Production` into `continuing` through its catch-all.
  **This is a breaking API change**: a required response field and an enum member both disappeared.
- **A kebab dispatcher is a `switch` with a `never` default.**
  The menu component owns both the item list and the action union, so an if-chain that misses a member renders a menu entry that silently does nothing — which is exactly how the series detail page shipped "Change quality profile…" with no handler while the card menu had one.
  `routes/series/[id].svelte` and `SeriesActionsMenu` both switch exhaustively; adding a `SeriesAction` is a compile error in every consumer.
- **Every detail page — movie, series, artist, book, book series — has a History tab** (`components/shared/DetailHistory.svelte`, one owner prop each: `movieId`, `seriesId`, `artistId`, `bookId`, `bookSeriesId`), and its rows lean on `eventSubject().detail` since the title is the page itself: the album on an artist page, *Vol. n · Ebook* on a series.
  Consecutive rows that would read the same (type, qualifier, release) fold into one expandable row counting them, a chip strip (all, downloads, library, searches; `KIND_OF` files every event type under one) refetches with that chip's types (`type=` repeated) and lives in the page's query string as `events`, and older pages (200 rows each) load as the list's end scrolls into view, as on Activity: a wanted title searched every few hours otherwise fills a page with searches alone.
  The observer is re-armed after each page, since folded runs can keep the end on screen, and after two pages that only lengthened the last run the next waits for *Show older events*, which reads on until another event shows up (ten pages at most); the last run reads "N+ times so far" while it may go on.
  A failed page keeps the list and offers Retry below it, and the query does not refetch on window focus, since a refetch replays every loaded page.
  The book page's two tabs are this and Overview, which holds the rest of the page.
- **Detail-page tabs are swipeable on phones and tablets** (`lib/swipe-tabs.ts`, the `swipeTabs` action on the region under the tab bar, which is `min-h-[60dvh]` so a short tab still has somewhere to swipe).
  Touch only, below `lg`, judged on `touchend` from passive listeners so a vertical scroll is never held; a flick must be ≥60px, mostly horizontal and under 700ms, and is ignored when it starts on a horizontal scroller, a form field, `[data-no-swipe]`, or within 24px of either screen edge (the OS back gesture).
  While mounted at a touch width it sets `overscroll-behavior-x: none` on the **root element** — Chromium otherwise reads the rightward flick as its own back navigation and leaves the page; the same value on `#main` does not stop it.
  A new tabbed page passes its tab keys and its tab track (`track`, to scroll the landed tab into view) to the action, and gives the track `overflow-x-auto` so the bar can hold more tabs than the screen is wide.
- **The calendar's months swipe on a touch screen** (`lib/calendar-swipe.ts`, the `monthSwipe` action on the whole page; off in the "upcoming" view).
  It is built on pointer events, so the region carries `touch-action: pan-y pinch-zoom`, set by the action: without it the browser takes a sideways drag as a pan of its own and answers `pointercancel`, never `pointerup`, and Chromium goes back a page on a rightward one.
  It stays set while the swipe is off, and the region is at least a screen tall below `lg`, so a flick under a quiet month's last row is caught too.
  Synthetic `PointerEvent`s skip all of that and pass without it: test a gesture with CDP `Input.dispatchTouchEvent`.
- **A series' monitoring presets sit behind the hero bookmark's chevron** (`components/shared/MonitorSplitButton.svelte`: `MonitorToggle` + a welded chevron opening a `DropdownMenu` of `role="menu"` actions).
  A preset is a one-shot bulk write the backend never stores, so it is a menu of actions, not a `Select` showing a value nothing persisted; on a phone the labelled select also took a line of its own under a row that already carried the bookmark.
  Being a menu, it keeps the menu-button contract: focus moves to the first item on open, the arrows, Home and End walk the items, Tab leaves back onto the chevron — the menu is portalled to the end of `<body>`, so without that Tab from the chevron skipped it.
  The menu is anchored on the pair (a `div`), so it passes the chevron as `DropdownMenu`'s `returnFocus`, which is where Escape sends focus instead of the anchor; the chevron's tone is `MonitorToggle`'s exported `boxTone`, so the two halves cannot drift.
  **Picking a preset on an unmonitored show switches the show on first** (`PATCH {monitored: true}`, then `{preset}`): the show flag gates every search, and one PATCH carrying both applies the preset before the monitor cascade, which then overwrites it.
  The chevron is 44px wide below `lg` (the touch floor) and is never `disabled` while saving, only `aria-disabled`, since `pick()` hands focus back to it as the write starts.
- **The movie and series heroes' action row is one line from `md`, in one order: bookmark, Play on, Auto search, Manual search, menu.**
  The row's wrapper is an `@container`, and each label leaves where the French row would no longer fit: Manual search below 720px of row, `PlayOnMenu`'s default trigger below 560px (it reads that container, so outside one it stays an icon), and under 480px the gaps tighten, the automatic search drops its count and its running label shortens.
  The book page's second line (both searches, Upload, menu) follows the same rule at 640px, the artist page's at 740px, where the icons are the secondary buttons (Manual search, Tags, Upload).
  `e2e/web/detail_actions_test.go` measures the movie, series and book pages in both languages, and the series row while its search runs.
- **The episode table (`components/series/EpisodeTable.svelte`) never scrolls sideways: its columns follow its own pane.**
  From `md` the seasons sit beside it, so a 768px screen leaves it 390px and a 1280px one 674px.
  The size and the absolute number come in at 800px of pane, the air date at 640px, and under 480px the status sits below the title.
  The three actions stay at every width; the detail modal carries what a narrow pane leaves out.
- **Both searches of a title are drawn by `components/shared/SearchButtons.svelte` and nowhere else**: the automatic one (`Radar`, filled, grabs on its own), then the manual one (`Search`, outlined, opens the releases).
  `Radar` never opens a list and `Search` never grabs, kebabs included.
  The automatic one renders only while something is missing (`onAuto` set) or while it runs, because the server does nothing for an album, a book or an artist with nothing wanted.
  A season, an episode, a track and a volume have only the manual one (the show's pass covers every season), a book series only the automatic one (no endpoint lists a series' releases).
  From `md`, a season's row stays on one line: its actions are icons with their accessible name until the row (a `@container`) holds every label in French (`SEASON_LABELS` in `routes/series/[id].svelte`).
  On a phone the pair sits in `PhoneActionBar.svelte`, whose main button is the automatic search, then Play on where there is one.
- **What an automatic search came to is read from history** (`lib/auto-search.svelte.ts`): its endpoint answers `202` before anything is searched, so the page notes the owner's newest event id, posts, then polls `GET /activity?<owner>&type=searched&type=grabbed` every 2 s for events past that id (never by time: the clocks differ) until the pass has left as many `searched` events as it should (`queued` for books, the wanted releases for an artist, one otherwise).
  A grab is a toast; anything else is a line, `SearchOutcome.svelte`, under the buttons and above the phone's bar.
  Two minutes without an event reads "no answer yet", never "nothing found": some passes leave none (music with no download client enabled).
  `failed` names the indexers only where nothing else can fail a search: an album's or a book's `search_failed` can also be a missing quality profile.
  State is keyed per title, album and format.
- **Never gate a file action on `have_episodes`.**
  The rollup excludes specials by design (see `media-lifecycle.md`), so a specials-only show reports 0 and the series detail page greyed out Rename and Delete-all-files over an episode set that was not empty.
  Gate on the set the action will actually operate on — `seriesFileEpisodes`, which spans every season.
- Bundling: the Paraglide compile (`web/app/lib/paraglide/`, generated), `pnpm exec routify build`, then `pnpm exec vite build --config web/app/vite.config.mjs` (Vite + `@sveltejs/vite-plugin-svelte`) → `web/static/dist/`.
  Scalar API-docs bundle is separate and still esbuild's: `web/static/js/docs.js` → `docs.min.js` + `docs.min.css`.
  `task build:js` emits both.
  - **The SPA is split by route, and each page's translations travel with the page** (#318).
    Routify writes every route as a lazy `import()`; Vite turns each into a chunk, and since Paraglide compiles one module per message, a chunk holds only the messages its page calls.
    This is the reason for Vite: esbuild files every message in one shared chunk each page loads whole, 480 KB of the 1.1 MB a first load cost with esbuild's own splitting, against 660 KB with Vite.
    No Paraglide bundler plugin is involved; the CLI compile is the only one, and it also writes the types `svelte-check` reads.
  - **`dist/` holds `spa.min.js`, `spa.min.css`, `chunks/` and `workers/`.**
    The entry and the stylesheet keep fixed names, the ones `web/app/index.html` links; every chunk is named after its content (`chunks/[name]-[hash].js`).
    `emptyOutDir` clears the folder on each build, because it is embedded whole and a stale chunk would ship in the binary.
  - **An album upload asks its questions before it is sent** (`components/music/AlbumUploadReview.svelte`, over `reviewAlbum` in `lib/upload-review.ts`, pure).
    A file the import would doubt gets a card with the track to put it on, starting from the preview's `suggested_track_id`, or is left out; everything recognised is one line, folded; files tagged alike as another album are one notice, since one answer covers them.
    The sheet then sends only the files that have a track, with `track_assignments`, so the import holds nothing for a reason the person has settled.
    Without tags (`namesOnly`) or tracks (`tracks_pending`) there is nothing to ask on: every file goes, and the import matches them.
  - **The upload sheet reads tags with the server's own TagLib, in a worker under a policy of its own** (`lib/audio-tags.ts`, `lib/taglib.worker.ts`).
    `lib/taglib.wasm` is a committed copy of the module `go.senan.xyz/taglib` embeds (`task generate:taglib` after a bump, which `renovate-pins.yaml` runs on renovate's branches; a spec of `audiotags` fails while the two differ, and one of `e2e/web` when the browser cannot read tags with the new one, where the sheet would only fall back to the names), and the page posts the raw values, which the server reads through `audiotags.FromTags` as it does the import's.
    The app's `script-src 'self'` refuses to compile WebAssembly, and CSP can lift that for a whole context only, never for one module: so the page keeps its policy, and `staticFiles` answers `dist/workers/` with `default-src 'none'; script-src 'wasm-unsafe-eval'` (`workerCSP`), under which a worker can neither fetch nor import.
    It is therefore built as one file (`worker.format: "iife"`), and the page fetches the module and hands it over with the files.
    Where the worker fails, the preview goes by the names and says so.
  - **`web/embed.go` embeds it with `all:static/dist`.**
    A plain directory pattern leaves out the files named with a leading `_` or `.`, and a chunk is named after its source: `routes/_module.svelte` gives `_module-<hash>.js`, the root layout, without which no page renders.
    A spec compares the folder on disk with what is embedded.
  - **The entry is linked by its bare URL, never `?v=`** (`spaEntry` in `internal/server/web/static.go`).
    A chunk that imports from the entry asks for `/static/dist/spa.min.js`, and to a browser another URL is another module: with the entry versioned, the page ran two Svelte runtimes and every component threw `effect_orphan`.
    The entry is a few bytes that load the first chunk, served `no-cache` and revalidated by ETag; the chunks are `immutable` by their name alone, the stylesheets by `?v=`.
  - **Shared chunks below 8 KB are copied into the chunks that use them** (`codeSplitting.experimentalInlineCommonChunks`).
    A message two pages share would otherwise be a file of its own: `/login` took 165 requests, and takes 30 with the copy, for the same bytes gzipped.
    The option is experimental in Rolldown; a release that renames it fails the build, and `codeSplitting.groups` is the fallback.
  - **What the shell opens on demand is fetched on demand** (`components/shared/Lazy.svelte`).
    `AppShell` is on every page, so a component it imports directly is downloaded before anything renders: the four add flows (`AddMovieModal`, `AddSeriesModal`, `AddMusicBookModal`, the two lookup screens) go through `<Lazy when={open} load={() => import(…)} props={…} />`, which fetches the component the first time `when` is true and keeps it mounted.
    It took 160 KB off every first load.
    `CommandPalette` stays a direct import: it owns the Ctrl/⌘+K listener, so it has to be there before the shortcut is pressed, and it weighs 11 KB gzipped.
    `AppShell` itself stays a direct import of `routes/_module.svelte`, bare routes included: loading it lazily would save `/login` its weight and cost every other page a round trip before its first paint.
  - **Text assets are gzipped by the server** (`staticFiles`): `.js`, `.css`, `.json` and `.svg`, compressed on their first request and kept in memory, with their own ETag (`"<hash>-gzip"`) and `Vary: Accept-Encoding`.
    Fonts and images are compressed formats and go out as they are.
- **The shells link their stylesheets and scripts by content, and every other `/static` file revalidates** (`internal/server/web/static.go`).
  At startup each embedded file is hashed; `index.html` and `api_docs.html` are served with `?v=<hash>` on the `/static/{css,dist,js}/` links they hold, and that URL is `immutable` for a year.
  Any other `/static` request (no `v`, an earlier release's `v`, fonts, icons) is `no-cache` with the hash as `ETag`, so a release reaches the browser on its next load and an unchanged file costs a 304.
  The font preloads stay unversioned because the CSS loads the fonts by their bare URL: a versioned preload would fetch each one twice.
  The shells themselves are `no-store`.
- **The SPA is installable via `web/static/manifest.json`, and that is the whole PWA.**
  It is `.json` rather than `.webmanifest` because Go's built-in MIME table has no entry for the latter and the distroless image has no `/etc/mime.types` to fall back on; browsers accept any JSON media type.
  There is deliberately no service worker (offline was declined; Chrome no longer requires one to install), no install nudge, no push and no share target.
  Every icon a launcher masks is full-bleed and opaque (`icon-maskable-512.png`, and `apple-touch-icon.png`, since iOS fills transparency with black before its own mask); `icon-monochrome-512.png` is for themed icons.
  Every icon in `web/static/images` is generated by `task generate:icons` from `web/icons/logo.svg` and committed, never edited by hand; how the logo is drawn on each: `design-system/MASTER.md` §8.
  `web/embed.go` lists directories one by one, so the manifest needed its own `//go:embed` line — the spec in `spa_test.go` is what catches that line going missing.
  Installed on iOS the status bar is `black-translucent` (`index.html`, beside `viewport-fit=cover`), so the page runs under it in both light and dark mode instead of sitting below a white band, and every top-anchored layer pads `env(safe-area-inset-top)`: `TopBar`, `FullScreenPanel`, the phone search page (`routes/search.svelte`), the full-screen lookup screens and form shell, the sidebars, the side drawer and the global progress bar.
  The top bar is exactly `--top-bar-height` tall (`4rem` plus the inset, `input.css`), and everything sticking below it — the library toolbars, the detail tabs, the stats range bar, the music letter headers — offsets by that token, never by `top-16`, or it would slide under the bar by the inset.
  Outside standalone the inset is 0 and nothing moves.
  At the bottom, `#main` (`AppShell`) pads `5rem + env(safe-area-inset-bottom)` below `md` to clear the fixed `BottomNav`, which grows by that inset, so a page wrapper adds only its own gap (`pb-10` on `/stats` and the settings shell) and never has to account for the nav.
- **The page ends at the on-screen keyboard, and nothing fixed rides above it.**
  `index.html`'s viewport carries `interactive-widget=resizes-content`, so Chrome and Firefox on Android shrink the layout viewport to the room left above the keyboard: `h-dvh`, every `fixed inset-0` layer (the search page included) and every scroller end where the keyboard starts, and the end of a list can be scrolled into view while typing.
  Without it the keyboard covered the bottom of the screen.
  Safari ignores the key and keeps the layout viewport under the keyboard, so while the keyboard is up `lib/keyboard.svelte.ts` sets `--keyboard-inset` on the root to the part of it the keyboard covers (`innerHeight` minus the visual viewport's bottom, followed on its scroll), and `AppShell`, the search page and the phone lookup screens (`MediaLookupScreen`, `MusicBookLookupScreen`) stop above it; it is counted in layout px against the layout viewport's `clientHeight`, so iOS zooming in on a small field does not skew it, and where the layout viewport shrinks it is 0.
  Untested on an iPhone.
  The fixed bottom layers would then sit on the keyboard, so `BottomNav`, the add pills (`AddButton` and the torrents page's own) and the bulk bars (`BulkTouchBar`, `BulkActionBar`) hide while it is up and `#main` drops its clearance for them; they read `keyboardUp()` (`lib/keyboard.svelte.ts`).
  No browser reports the keyboard: `keyboardWatch` (`lib/keyboard.ts`) reads it as up once a text field has focus and the visual viewport (times its scale, so a pinch is not a keyboard) stands at least 120px shorter than the page's height without it, and keeps it up until the page grows back, so a tap on a button or on nothing never puts the nav above a keyboard on its way down; focus out of every field for a second with the page not grown back says the shrink was no keyboard (a split screen made while typing).
  That height is kept per width (a rotation finds its own) and only a resize moves it: a shrink with no field focused is the page's own, a growth is the keyboard closing; a width first met with the keyboard up keeps it up through focus moving between fields, until the page grows there or focus has been out of every field for a second.
  A read-only field, or one with `inputmode="none"`, raises no keyboard and does not count as typing.
  Only a touch screen counts, a `(pointer: coarse)` primary pointer as the player reads it, so a mouse-driven window made shorter is just that; the size is read either way.
  `e2e/web/keyboard_test.go` drives it in Chrome.
  A `DropdownMenu` whose anchor the page's shrinking leaves off screen stays open while focus is inside it and brings the anchor back above the keyboard (a scroll still closes it, and so does an anchor no scroller can bring back), or a searchable `Select` low on a phone would close on the keyboard its own field raised.
  The player (`streamline-player`) runs the same `keyboardWatch` in `src/lib/platform/keyboard.ts`, where its form factor also reads the height without the keyboard; a change to one goes to the other.
- **Players & readers (Account) and the Hardcover key.**
  `AppAccessCard` draws one card per entry of `GET /account/extensions` (a running extension's `credential` card, e.g. OPDS) against `/account/extensions/{name}/credential`, which answers the `AppAccess` shape; the secret is in the POST response only and `withoutSecret` (`lib/app-access.ts`) keeps it out of the query cache.
  With no such extension running the section holds Send to Kindle alone.
  The address row is `location.origin` plus the card's `mount` and the username is the account email, or none when the card says `none`, never a URL carrying the secret.
  **Settings → Extensions** (`routes/settings/extensions.svelte`, `components/settings/extensions/`, `lib/extensions.ts`) lists the entries, adds one in two steps (`POST /extensions/inspect`, then the permissions to accept), approves and deletes; on a read-only instance every flow ends on the YAML entry to paste.
  A book call that cannot reach Hardcover answers `503` with `code: hardcover_not_configured` or `hardcover_key_rejected`; `hardcoverIssue` (`lib/music-books-lookup.ts`) reads it, `ProviderKeyNotice` renders it and links to `/settings/metadata#hardcover` (the `streamline:focus-field` session key carries the focus across a client-side navigation), and a failed book scan reads `ImportScan.failure_code` for the same link.
  Music and book import scans adopt in place only, so `NewImportForm` offers no rename or transfer mode for them.
- **Extension permissions and per-user settings.**
  `ExtensionPermissions` lists what a module asks for in the item, the add flow's review and the approve dialog: addresses, library data grouped by `bundle` behind a native `<details>` (`users` and `user_logins` stand alone), folders, services.
  A view's line is a Paraglide message picked by view name (`viewLabel` in `lib/extensions.ts`): the API's `description` is English only, so it is shown only for a view this build has no message for, and a bundled view with no line of its own reads as its bundle; a new standalone view in `db.ExtensionViews()` needs its `extensions_view_<name>` message.
  **`ffmpeg` is never a service line**: `hasFullAccess` turns it into the "Full access" warning block at the top, the item's summary leads with it in the failed colour (and `permissionSummary` leaves it out of the services count), and the confirm button becomes the danger one ("Approve full access"; "Grant full access" in the add flow through `ConfigFormShell`'s `submitTone`).
  On a user's page `UserExtensionCard` draws each entry of `GET /users/{uid}/extensions` (a running extension's `settings` card): labels verbatim from the extension, save-per-control with the full `values` on every PUT, a refused save shows the extension's own 422 message and re-creates the controls from the stored values, and the section is absent when the list is empty.
- **Default profiles are one control for every tab.**
  `ProfileDefaultControl` + `lib/profile-defaults.ts`: music has one default (`POST .../default`), video sends `?media=movie|series`, books `?kind=novel|bd|comic|manga`; a profile reports the kinds it holds in `default_for`, and the "Default · kinds" badge replaces the per-kind buttons.
- TailwindCSS v4 (`@tailwindcss/cli`): `web/static/css/input.css` → `style.css` (`task build:css`).
  It names no `@source`, so Tailwind's own detection finds the classes, the ones in `web/app/lib/*.ts` included; the task reruns when `input.css` or any `.svelte` or `.ts` file under `web/app/` changes (generated `.routify/` excluded).
- Frontend deps via pnpm (`package.json` is a manifest only, no scripts).
  Biome (`biome.json`) lints the SPA and `web/static/js` + `web/static/css`, but **formats only the static files** (tabs width 2, double quotes, semicolons).
  It reads Svelte markup through `html.experimentalFullSupportEnabled`; without it every name used only in the template is reported unused.
  Its formatter stays off for `web/app/**`: it puts line breaks inside inline markup, and Svelte renders them as text (a trailing space after a poster's year, between a track title and its badge).
  Biome does not read `{#if}`/`{#each}` contents when it looks for a label's text, nor know which components render a control (`noLabelWithoutControl`'s `inputComponents` lists the ones that do); a `<!-- biome-ignore rule: reason -->` must sit directly above the element, with the flagged attribute on the element's first line.
  A `role="group"` element is a `<fieldset>` with `min-w-0` — the browser's `min-inline-size: min-content` on a fieldset, which Tailwind does not reset, keeps a scrolling chip row from shrinking.
- Distribution: single binary (frontend `//go:embed`-ed), OCI images, Helm charts.
- **A PR that changes anything visible carries screenshots or a video** (`.github/pull_request_template.md`, CONTRIBUTING → Commits and PRs): before and after at desktop (~1440, full sidebar from `lg`), tablet (~820, the `SidebarRail` and swipeable tabs from `md` to `lg`) and phone (~390, `BottomNav`, sheets and `/search` below `md`) width, plus a video for anything that moves.
  Take them from a throwaway instance with the `verify` skill (`go run ./.claude/skills/verify/shot … -width 820`, then `-width 390`), never from a real library.

