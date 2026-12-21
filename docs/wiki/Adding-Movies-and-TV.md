# Adding Movies and TV

How a title gets from "I'd like to watch that" to a file on disk. Artists, albums, books and series of books follow the same pattern with a few differences of their own, covered on [Music and Books](Music-and-Books).

| | |
| --- | --- |
| [![Movies](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/movies.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/movies.png) | [![Series](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/series.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/series.png) |
| **Movies** — poster grid with per-title status | **Series** — monitored and missing counts |

- [Adding a movie](#adding-a-movie)
- [Adding a TV show](#adding-a-tv-show)
- [What the statuses mean](#what-the-statuses-mean)
- [How automatic grabbing works](#how-automatic-grabbing-works)
- [Searching manually](#searching-manually)
- [Browsing by cast member](#browsing-by-cast-member)
- [Monitoring and unmonitoring](#monitoring-and-unmonitoring)
- [Fixing a wrong match](#fixing-a-wrong-match)
- [Renaming and deleting](#renaming-and-deleting)

---

## Adding a movie

Click the **+** button (it floats above the bottom bar on a phone) → **Movie**. Type a title. Results come from TMDB.

You can also start from search: the search bar at the top of the page (<kbd>Ctrl</kbd>/<kbd>⌘</kbd>+<kbd>K</kbd>), or the search icon on a phone. Whatever in your library matches is listed first. Once you have typed two characters, a **Not in your library? Add** strip stays pinned below the results (above them on a phone or tablet) with a button per kind: **Movie** and **Series** (and **Artist** and **Book**) open the add screen already searching what you typed. The strip is there whether or not your library matched, however long the list; it steps aside only while what you type is the start of an "Add movie…"-style action, which is then the answer. Nothing is looked up outside your library until you pick one.

Pick the right one — check the year, posters help — and choose a **Quality profile**: leave it on the default unless this particular film deserves different treatment.

Confirm, and the film lands in your library as **Wanted** and monitored, which means Streamline actively hunts for it; switch that off with the bookmark on its page. Streamline searches on a schedule, not on the spot, so nothing happens instantly.

> [!TIP]
> Impatient? Open the film and click **Auto search** to search right away instead of waiting for the next scheduled pass. See [Two searches](#two-searches).

---

## Adding a TV show

Same **+** button → **Series**. Results come from TVDB.

Shows have one extra decision, and it's the one worth reading carefully — **which episodes to monitor**:

| Option | Monitors |
| --- | --- |
| **All episodes** | Everything, past and future |
| **Missing episodes** | Only what you don't already have a file for |
| **Existing episodes** | Only episodes you already have — useful for upgrades, not acquisition |
| **Future episodes** | Nothing aired yet; only what airs from now on |
| **Pilot only** | Season 1 Episode 1, to try a show before committing |
| **None** | Nothing |

> [!NOTE]
> Specials (season 0) are left unmonitored unless Settings → Series (`library.monitor_specials`) says otherwise, whichever way a show arrives: **All episodes**, **Future** and **Missing** monitor a special only when that setting is on, and so do an approved request, an import and a season 0 discovered by a later refresh. Most people don't want them, and they're the most poorly-named releases on any tracker. **Existing** keeps the specials you already have a file for, and you can always switch season 0 or a single special on from the show's page.

Changing that setting doesn't retroactively touch shows already in your library — there's an explicit **Apply to existing series** action for that. It leaves alone any special season or episode you monitored or unmonitored by hand; switching a show's monitoring off and on, or picking a monitoring preset for it, starts that show over.

Once added, the show page shows every season and episode, what's on disk, what's missing, and what's still to air:

[![Series episodes](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/series-episodes.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/series-episodes.png)

---

## What the statuses mean

**Movies** carry one of five:

| Status | Meaning |
| --- | --- |
| **Wanted** | Monitored, no file yet, being searched for |
| **Downloading** | A release was grabbed and is in your download client |
| **Importing** | The download finished; the file is being verified and moved into your library |
| **Available** | Imported and sitting in your library |
| **Failed** | Its import failed, or its held download was deleted — see below |

A film or episode with no file that isn't monitored reads **Missing**, since nothing is looking for it.

**Episodes** use the same states except **Failed**, and add **Paused** (the download is paused in its client) and **Unaired** (no air date yet, or one still ahead).

A series card in the library shows the same states, read from its episodes: **Downloading** while any episode has a grab in flight, then **Importing**. Instead of the usual `have/total eps`, the card names what is landing — `S03E04` for a single episode, `S03 pack` for a season, `Full series` for a complete pack — and shows a progress bar underneath. An import has no percentage to report, so its bar runs indeterminate.

Both library toolbars filter on **Status** and **Monitoring** independently — "wanted *and* unmonitored" is one view, not two. The series Status menu adds Missing, Downloading and Importing alongside Continuing/Ended; those three are read off the show's episodes rather than being series statuses of their own. A series is **Continuing** whenever it is still running — including one announced but not yet premiered — or **Ended**.

Every view you set up is in the page's address, so you can bookmark it, send it to someone or reload it and get the same view back: the filters, the search, the sort and its direction, grid or list, and on a title's page the tab you are on. The same goes for Queue & History, Torrents, Transcoding, Requests, the users list and the calendar (its month too). Back and Forward step through those views. A page you open with nothing in its address uses your last sort on the four library pages (Movies, Series, Music, Books) and the defaults everywhere else. Links from older versions keep working: they open the view they named.

Cards and detail pages name a **release day** rather than a year once one is known (`2 Feb 2024`) — a film's theatrical release, a show's first air date. An existing library fills these in gradually: the value arrives with the next metadata refresh of each title, and until then the year is shown as before.

A film goes **Failed** when its import fails `library.import_max_attempts` (default 3) times, at once when trying again cannot help (no video in the download, several, only a sample, a file already at the destination, a film that already has a file), or when you delete a held download without searching for another. Nothing searches for it on its own after that: retry the import from **History**, or open the film and pick **Search for releases** in its actions menu.

A grab that fails leaves the title Wanted and counts a strike. After `library.max_grab_failures` (default 3) strikes in a row the scheduled missing search passes it over. This is a circuit breaker, not a permanent verdict — it stops Streamline hammering a tracker for something that isn't working. **Search for releases** ignores it, and a successful grab clears the count. A problem that is not the release's doesn't count toward it: an indexer or download client that is unreachable, a client that refuses its credentials or is full, a full download disk, a torrent the client already holds. That says nothing about the release, so it is retried on the next pass instead of spending a strike.

Separately, when a search finds *nothing acceptable*, that title goes quiet for `library.no_match_cooldown` (default 6 hours) before being searched again. That's why a just-added obscure film may sit at Wanted for a while without visible activity.

The detail page is where all of this comes together — cast, artwork, and once a file's in place, its ffprobe media info:

[![Movie detail](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/movie-detail.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/movie-detail.png)

---

## How automatic grabbing works

Two independent jobs hunt for things, and it helps to know which one is doing what.

**RSS sync** (every 15 minutes by default) reads the newest releases from your indexers and checks whether any match something you want. This is what catches new releases quickly — usually within minutes of them being posted. A Prowlarr indexer has no feed, so this job skips it: releases from trackers that are only behind Prowlarr wait for the missing search. A Torznab or built-in indexer is read.

For TV, a release is matched to a show by name: its title, its original title or one of its alternative and translated titles. Case, punctuation and accents don't matter (`Shogun.2024.S01E01` matches *Shōgun*), nor do letters like *œ*, *æ* or *ß*, read as the *oe*, *ae* or *ss* a release types (`Le.Coeur.a.ses.raisons` matches *Le Cœur a ses raisons*), and titles in other scripts match releases written in that script. A show's own title always beats another show's alternative title, and a year after a title is ignored (*Foundation (2021)* matches `Foundation.2021.S01E01`). When two shows of your library share a name, a release goes to the one whose year it states (`Doctor.Who.2005.S01E01` to *Doctor Who (2005)*); one that states no year, or a year neither has, matches neither — those releases are left to the missing search, which looks for each show on its own.

**Missing search** (every 12 hours) takes the opposite approach: it walks through everything still marked Wanted and actively searches for it. This is what eventually finds older titles that will never appear in an RSS feed.

Neither takes a release its indexer reports with zero seeders, for movies, TV, music and books alike: it would sit in the download client until it stalls. It is only skipped, so a later run takes it once someone seeds it, and a release from an indexer that gives no seeder count is not affected. A manual search still lists such a release (hover its seeder count for the note) and lets you grab it.

Both exist separately for movies and TV (`movie_rss_sync`, `tv_rss_sync`, `movie_missing_search`, `tv_missing_search`) and all four can be retimed, paused or run on demand from **Settings → Schedules**.

```mermaid
flowchart LR
  A[RSS sync] --> C{Passes quality bar?}
  B[Missing search] --> C
  C -->|no| D[Skipped]
  C -->|yes| E[Grab to download client]
  E --> F[Download monitor]
  F --> G[Import + rename]
  G --> H[Media server refresh]
```

When a release passes the quality bar, Streamline sends it to the highest-priority enabled download client (in qBittorrent under the `streamline` category, in Transmission with that label). When it finishes, the download monitor notices (at once with the built-in engine, within 30 seconds with another client), and the importer hardlinks it into your library under the naming template, then nudges your media server to rescan.

So the expected latency for a brand-new release is *minutes*, and for something obscure and old it can be *hours* — that's not a fault, it's the missing-search interval.

---

## Two searches

Every title's page has the same two buttons, side by side on a computer and in the bar at the bottom of the screen on a phone:

- **Auto search** searches the indexers, picks the best release the quality profile accepts and downloads it, without asking. It is there only while something is missing, with the number of missing episodes, releases or volumes where a page can miss several.
- **Manual search…** opens the list of releases and lets you pick one. It is always there.

An automatic search says how it ended. A grab shows a message with the release's name. Otherwise a line beside the buttons says that no release was suitable, that no indexer answered, or that the download was refused, with a link to the list or a button to try again. When no answer came after two minutes the line says so, and the result will be in the title's **History** tab.

A show's **Auto search** covers every season at once, so seasons and episodes only have a manual search. A book series has only the automatic one, and each missing volume carries its own manual search in the **Volumes** tab.

---

## Searching manually

Automation not finding it? Open the title and click **Manual search…** — this runs a live query against every enabled indexer and shows you what came back:

[![Manual search](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/manual-search.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/manual-search.png)

By default the results read in plain words: which language you will hear (**FR + OV**, **FR dub**, **OV + FR subs**, **OV** — read from the release name; hover or tap the chip for what it means), how sharp it is (**4K**, **Full HD**, **HD**, **SD**), **Private** or **Public**, then size, a likely download speed from the seeder count, age and release group. The best match for the title's quality profile with at least ten seeders is pinned on top as **Recommended**, and results the profile rejects are folded away under a count. The **Technical details** switch brings back the full table — release name, language, group, indexer, age, score, size, seeders — with sorting and the indexer and release-group filters; the choice is remembered per browser. Click **Select** to grab a release directly, bypassing the quality profile entirely. That's the escape hatch for the case where you want *this specific release* and don't care what the rules say.

Each release also says whether its indexer is a private or public tracker — the **Private** setting on the indexer, since trackers don't report it themselves — and whether you have grabbed that exact release before for this title (for TV, for any episode of the show), with when. "That exact release" means the same info hash when both the release and the earlier download have one, and otherwise the same release name. Earlier grabs that failed count too, which is the point: it stops you re-grabbing something that already went wrong.

When the title (or, for a season or whole-series search, any episode in that scope) already has a file on disk, **Select** asks first, showing what is there next to what you picked. Confirming grabs with replace on, so the import overwrites the existing file(s); cancelling grabs nothing. When a season or whole-series search also has aired episodes still missing, the question offers *Download missing episodes only* as well: the import then fills only the episodes without a file and leaves yours in place (a pack holding none of the missing episodes imports nothing). To know before choosing, *Files* on a season or whole-series result reads the release's torrent and lists which missing episodes it holds, with every file it contains; the same panel shows in the question. It reads episode numbers from the file names exactly as the import does, but it costs one request to the indexer, so it only runs when you ask. A magnet link has no file list of its own: the built-in client and Deluge fetch it from peers (up to 30 seconds), while with qBittorrent and Transmission it stays unknown until a download starts.

For TV you can search at three levels:

- **Whole series** — complete-series and multi-season packs only (`COMPLETE`, `INTEGRALE`, `S01-S05`)
- **A season** — season packs of that season only. Complete/multi-season packs are hidden here (grabbing one imports every season it contains), and so are single episodes
- **A single episode** — that episode only; packs belong to the scopes above

Each scope filters the indexer's results down to what it asked for. Indexers behind Prowlarr routinely ignore the season and episode parameters and answer with the whole series, so without this an episode search comes back full of other episodes.

When an episode search hides packs that *did* cover the episode, it says so above the results ("4 season or complete pack(s) covering this episode were hidden"). That line is how you tell "nothing exists for this episode" apart from "it only exists inside a pack" — switch scope to the season or the whole series to grab one. On trackers that publish a show only as season packs, an empty episode search plus that line is the correct and complete answer. A special (season 0) is counted only against a pack naming the specials season (`S00`, `S00-S12`, `S05+S00`, `INTEGRALE + S00`), never against a bare complete or integral pack: such a name rarely says whether it includes the specials, so Streamline assumes it holds the numbered seasons only. An integral that does ship a Specials folder is then not mentioned in a special's line; search the whole series to see it.

An episode search also drops releases whose name carries no season and no episode at all — a tracker that lists a torrent under the bare show title tells you nothing about what is in it. Anime releases using absolute numbering (`Show - 18`) and daily shows using a date (`Show 2011.09.25`) are kept for a regular season's episode, since those never spell `SxxExx`; a special's (season 0) search drops them, since a special has no absolute number and a date alone doesn't tell a special from an episode.

Specials (season 0) are usually released under their own title and no number at all (`Harbor.Watch.2005.The.Day.of.the.Storm.1080p.BluRay`). A special's search therefore also asks your indexers for the show's title followed by the special's, and keeps a release only when its name is the show's name (any of its known titles), optionally a year, then exactly the special's title, up to the resolution or source tag. Case, accents, punctuation, a leading article, `&` against `and` and `Part One` against `Part 1` do not matter; anything else after the title does, so a trailer, a soundtrack, `Part 10` or a longer title is not taken for it. A trailing `Special`, a year or a tag such as `Extended` may differ between the release and your library as long as no other special of the show could be meant: with `Christmas Special` and `Christmas Special 2012` both in the library, each release goes to the one it spells exactly, and a release for `2011` goes to neither. Two specials with the same title are never matched this way. A year in the release must be the year the special aired, exactly: with one `Christmas Special` in your library that aired in 2012, `Show.Christmas.Special.2016` is left alone, and so is `Show.2016.Christmas.Special` unless 2016 is the year the show itself started. A special with no air date is matched whatever year the release carries. A title that names nothing in particular (`Episode 3`, `Pilot`, `Extras`, a kind of special such as `Recap`, `Preview`, `Interview`, `Making Of` or `Behind the Scenes`, or fewer than four characters) is never searched or matched this way. One case a name cannot settle: when the show's title followed by the special's is also the name of another work (a show `Avatar` with a special titled `The Last Airbender`), a release of that other work with no number and no year in its name is taken for the special. A release numbered like the special you are searching (`S00E05`) but titled as another special of the show stays in the list for you to pick, and the automatic search leaves it alone, since trackers number specials their own way. The automatic missing search applies the same rules, so a monitored special is grabbed when no tracker numbers it. A special filed under a regular season (`Show.S05.Special.The.Title`, or `Show.S11E00.The.Title`) is found the same way and is not read as that season's pack; a pack that merely ships its specials stays a pack (`S01 + Special`, `S05.Specials`, `S01.Special.Edition`, `S01.Special.Features`).

The season and episode tabs both know the French spellings: `Saison 04` counts as a season token, and a `Complete` / `Complète` tag attached to a named season (`S05 Complete`, `Saison 04 Complète`) is read as that season's pack rather than as a whole-series pack.

From the **Episodes** tab, the season header has its own **Manual search…** button, which opens the release search already scoped to the season you are looking at.

---

## Browsing by cast member

Every name in a title's **Cast** tab is a link, the crew listed under the cast included. Click one and you get that person's page: every movie and series in *your* library they are credited on, each poster labelled with the character they play or the job they hold there. An episode's own guest stars and crew are under **Guests and crew** in its details sheet. Streamline reads them from TVDB once the episode has aired, during the series metadata refresh, so a show you just added has none at first.

Cast and crew also show up in search — the command palette (<kbd>Ctrl</kbd>/<kbd>⌘</kbd>+<kbd>K</kbd>, or the search bar at the top of the page with a mouse) and the search page on phones and tablets both list matching people under the title hits, with the number of library titles each appears in.

The same search finds episodes by their title, each with its show and SxxExx code: picking one opens the series on that episode's season with its details sheet open. It also finds artists, albums and books (see [Music and Books](Music-and-Books#finding-an-artist-an-album-or-a-book)), and an admin can type the name of a settings section, such as *indexers* or *quality profiles*, to jump straight to it.

There is no people database to browse: a person is found exactly as long as a title in your library credits them. Someone who appears in nothing you have is not findable, and an episode's guest star is reached from that episode rather than from search.

---

## Monitoring and unmonitoring

Monitoring is Streamline's on/off switch for automation. Unmonitored things are never searched for and never grabbed — they just sit in your library.

Unmonitor a film you've decided you don't want after all, and it stops appearing in searches without you having to delete it. For shows, monitoring cascades down the tree: unmonitor a season and its episodes go with it.

This is the right tool for "I have seasons 1-3 and don't want 4 onwards" — unmonitor season 4, and Streamline stops hunting for it.

On a show's page the bookmark switches the whole show on or off, and the small arrow beside it reopens the choice above (all, future, missing, existing episodes, pilot only, or none) to re-apply it to the show at any time. Picking one on a show that is switched off also switches it back on (except **None**).

---

## Fixing a wrong match

Sometimes a title ends up pointing at the wrong entry — an import matched *The Matrix* to *The Matrix Reloaded*, or a series folder landed on the wrong show. **Change match…** in the actions menu repairs it without losing anything. Admin only.

Pick the correct title from the same TMDB/TVDB search the add flow uses, confirm, and the entry is repointed **in place**: it keeps its id, its files, its download history and any requests attached to it. Only the provider identity changes. Metadata is refreshed from the new entry and the files are renamed into the new title's folder.

**For a series** the season and episode list is rebuilt from the new show, and each file is re-attached to the episode with the same season and episode number. Files whose numbering has no counterpart in the new show are **left on disk** and listed back to you — a provider numbering seasons differently is not evidence the media is unwanted. Their database rows are dropped, so an orphan scan can re-adopt them once you have decided where they belong.

Re-identifying a series also re-infers its **type** (standard/anime/daily). That is the one case where an override you set by hand is deliberately discarded: it was about the old show.

**Change series type…** in the same menu sets that type by hand. It decides whether episode files match by season and episode or by absolute number, so a wrong inference mis-matches every file in the show — and anime released as a single continuous run is where it is usually wrong. The override survives a metadata refresh.

When TMDB or TVDB no longer knows a title at all, the metadata refresh raises it under [Metadata changes](Activity-and-Calendar#metadata-changes), where **Find it again…** opens this same search. A refresh that finds episodes you have files for gone from TVDB's list keeps them and asks there too.

There is no undo, because none is needed — changing the match back is the same action in reverse, files and all.

> [!IMPORTANT]
> You cannot re-identify onto a title already in your library. `tmdb_id` and `tvdb_id` are unique, and merging two entries is a different operation than this one. Delete the wrong entry first.

---

## Renaming and deleting

**Rename files…** re-applies your naming template to files already on disk. Useful after you've changed `library.movie_naming` or `library.series_naming`, or after importing files under their original names. It's available per-title from the actions menu.

**Delete** removes the title from Streamline. You'll be asked whether to also delete the files on disk — the two are separate decisions, and Streamline will happily forget about a film while leaving the file exactly where it is.

Deleting a title also clears its cached posters. Its downloads stay in **History**, without a link to a title, and a download of it that had not finished importing is closed. The torrents themselves depend on what you answered:

- **Files kept**: the torrents stay in the download client and keep seeding. Streamline still knows them, so they do not come back under *Needs attention* as torrents to identify, and the built-in client still removes them once they have seeded enough.
- **Files deleted too**: every torrent of the title is removed from its download client **with the data it downloaded**, season packs and downloads in progress included. With hardlink or copy imports that data is the other copy of what you asked to delete, so the space is freed. The removal happens in the background, just after the title disappears. A client that cannot be reached is asked again every minute; one that is disabled keeps its torrents, which you can remove from the **Torrents** page or the client. A torrent another title of your library also came from is left alone.

The files themselves also go in the background, just after the title disappears. What could not be deleted yet, because Streamline was stopped in the middle, the library folder is offline or a file refuses to go, is tried again at the next start and every minute until it is gone, and the log names the file and the reason. Streamline deletes only the file the title had: if you add the title again and it is imported to the same place, or something else puts another file there, that file stays.

To act on many titles at once, tick their posters (hover for the checkbox; on a phone, press and hold one, then tap the others), or use the toolbar's **Select all** for everything the current filters match. The bar that appears monitors, unmonitors, searches, changes the quality profile, renames, refreshes or removes the whole selection. The Music and Books pages select the same way, except that Books has no monitor buttons, a book following two formats.

---

**Next:** [Activity and Calendar](Activity-and-Calendar) — watching what's happening, and dealing with things that get stuck.
