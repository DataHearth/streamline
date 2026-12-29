# First-Run Setup

Streamline is installed and the page loads. This gets you from a blank library to something that downloads films by itself, in about fifteen minutes.

[![Dashboard](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/dashboard.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/dashboard.png)

> [!IMPORTANT]
> Steps 1–5 are required — without a login, metadata keys, library folders, a download client and an indexer, Streamline has nothing to search with and nowhere to put what it finds. Step 6 (quality profile) already ships with a sensible default, and step 7 (media server) is opt-in — both can be revisited later.

- [1. Log in](#1-log-in)
- [2. Get metadata API keys](#2-get-metadata-api-keys)
- [3. Set your library folders](#3-set-your-library-folders)
- [4. Add a download client](#4-add-a-download-client)
- [5. Add an indexer](#5-add-an-indexer)
- [6. Check your quality profile](#6-check-your-quality-profile)
- [7. Connect a media server](#7-connect-a-media-server)
- [Which settings live where](#which-settings-live-where)

---

## 1. Log in

[![Sign in](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/login.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/login.png)

An admin account is created on first boot, so there's no "register the first user" flow to race someone to.

**If you set credentials in advance**, use them. In `config.yaml`:

```yaml
auth:
  seed_admin:
    email: you@example.com
    password: choose-something-long
    # or, better:
    # password_file: /run/secrets/streamline-admin-password
```

Set both: with an email of your own and no password, or an empty password file, no account is created and the log says `seed admin has no usable password; skipping`.

**If you didn't**, Streamline created `admin@streamline.local` with a randomly generated password and printed it **once** to standard output, on a line reading `default admin credentials`. It is never written to the config file and never sent to the log pipeline:

```bash
docker logs streamline 2>&1 | grep 'default admin'      # Docker
journalctl -u streamline | grep 'default admin'         # systemd (plain binary, Proxmox LXC)
```

Log in, then change the password on your account page: click your name at the bottom of the sidebar (on a phone, under **More** in the bottom bar).

> [!WARNING]
> Anything that captures the container's or the service's output captured the password too. Treat it as a bootstrap credential, not a permanent one — change it as soon as you've logged in.

> [!NOTE]
> Locked yourself out by fat-fingering the password? Streamline rate-limits logins per IP (5 attempts / 15 minutes) *and* locks the account after 10 failures in a 15-minute window. Clear the account lock from the command line:
> ```bash
> streamline --config /etc/streamline/config.yaml auth unlock you@example.com
> ```
> In Docker, prefix it with `docker exec streamline`. `--config` must name the server's own file, since that is where the database path comes from. The per-IP rate limit has no such command: wait it out, or restart Streamline, which keeps it in memory.
>
> Lost the password instead? See [I can't log in](Troubleshooting#i-cant-log-in).

---

## 2. Get metadata API keys

Streamline doesn't ship with metadata credentials. Without them it can't look up titles, posters, or episode lists — searching for a film returns nothing and the library stays empty. **This step is not optional.**

You need a free key per library you want:

| Service | Used for | Where to get one |
| --- | --- | --- |
| **TMDB** | Movies | <https://www.themoviedb.org/settings/api> — free, requires an account |
| **TVDB** | TV shows | <https://thetvdb.com/api-information> — free tier available |
| **Hardcover** | Books (optional) | <https://hardcover.app/account/api> — free, requires an account. Without it the Books pages say Hardcover is not configured, and nothing else is affected |

Music needs no key: it uses MusicBrainz, which is open. Streamline paces itself at one MusicBrainz request a second, which is what musicbrainz.org allows; if you run your own MusicBrainz mirror, point `metadata.musicbrainz_url` at it and lower `metadata.musicbrainz_interval` (see [Configuration Reference](Configuration-Reference#metadata)).

If you only ever want films, TMDB alone is enough. Set the keys on **Settings → Metadata** (they are write-only there, and need a restart to take effect), or put them in `config.yaml`:

```yaml
metadata:
  tmdb_api_key: "your-tmdb-key"
  tvdb_api_key: "your-tvdb-key"
  hardcover_api_key: "your-hardcover-key"   # only for books
  language: en          # BCP-47 tag: en, fr, de…
  tmdb_region: US       # ISO 3166-1 alpha-2, uppercase — affects release dates
```

`tmdb_region` matters more than it looks: it decides which country's digital release dates drive the Calendar and the "is it out yet" logic. Set it to where you actually live. The default is `FR`.

Restart Streamline after adding these.

Prefer keeping secrets out of the config file? Every key has a `_file` twin — `tmdb_api_key_file`, `tvdb_api_key_file`, `hardcover_api_key_file` — that reads the value from a path. See [Configuration Reference](Configuration-Reference#secrets).

---

## 3. Set your library folders

Streamline needs a root folder per library plus the folder it reads finished downloads from, and the roots are set in the **config file** (or the `STREAMLINE_LIBRARY__*_PATH` variables a container template uses). Settings → Library shows every root read-only; moving one later is a [path migration](GitOps-and-Kubernetes#library-path-migration) on Settings → Advanced, which rewrites every stored path along with it.

```yaml
library:
  movie_path: /srv/data/media/movies
  series_path: /srv/data/media/series
  music_path: /srv/data/media/music          # only if you want music
  ebook_path: /srv/data/media/books          # only if you want books
  audiobook_path: /srv/data/media/audiobooks
  download_path: /srv/data/downloads
  import_mode: hardlink     # hardlink | copy | move — also editable on Settings → Library
```

`download_path` is where *Streamline* reads finished torrents from. It has to be the path as Streamline sees it, which is not necessarily the path your torrent client reports. If they're mounted differently (very common in Docker), fix the mounts rather than fighting the config — see [the folder rule](Installation#before-you-start-the-folder-rule).

Restart after changing the roots.

---

## 4. Add a download client

**Settings → Download clients → Add client.**

Streamline talks to qBittorrent, Transmission and Deluge, and also ships its own built-in torrent engine if you'd rather not run a separate client.

### Using an existing client

| Field | Notes |
| --- | --- |
| Name | Any label you like; it's how the client is referenced elsewhere |
| Type | `qbittorrent`, `transmission` or `deluge` |
| Host / Port | As reachable *from Streamline*. In Docker that's usually the service name, e.g. `qbittorrent`, not `localhost` |
| Auth | Username + password, or an API key depending on the client |
| Priority | When several clients are enabled, grabs go to the one with the highest number |

Hit **Test connection** before saving. A green result means Streamline reached the client and authenticated; it does *not* prove every path lines up.

For qBittorrent, the test also checks where new downloads will be saved. An amber warning means the connection works, but Streamline would not find those downloads, or would refuse to import them. It names the folder qBittorrent saves to, that folder after your [path mappings](Configuration-Reference#path-mappings) and the folder Streamline looks in, and says what to change. To tell one folder mounted under two names from two different folders, the test may create an empty folder named `streamline-test-…` in your download folder and remove it at once; if Streamline is killed at that very moment, the empty folder can stay and is safe to delete. The check stays silent when it cannot be sure, which includes most setups on qBittorrent older than 5.0 whose folders do not match.

Streamline only manages the torrents it added itself and the ones you mark as its own. Anything else in your client is left completely alone: never proposed, imported or removed. What the mark is depends on the client:

| Client | What Streamline adds | How to hand it a torrent you added yourself |
|---|---|---|
| qBittorrent | Goes in the **`streamline`** category | Put the torrent in the `streamline` category |
| Transmission | Gets the **`streamline`** label on Transmission 4.0.0 or newer. Before 4.0.0 a torrent cannot be labelled as it is added, so Streamline recognises its own downloads by their hash | Add the `streamline` label to the torrent (needs Transmission 3.00 or newer; older versions have no labels, so nothing can be handed over) |
| Deluge | Not marked: Deluge has nothing built in for it, and Streamline recognises its own downloads by their hash | Enable Deluge's **Label** plugin and give the torrent the `streamline` label. Without the plugin nothing can be handed over |

When you mark a torrent this way, Streamline notices and offers to import it — see [Activity and Calendar](Activity-and-Calendar#adopted-torrents).

Earlier releases treated every Transmission and Deluge torrent as Streamline's. Upgrading removes the open proposals for torrents without the mark, but it does not undo an adoption that already went further: one that is importing, held or failed keeps its entry in Activity and, if it imports, its torrent is cleaned up like any other download. After upgrading, check Activity for entries you do not recognise.

### Using the built-in client

Click **Enable built-in client** on that page, or add an entry of type `builtin` to the config file, and Streamline downloads torrents itself, no external client at all. Either way it starts with the next restart:

```yaml
download_clients:
  - name: builtin
    client_type: builtin
    enabled: true             # a client is off unless this is set
    download_dir: /srv/data/downloads
    listen_port: 6881
    max_upload_kbps: 0        # 0 = unlimited
    max_download_kbps: 0
    max_peers_per_torrent: 0  # 0 = default (15); ~160 KB of memory per peer
    max_unverified_mb: 0      # 0 = default (16); raise for large-piece releases
    max_torrents: 0           # 0 = default (500)
    max_active_downloads: 0   # 0 = default (20)
    seed_ratio: 2.0
    seed_time: 48h
```

Live torrents get their own **Torrents** page in the sidebar (admins only), with per-file control. This is the newest part of Streamline — if you have a working qBittorrent, there's no urgency to switch.

### Selective file download

On by default (`download.selective_files: true`, runtime-editable). Grabbing an episode-scoped release that happens to be a whole-series pack normally downloads the entire pack for one episode. With this on, Streamline downloads only the files an episode grab actually needs — the rest of the torrent's files are skipped at the protocol level, not deleted after the fact.

The same goes for music. An album grab downloads only the audio files of the tracks it is for (the monitored tracks that have no file yet, or every monitored track when the grab replaces files), and a discography pack downloads only the folders of the albums you want, and inside each the same rule. When a wanted track cannot be told apart by its file name, Streamline downloads the whole torrent rather than risk a track it cannot fill. When a later grab for that album picks the same release while it is still seeding, the missing track comes from that torrent instead of a second download, and the import ignores any file that was not selected. Books always download whole.

Once turned on, it applies automatically to every episode, album and discography-pack grab; there's no per-grab toggle. Every client behaves slightly differently:

| Client | Behavior |
| --- | --- |
| Built-in engine | Selects at add time for a `.torrent` release; a magnet downloads nothing until Streamline knows what's inside, then selects |
| qBittorrent | Adds the torrent stopped, applies the selection, then starts it — qBittorrent refuses to accept a file selection in the same request as a `.torrent` upload. A magnet is added with a stop-after-metadata flag, selected, then started |
| Deluge | Resolves a magnet's file list *before* admitting it to the session, so it can select on the very first add — no waste either way |
| Transmission | Selects immediately for a `.torrent` release. For a magnet, Transmission has no way to defer, so it downloads normally until Streamline's next selection pass (at most 30 seconds away, then every 5 seconds while a selection is pending) catches up and trims it — a small, bounded amount of extra data rather than the whole torrent |

If nothing in a release actually matches what's wanted, an episode grab or a discography pack whose folders match no wanted album is dropped rather than downloading a pack that would help nobody (an album that matches no file by name downloads whole) — for a `.torrent` source before it's even sent to the client, for a magnet by removing the torrent once that becomes clear. A selection that hasn't resolved after 10 minutes (`download.selection_grace`) gives up and downloads the release whole rather than leaving it stuck.

**One related behavior does not depend on this flag.** When the missing-episode search grabs a season pack to fill gaps, any episode you already have that the release beats under your profile's upgrade rules is replaced on import — if it still beats yours once the file itself has been probed, since the importer re-checks each pack member rather than trusting the grab-time decision. With `selective_files` on, the pack downloads the gaps plus exactly those beaten episodes' files; with it off, the whole pack downloads and at least those episodes are replaced — the importer re-decides over every file that arrived, so it can take one the grab-time pass had excluded. See [Upgrades](Quality-Profiles-and-Custom-Formats#upgrades).

The torrent drawer (on the **Torrents** page) still shows every file with its priority and lets you flip one back on manually before the download finishes — the same priorities the selection sets automatically.

### Free-space check

On by default (`download.space_check: true`, runtime-editable). Before a release goes to your download client, Streamline asks the client how much space its disk has free and refuses the grab if the release would not fit once the client's active downloads finish, leaving `download.space_reserve_gb` (10 GB by default) untouched. The reserve matters because downloads and the library usually share one disk for hardlinks — and often the database too — so a download disk that fills to the last byte breaks imports along with the downloads.

The client measures the space itself, so the check is right even when the client runs on another machine: qBittorrent's free space on disk, Transmission's `free-space` for its download directory, Deluge's free space, or the built-in client's own download folder. qBittorrent only reports its **default** save path — if the `streamline` category saves to a different disk, that disk is not the one being checked.

A grab you make by hand answers with the reason, sizes included. A search or RSS grab skips the release, logs a warning and tries again on its next pass; a refusal never counts as a failed grab. If the client cannot report its free space, or the release's size is unknown, the grab goes ahead unchecked.

Torrents are never paused or resumed by this check, and it cannot see space taken on that disk by anything other than the download client.

---

## 5. Add an indexer

**Settings → Indexers → Add indexer.**

Indexers are where Streamline searches for releases. Three kinds can be added here:

**Prowlarr** (recommended). Run Prowlarr, configure your trackers once there, and point Streamline at it. One entry covers every tracker Prowlarr knows about. It is searched but has no feed: [RSS sync](Scheduled-Jobs#rss-sync-vs-missing-search) reads only Torznab and built-in indexers, so add the trackers you want new releases from quickly that way too.

```
Name:     prowlarr
Protocol: prowlarr
Host:     prowlarr        # container name, or an IP
Port:     9696
API key:  from Prowlarr → Settings → General
```

**Torznab.** Any Torznab-compatible endpoint directly — Jackett, or a tracker that speaks it natively. One entry per tracker.

```
Name:     my-tracker
Protocol: torznab
Host:     jackett
Port:     9117
Path:     /api/v2.0/indexers/<tracker>/results/torznab
API key:  from Jackett
```

**Built-in.** Streamline can also run a tracker itself, public or private, from the definitions Prowlarr and Jackett use, with neither installed: **Add built-in** opens the catalog of supported trackers — filter by language, privacy, category or whether they need a login — and builds the form for the one you pick. A private tracker logs in with what you enter; one whose login shows a captcha is logged in from its card with **Log in**. See [Built-in indexers](Configuration-Reference#built-in-indexers-protocol-cardigann).

**Test** each one. A search asks every enabled indexer at the same time, so their order does not matter.

Turn on **Private tracker** on an indexer that is one. Neither Prowlarr nor Torznab reports this, so Streamline only knows what you tell it; manual search then labels each release as coming from a private or public tracker. A Prowlarr entry has one setting for every tracker behind it, so if you mix private and public trackers, either leave it off or add the private ones as separate Torznab entries.

---

## 6. Check your quality profile

**Settings → Quality profiles.**

A video profile starts from three fields:

| Field | Meaning |
| --- | --- |
| **Minimum resolution** | Anything below this is refused, always |
| **Preferred resolution** | The ceiling: anything above it is refused too |
| **Upgrade allowed** | Whether a file you already have can be replaced by a better release. Off still accepts the whole band from minimum to preferred; it only stops replacements |

Streamline ships one profile named `default` at 1080p / 1080p / upgrades allowed, used by both movies and series. That's a sensible starting point. Custom-format scoring sits on top of the band — see [Quality Profiles and Custom Formats](Quality-Profiles-and-Custom-Formats).

Music and books have profile families of their own on the same page: a `default` music profile (lossless and high, preferring lossless) and a `default` book profile (EPUB, AZW3, MOBI or PDF for ebooks, M4B or MP3 for audiobooks) ship too. A comic or manga needs a book profile that accepts `CBZ`; see [Music and Books](Music-and-Books#searching-and-grabbing).

The one behaviour worth internalising: **a release whose title doesn't state a resolution is always rejected.** Streamline reads quality from the release name, and would rather grab nothing than grab something unknown. If a search shows results but nothing is ever grabbed, this is usually why.

Full detail — including how 720p/1080p/2160p rank against each other — in [Quality Profiles and Naming](Quality-Profiles-and-Naming).

---

## 7. Connect a media server

**Settings → Media servers → Add server.** Optional, but it's what makes "Play on…" buttons appear and stops you waiting on Plex's own scan timer.

Streamline supports Plex, Jellyfin and Emby. Whenever it imports, renames or deletes something it asks the server to rescan just the folder that changed — the movie's folder, the season's, the album's — and it can deep-link you straight into playback. Changes that land close together (several downloads finishing in one go) are collected for 30 seconds and sent as one request, so a burst of imports costs the server one scan instead of one each.

For **Plex**, authentication is a PIN pop-up rather than a pasted token — click **Connect with Plex**, approve at plex.tv, done. Then click **Discover sections** and fill in the two section fields:

| Field | What it is |
| --- | --- |
| **Movie library section** | The Plex library holding your films |
| **TV library section** | The Plex library holding your shows |

Plex rescans one library at a time, so these are what let a film import poke only your film library and an episode import poke only your TV one. Each dropdown lists only sections of the matching type, so you can't pick a TV library as your movie one by accident.

Both are optional. Left blank, Streamline works the section out by matching the changed folder against the paths Plex reports.

Music needs no section field: a music change rescans the Plex music library whose folder matches, else every music (artist) library, and never a film or TV one. Plex has no book library type, so book imports refresh Jellyfin and Emby only.

For **Jellyfin/Emby**, generate an API key in that server's dashboard and paste it in. Neither has a section concept, so there is nothing to pick.

### Path mappings

A folder-only rescan works when the server knows the folder by the path Streamline sends. In Docker or Kubernetes it usually doesn't: Streamline's `/srv/streamline/movies` is Plex's `/data/movies`. Add a **path mapping** for each library root in the server's form:

| Path in Streamline | Path on the server |
| --- | --- |
| `/srv/streamline/movies` | `/data/movies` |
| `/srv/streamline/tv` | `/data/tv` |

A server on Windows takes Windows paths on the right (`D:\Movies`, `\\nas\movies`). In YAML it is `path_mappings: [{from: /srv/streamline/movies, to: /data/movies}]` under the server's entry.

Without a mapping that matches, nothing breaks: a folder the server does not know is rescanned as the whole library (for Plex the configured section, else every section). The server's card in **Settings → Media servers** shows the last rescan and whether it covered folders or the whole library — "whole library" after an import is the sign a mapping is missing.

---

## Which settings live where

[![Settings](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/settings.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/settings.png)

Streamline splits configuration in two, and knowing which half you're in saves a lot of confusion.

**Editable at runtime** — change it in the web UI, takes effect immediately, no restart:

- Indexers, download clients (except the built-in one), media servers, extensions, quality profiles (movie/series, music and book) and custom formats
- Schedule intervals (and pausing/resuming/running jobs)
- Registration mode, session lifetime, default role, account lockout thresholds
- Users, invites, API keys
- Import mode, every naming template, the preferred book language, selective file download, the free-space check, import verification, transcoding, music monitoring types and music tag writing

**Editable in the UI, restart required** — the change is saved at once but only read at startup:

- Metadata API keys, language, region and the MusicBrainz server (Settings → Metadata)
- Logging and the OpenTelemetry endpoint (Settings → Logs and Settings → General)
- OIDC providers (Settings → Single Sign-On)
- The built-in download client
- The ffmpeg folder (Settings → Media probe)

**Config file only** — edit `config.yaml` and restart:

- The library roots (moved later through path migration)
- `data_dir`, server host and port, trusted proxies
- The auth mode, trusted networks, seed admin and session secret
- The `smtp` section for [Send to Kindle](Send-to-Kindle)
- An extension's hosts, settings and secret files
- Database backup retention

The full key-by-key table is in [Configuration Reference](Configuration-Reference#whats-editable-at-runtime).

If your Settings pages are greyed out with a *"This instance is configured externally and runs read-only"* banner, `read_only: true` is set — every runtime write is refused by design. That's the [GitOps mode](GitOps-and-Kubernetes).

---

**Next:** [Adding Movies and TV](Adding-Movies-and-TV), or [Importing an Existing Library](Importing-an-Existing-Library) if you already have files on disk.
