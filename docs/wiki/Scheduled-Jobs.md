# Scheduled Jobs

Everything Streamline does on its own is a named job on a fixed interval. All of them are visible at **Settings → Schedules** and via `/api/v1/schedules`. All but the system jobs can be paused and run on demand there, and most can be [retimed](#driving-them).

- [The jobs](#the-jobs)
- [Driving them](#driving-them)
- [Job state](#job-state)
- [Tuning intervals](#tuning-intervals)
- [Deprecated config keys](#deprecated-config-keys)

---

## The jobs

Besides its interval, every job that is not paused runs once shortly after start (the jobs start about two seconds apart), and at once when it is resumed or retimed.

| Job | Default | Config key | What it does | Trigger |
| --- | --- | --- | --- | --- |
| `download-monitor` | `30s` | `schedules.download_monitor` | Polls download clients for progress; hands finished torrents to the importer; adopts torrents you added yourself (in qBittorrent only those in the `streamline` category) | UI / API |
| `import-scan` | `60s` | `schedules.import_scan` | Recovery sweep: re-queues any download record stuck in `importing` state, so work isn't lost across a restart or transient failure | UI / API |
| `movie-rss-sync` | `15m` | `schedules.movie_rss_sync` | Reads indexer RSS feeds, grabs matching wanted movies, albums and books (one pass over the feeds serves all three) | UI / API |
| `tv-rss-sync` | `15m` | `schedules.tv_rss_sync` | Same, for episodes | UI / API |
| `movie-missing-search` | `12h` | `schedules.movie_missing_search` | Actively searches indexers for every still-wanted movie | UI / API |
| `tv-missing-search` | `12h` | `schedules.tv_missing_search` | Same, for episodes | UI / API |
| `music-missing-search` | `12h` | `schedules.music_missing_search` | Same, for wanted albums | UI / API |
| `book-missing-search` | `12h` | `schedules.book_missing_search` | Same, for wanted book slots (ebook and audiobook searched separately; one query per series) | UI / API |
| `movie-metadata-refresh` | `24h` | `schedules.movie_metadata_refresh` | Re-pulls TMDB metadata, posters, release dates and age ratings; keeps a local copy of every credited person's photo. A movie TMDB no longer knows waits under [Metadata changes](Activity-and-Calendar#metadata-changes) | UI / API |
| `tv-metadata-refresh` | `24h` | `schedules.tv_metadata_refresh` | Re-pulls TVDB metadata; discovers new seasons and episodes; reads each aired episode's guest stars and crew (once, then again only during its first month), and keeps a local copy of every credited person's photo. Episodes you hold files for that TVDB stops listing, or a series it no longer knows, wait under [Metadata changes](Activity-and-Calendar#metadata-changes) | UI / API |
| `music-metadata-refresh` | `24h` | `schedules.music_metadata_refresh` | Refreshes every artist not refreshed in the last 24h from MusicBrainz (oldest first): the artist, every one of its albums, covers, photo and overview, and retries missing album credits. An album you have files for keeps its edition; what would change it waits under [Metadata changes](Activity-and-Calendar#metadata-changes) | UI / API |
| `book-metadata-refresh` | `24h` | `schedules.book_metadata_refresh` | Refreshes books and series from Hardcover: up to 100 series placeholders first, then up to 100 stale standalone books, both in batches of twenty, and up to 5 stale series per run, stopping when the day's request reserve is reached. A book or series volume, or an edition one of its files follows, that Hardcover no longer has waits under [Metadata changes](Activity-and-Calendar#metadata-changes) | UI / API |
| `movie-orphan-scan` | `6h` | `schedules.movie_orphan_scan` | Finds untracked video files under `movie_path`: a confident match for a film in the library is adopted in place when the film has no file and skipped when it has one, the rest are queued for review. There is no music or book orphan scan: those libraries are adopted with an [import scan](Importing-an-Existing-Library#music-and-books) | UI / API |
| `tv-orphan-scan` | `6h` | `schedules.tv_orphan_scan` | Queues for review every show folder under `series_path` holding an untracked episode; nothing is adopted by itself | UI / API |
| `drift-check` | `15m` | `schedules.drift_check` | Detects tracked files that have vanished from disk. Skips a [library root that is offline](Troubleshooting#a-library-root-is-offline), and still reports success | UI / API |
| `media-probe` | `15m` | `schedules.media_probe` | Measures the bit depth and sample rate of track files that never were (the `{BitDepth}` and `{SampleRate}` naming tokens), and backfills ffprobe technical info (`media_info`) onto `MediaFile` rows the importer didn't probe inline — adoption, orphan scan, bulk import. Up to 25 video files and 25 tracks a run, oldest first. No-ops when `ffmpeg.enabled` is false or ffprobe isn't found | UI / API |
| `file-selection` | `30s` | `schedules.file_selection` | Resolves magnet-sourced [selective file downloads](First-Run-Setup#selective-file-download) still waiting to learn what's inside the torrent. While records are actually pending the job re-checks every 5 seconds from inside its own run, so a magnet resolves at that cadence rather than this one; the interval here is only how often it looks for work when there is none. A grab that leaves a record pending runs it at once, and so does the built-in engine as soon as it learns a magnet's files. It keeps draining pending records regardless of `download.selective_files` — turning the setting off stops new pending records being created, but records already waiting still have to be resolved | UI / API |
| `music-tag-sync` | `30m` | `schedules.music_tag_sync` | Writes the tags of every music file waiting for them (500 a run; a manual run takes all), retries files waiting on a torrent still seeding, and asks the media servers to rescan when something was written. Does nothing when `library.music_tags.mode` is `off`. See [Tags and artwork](Music-and-Books#tags-and-artwork) | UI / API |
| `database-backup` | `24h` | `schedules.database_backup` | Backs the database up into `<data_dir>/backups`, and each configured extension's database into `<data_dir>/backups/extensions/<name>`, and keeps the newest `backup.retention.scheduled` (7) of each. An automatic run (at boot, after a resume or retime, or on the ticker) skips when a scheduled backup from within 90% of the current interval already exists, so restarts do not rotate the week out; a manual run always takes one. See [Backups](GitOps-and-Kubernetes#backups) | UI / API |
| `cardigann-update` | `24h` | `schedules.cardigann_update` | Reads the latest tracker definitions from [Prowlarr/Indexers](https://github.com/Prowlarr/Indexers) into the catalog and moves each [built-in indexer](Configuration-Reference#built-in-indexers-protocol-cardigann) to the new version of its own. A change that would send one of your configured trackers to other domains, change how it logs in, or drop a setting you have set, is held until you approve it under Settings → Indexers; on a read-only configuration every change is held there, with its commit to copy into the file. The version each indexer is pinned to is kept in the data directory | UI / API |
| `cleanup` | `24h` | `schedules.cleanup` | Prunes completed download records after 30 days and failed ones after 14, never one whose torrent a client still lists nor one you rejected, drops records whose torrent is gone from its client, and deletes events older than `events.retention`. While an enabled client cannot be listed the records are left alone, the events are still purged, and the run ends in error | UI / API |
| `purge-sessions` | `1h` | — | Deletes expired sessions | System job — not controllable |
| `purge-api-keys` | `1h` | — | Deletes API keys that expired more than a week ago | System job — not controllable |
| `purge-oauth-grants` | `1h` | — | Deletes the [connected apps](Authentication-and-SSO#connected-apps) whose access expired more than a week ago | System job — not controllable |
| `extension-cache-sweep` | `1h` | — | Deletes the oldest files of an extension's cache folder once it passes 1 GiB | System job — not controllable |
| `purge-uploads` | `1h` | — | Removes upload staging folders nothing is receiving or waiting on (also once at boot); a held or failed upload keeps its folder | System job — not controllable |
| `stalled-downloads` | `1m` | — | [Replaces stalled downloads](Activity-and-Calendar#stalled-downloads), at most one per run, when `download.stall_timeout` is set |
| `title-removals` | `1m` | — | Deletes the files and torrents of titles you deleted with their files, when that could not be done right away (also once at boot). See [Renaming and deleting](Adding-Movies-and-TV#renaming-and-deleting) | System job — not controllable |

### RSS sync vs missing search

These are complementary, not redundant, and the distinction explains most latency questions.

**RSS sync** is *reactive*: it reads the newest items from each indexer's feed and checks them against what you want. Cheap, frequent, catches new releases within minutes. But a feed only carries recent items — an RSS sync will never find a film from 2011. Only Torznab and built-in indexers have a feed; a Prowlarr one is skipped.

**Missing search** is *active*: it walks everything still marked Wanted and issues a real search query per item. Expensive, infrequent, and it's what eventually finds back-catalogue titles.

So a new release typically lands in minutes; something old can take up to 12 hours unless you start a search from the title's page.

### Orphan scan and drift check

Two halves of keeping the database honest against the filesystem.

**Orphan scan** finds files on disk that Streamline doesn't know about. A confident match for a movie already in the library with no file on disk is adopted where it lies — no copy, no link, no rename — and everything else is queued for review rather than imported blind, with the same accept/match/exclude flow as an import scan.

**Drift check** finds records whose files have gone. It doesn't act immediately: a file must be missing for `library.drift_grace_ticks` consecutive checks (default 3) before it counts as missing from disk. At the default 15-minute interval that's 45 minutes of tolerance. Even then its record stays and its title stays available, with a **Missing from disk** mark and a line under **Settings → Library**. Only when `library.missing_file_redownload_after` has passed (default 7 days) does the record go and the title go back to Wanted: the movie or episode, the album, or the book's ebook or audiobook slot once that slot holds no file. A monitored title is then searched for again. A file that returns at any point before that heals on the next check, with nothing lost. A record whose title already holds another file, because the file was adopted at a new path, goes as soon as it is confirmed missing, since nothing needs downloading. So a renamed folder or a dead disk costs nothing for a week.

If your storage is flaky, raise `drift_grace_ticks` (max 20) rather than lengthening the interval — you keep prompt detection while widening the tolerance.

### Download monitor

The busiest job, and the one that does the most. Every 30 seconds it polls each enabled client for the state of its torrents (in qBittorrent those in the `streamline` category), updates the queue, hands anything complete to the importer, and notices finished torrents *you* added — producing the proposals described in [Activity and Calendar](Activity-and-Calendar#adopted-torrents). With the built-in engine it also runs the moment a download finishes, or the files added to one finish, so the import starts at once; a download in qBittorrent, Transmission or Deluge is seen at the next tick.

Raising the interval above 30s makes imports feel sluggish. Lowering it mostly generates API traffic against your download client.

---

## Driving them

**In the UI:** Settings → Schedules.

**Via the API** (all admin-only):

```bash
# List every job with its state
curl -H "X-API-Key: $KEY" https://streamline.example.com/api/v1/schedules

# One job
curl -H "X-API-Key: $KEY" https://streamline.example.com/api/v1/schedules/movie-rss-sync

# Retime it — minimum 10s
curl -X PATCH -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"interval":"5m"}' \
  https://streamline.example.com/api/v1/schedules/movie-rss-sync

# Pause / resume
curl -X POST -H "X-API-Key: $KEY" .../api/v1/schedules/movie-rss-sync/pause
curl -X POST -H "X-API-Key: $KEY" .../api/v1/schedules/movie-rss-sync/resume

# Run once, right now
curl -X POST -H "X-API-Key: $KEY" .../api/v1/schedules/movie-missing-search/run
```

A manual run does the work the ticker would defer: the missing searches ignore `library.no_match_cooldown` and the grab-failure cap, and the metadata refreshes revisit every title instead of only those not refreshed in the last 24 hours (`book-metadata-refresh` keeps its per-run limits). `music-tag-sync` takes every waiting file, and `database-backup` always takes a backup. `run` also works on a paused job.

Intervals have a **10 second floor**, in the config file as through PATCH, and every job with a `schedules.*` key can be edited at runtime. Pause state is persisted to the database, so a paused job stays paused across restarts. Intervals are written to the config file, so a `read_only` instance refuses to change one; pause, resume and run work there.

`purge-sessions`, `purge-api-keys`, `purge-oauth-grants`, `extension-cache-sweep`, `purge-uploads`, `stalled-downloads` and `title-removals` are flagged `system: true` and reject PATCH, pause, resume and run.

### Jobs that run once

A job flagged `once: true` is a one-time repair that an upgrade brings with it, for example correcting rows an earlier version wrote. It has no interval:

- It runs at startup, ahead of every other job. The other jobs wait for it to end, then start as on any boot. Only the scheduled jobs wait: imports, transcodes, extensions and requests through the web UI or the API go on while it runs.
- The web UI and the API stay available meanwhile. Run answers `409` with `code: scheduler_starting` on every job until the last once job has ended, and the Schedules page disables Run on every job while a once job is running. A pause, resume or interval change made meanwhile is kept and takes effect when the other jobs start.
- It is listed with its status, duration and error like any job, and shows progress while it runs.
- Once it has succeeded it does not run again, and it is gone from the list after the next restart. One whose last run failed, at startup or by hand, stays listed and runs again at the next startup.
- It rejects PATCH, pause and resume. Run starts it again by hand.

A once job can run more than once: a failed run by hand, a success that a shutdown kept from being saved, or two runs by hand at once (the second is recorded as `skipped`) makes it run again at the next startup. Each one must therefore be idempotent, repairing only what still needs it. A run by hand happens alongside the other jobs, once jobs included, so a once job must be safe there too, and must not rely on an earlier once job having succeeded.

No two of them share a name. A prefix such as the day the job was written (`20261201-...`) tells them apart.

---

## Job state

Each job reports:

| Field | Meaning |
| --- | --- |
| `name` | Job identifier |
| `interval` | Current interval |
| `paused` | Whether it's suspended |
| `system` | Read-only system job |
| `once` | Runs once at startup and has no interval; `interval` reads `0s` and `next_run_at` is absent |
| `running` | Currently executing |
| `status` | `never` \| `success` \| `error` \| `skipped` |
| `last_started_at`, `last_finished_at` | Timestamps |
| `next_run_at` | Next scheduled fire |
| `last_duration_ms` | How long the last run took |
| `last_error` | Failure message, when `status` is `error` |
| `progress` | `{done, total}` while a run is in flight and the job counts its work; `null` otherwise |

`progress` comes from the jobs that loop over a known list — every metadata refresh and missing search, `music-tag-sync`, the series orphan scan and the media probe report `done` out of `total`. The movie orphan scan and `drift-check` walk without knowing the size up front, so they report `done` with `total: 0`. The Schedules page shows it as "Running 12/240" with a bar under the status, or a bare count where there is no total.

### Live updates

`GET /api/v1/schedules/events` is a `text/event-stream` that sends the full schedule list on connect and again whenever anything changes — a run starting, reporting progress or finishing, a pause, resume or interval change. Frames are coalesced to at most four a second and a comment line every 15 seconds keeps idle connections open. The Schedules page uses it instead of polling; it falls back to a 10-second poll while the stream is down.

> [!IMPORTANT]
> `skipped` means a tick fired while the previous run of the same job was still going, so that tick did nothing. Sustained, it means the job takes longer than its interval.
>
> A missing download client does **not** show in job status: the acquisition jobs (`*-rss-sync`, `*-missing-search`) report `success` and log `…: no enabled download client` at INFO. A library that never grabs anything with no error anywhere is almost always this.

A rising `last_duration_ms` on `*-missing-search` is normal as your wanted list grows; on `drift-check` it usually means slow storage.

---

## Tuning intervals

Sensible directions, if the defaults don't suit:

| Situation | Change |
| --- | --- |
| Want new releases faster | `movie_rss_sync` / `tv_rss_sync` → `5m`. Check your indexers' rate limits first |
| Large library, missing-search takes too long | Lengthen to `24h`; RSS still catches new releases |
| Aggressive indexer rate limits | Lengthen RSS sync; consider pausing missing-search and running it manually |
| Slow or networked storage | Lengthen `drift_check`, or raise `library.drift_grace_ticks` |
| Library never changes outside Streamline | Pause both orphan scans entirely |
| Metadata churn matters (new seasons) | Shorten `tv_metadata_refresh` to `12h` |

> [!TIP]
> Pausing a job is a legitimate long-term configuration, not just a debugging step. If nothing ever touches your library outside Streamline, the orphan scans are pure I/O for no benefit.

---

## Deprecated config keys

<details>
<summary><b>Four older keys, still honoured with a warning logged at boot</b></summary>

| Old key | Now |
| --- | --- |
| `schedules.rss_sync` | `schedules.movie_rss_sync` |
| `schedules.missing_search` | Applied to `movie_missing_search`, `tv_missing_search`, `music_missing_search` and `book_missing_search` |
| `schedules.metadata_refresh` | Applied to `movie_metadata_refresh`, `tv_metadata_refresh`, `music_metadata_refresh` and `book_metadata_refresh` |
| `schedules.orphan_scan` | Applied to **both** `movie_orphan_scan` and `tv_orphan_scan` |

Migrate to the split keys — you almost certainly want TV metadata refreshed more often than movie metadata, and the merged keys can't express that.

</details>
