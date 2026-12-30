# Troubleshooting

Find what you're seeing in the table below, then jump straight to the fix. Ordered roughly by how often each one bites people.

| What you're seeing | Likely cause | Fix |
| --- | --- | --- |
| Title search returns nothing at all, not just no releases | No metadata API key configured | [Searching finds nothing at all](#searching-finds-nothing-at-all) |
| Titles sit at **Wanted** forever | No working indexer/client, or quality profile rejecting every release | [Nothing ever gets grabbed](#nothing-ever-gets-grabbed) |
| A built-in indexer's card says **login failed**, or a search says `blocked by a browser challenge` | Wrong settings, a captcha to type, or no challenge solver | [A built-in indexer can't log in or is challenged](#a-built-in-indexer-cant-log-in-or-is-challenged) |
| Torrent completes in the client but Streamline does nothing with it | Held for review, or a path/mount mismatch | [Downloads finish but never import](#downloads-finish-but-never-import) |
| A failed import names a file ending in `.streamline-replaced`, or you find one in the library | A replace was stopped halfway, or could not be undone | [A file ending in .streamline-replaced](#a-file-ending-in-streamline-replaced) |
| Container exits on first start: `config file … does not exist and cannot be created` | The config directory is not writable by Streamline's uid/gid | [The config file cannot be created](#the-config-file-cannot-be-created) |
| Import fails writing to disk | Streamline's uid/gid can't write to your media directories | [Permission denied on import](#permission-denied-on-import) |
| No password, or too many failed logins | Seed password never seen, or account/IP locked out | [I can't log in](#i-cant-log-in) |
| Login redirects back to the login form | Proxy not forwarding scheme, untrusted proxy, or clock skew | [Login loops back to the login page](#login-loops-back-to-the-login-page) |
| Settings UI won't accept changes | `read_only: true` — instance is config-managed | [Settings are greyed out](#settings-are-greyed-out) |
| Edited an SSO provider and nothing changed | Providers load once at boot | [OIDC changes do nothing](#oidc-changes-do-nothing) |
| Torrents show **Seeding** but upload is `0 B/s`, 0 peers | Nothing can open an inbound connection to you (NAT/port forward) | [Torrents seed forever but upload nothing](#torrents-seed-forever-but-upload-nothing) |
| Plex/Jellyfin/Emby doesn't pick up new files | Refresh failed, wrong library section, or separate mounts | [My media server doesn't notice new files](#my-media-server-doesnt-notice-new-files) |
| A library shows as offline, or looks empty after a mount/volume change | The volume is not there, or stored paths no longer match reality | [A library root is offline](#a-library-root-is-offline) |
| Music or book search says a provider is limiting requests, or Books says no Hardcover API key is set | MusicBrainz or Hardcover rate limits, or no Hardcover key | [Music and books](#music-and-books) |
| An album is **Failed**, or its files never get Streamline's tags | A CUE disc image, a seeding torrent, or file ownership | [Music and books](#music-and-books) |
| Pod restarts before `streamline starting`, or boot takes minutes | A probe with no startup allowance, or the database or the download directory on slow storage | [Slow start or restarts during boot](#slow-start-or-restarts-during-boot) |
| Won't start after an update: `back up the database before migrating` | The pre-migration backup could not be written | [Won't start: backup before migrating failed](#wont-start-backup-before-migrating-failed) |
| Won't start: `the secret is empty` or `the secret is shorter than 16 bytes` | `auth.session_secret` or its `_file` is blank or too short | Set at least 16 bytes, or remove the key to have one generated ([The signing secret](Authentication-and-SSO#the-signing-secret)) |
| `unable to open database file` / general DB errors | More than one writer, or the DB is on a network filesystem | [Database is locked](#database-is-locked) |
| The pill in the top bar is amber or red | A disk filling up, a library offline, ffprobe missing or a refused Hardcover key | [What the health pill says](#what-the-health-pill-says) |
| Need to see what's actually happening | — | [Where the logs are](#where-the-logs-are) |
| Ready to report a bug | — | [Filing a good bug report](#filing-a-good-bug-report) |

---

## What the health pill says

Administrators see a pill at the right of the top bar. Click it for the list of causes, the most serious first, each with what to do and a link to the settings page that fixes it. On a phone, a dot on **More** says there is something to read, under **More → System status**. **Check again** asks the server right away.

| State | Causes |
|---|---|
| **Healthy** | None |
| **Needs attention** | The volume holding `data_dir` is 70 to 89 % full, ffprobe was not found, or Hardcover rejects the API key. Streamline works, but less well |
| **Action required** | The volume holding `data_dir` is 90 % full or more, or [a library root is offline](#a-library-root-is-offline). Something has stopped, or is about to |
| **Unknown** | The server has not answered the check yet, or could not. That alone does not mean anything is broken |

The number beside the state counts the causes. A public address without HTTPS is listed under **Good to know** and does not change the state: on a home network it can be on purpose. To clear it, put an HTTPS proxy in front and set `STREAMLINE_PUBLIC_URL`.

## Searching finds nothing at all

Not "finds no releases" — finds no *titles*. You type "Blade Runner" and get an empty list.

**You haven't set a metadata API key.** Streamline ships without one. No TMDB key, no movie search; no TVDB key, no TV search; no Hardcover key, no book search (the Books pages say so). Music needs no key.

```yaml
metadata:
  tmdb_api_key: "..."
  tvdb_api_key: "..."
  hardcover_api_key: "..."   # books only
```

Settings → Metadata takes the same keys. Restart afterwards either way. Keys are free — see [First-Run Setup](First-Run-Setup#2-get-metadata-api-keys).

**One long title finds nothing while part of it finds the show.** TVDB's search scores a show's own full title badly enough to return nothing at all — "Zom 100 Bucket List of the Dead" comes back empty, "Zom 100 Bucket List" returns the show. Streamline retries an empty search with each half of what you typed, which covers most of these, but a title that survives both halves needs help: type fewer words, add the year ("Baki 2018"), or search the original-language title, which TVDB ranks best of all.

---

## Nothing ever gets grabbed

Titles sit at **Wanted** forever. Work down this list in order.

**1. Is there an enabled indexer that passes its test?** Settings → Indexers → Test. A red result means Streamline can't reach it or the API key is wrong; for a built-in indexer, see [A built-in indexer can't log in](#a-built-in-indexer-cant-log-in-or-is-challenged).

> [!TIP]
> Check this one first: with no working download client, Streamline won't even search — the RSS scans and the missing searches bail out immediately when there's nowhere to send a grab, logging `no enabled download client`. It's the single most common cause of this symptom, and it's silent unless you read the logs.

**2. Is there an enabled download client that passes its test?** Settings → Download clients → Test.

**3. Does a manual search return results?** Open the title → **Search**. When no indexer answered at all — timed out, unreachable, refused the API key — the search says so and names each indexer, rather than showing an empty list; the missing searches stop their pass there and leave the titles' cooldown alone, so they are searched again on the next run. If only some indexers fail, you get what the others found, and the log has an `indexer search incomplete` line naming the rest. An empty result usually means your indexers have nothing, but two other causes look identical:

- **Your indexer proxy is down.** Prowlarr answers a failed search with `200 OK` and an empty list — not an error — so Streamline cannot tell a search that found nothing from one that crashed. If a Prowlarr search works in Prowlarr's own UI but not here, check Prowlarr's log for `SearchController: Search failed`. A search that dies in Prowlarr's capability lookup leaves no `Searching indexer(s):` line for the term at all, and one unreachable indexer proxy is enough to empty every categorised search.
- **The title is held in a different language from its releases.** Streamline matches results against the title, the original title, and the provider's translated and alternative titles. A film or show whose provider record carries no alias in the language its releases are named in will have those releases filtered out. A metadata refresh re-harvests the alias list.

**4. Does a manual search return results that are never auto-grabbed?** Then your quality profile is rejecting them. Two rules do most of the rejecting:

- **A release whose title doesn't state a resolution is always rejected.** Streamline parses quality from the release name and refuses to guess.
- **`preferred_resolution` is a ceiling, not a target.** A 2160p release is rejected by a 1080p-preferred profile just as firmly as a 480p one by a 1080p minimum — whatever *upgrade allowed* says, which only decides whether a file you already have can be replaced.
- **The release scores under the profile's `min_score`**, once its custom formats are added up. A manual search shows each release's score and the reason it was rejected; see [Quality Profiles and Custom Formats](Quality-Profiles-and-Custom-Formats).
- **For music and books**, the release's tier or format is not ticked in the profile, its name states no quality at all, or it names another album, artist or book. A manual search keeps these at the end with the reason.

Loosen the profile, or grab the release manually — a manual grab bypasses the profile entirely.

**5. Has it been long enough?** RSS sync runs every 15 minutes, and skips Prowlarr indexers, which have no feed; missing search every 12 hours. A title that was searched and matched nothing is also on a `library.no_match_cooldown` (6h default) before it's searched again; a search no indexer answered does not start that cooldown. Force it from the title's actions menu (**Search for releases** on a film, **Search for wanted episodes** on a series), or run the job from Settings → Schedules.

**6. Has it run out of attempts?** After `library.max_grab_failures` (default 3) failed grabs in a row the missing search passes the title over, though it still reads Wanted. A search from its actions menu ignores the count, and a successful grab clears it. A film marked **Failed** is another case: its import failed, or you deleted its held download, and nothing searches for it until you do. Episodes report the running count as `grab_failures` (absent when zero) on the series detail response, which is the only warning before an episode goes quiet — a retired episode is skipped by the search entirely, so it produces no log line and no activity entry.

Failures that were never about the release do **not** count: an unreachable indexer or download client (a Prowlarr timeout, most often) is retried on the next pass with the counter untouched. If that were counted, three slow ticks would retire an episode that had a perfectly good release waiting.

---

## A built-in indexer can't log in or is challenged

On Settings → Indexers, hover **login failed** on the indexer's card: it gives the tracker's own message and when the next automatic attempt is. Searches and feeds fail until then, so a wrong password is not retried into an account ban. The wait grows with each failure, from one minute up to a day.

- **The settings are wrong.** Edit the indexer. Changed settings start over, with no wait left; **Log in** on the card tries at once whatever the wait.
- **The message says the login form asks for a captcha.** Use **Log in** on the card, which shows the captcha, and type it. The login is then kept for 30 days from its last use.
- **`tracker challenge not solved`**: the site is behind Cloudflare or DDoS-Guard, and the text after it says why. With no solver, set `cardigann.solver_url` in the config file and restart. `still challenged after solving` usually means the solver and Streamline reach the internet from different addresses: give the indexer the `proxy` its traffic leaves through, which the solver is told to use too.

[Built-in indexers](Configuration-Reference#built-in-indexers-protocol-cardigann) has the details.

---

## Downloads finish but never import

The torrent completes in your client, and then nothing.

**Check the queue first — it may be waiting on you.** A finished download whose file disagrees with what the release claimed is [held](Activity-and-Calendar#the-queue), not failed: the Queue (**Queue & History**) shows it as **Held** with the checks it failed, and nothing moves until you **Resolve** it: check again, import, or refuse it with or without a new search (see [Reviewing a held download](Activity-and-Calendar#reviewing-a-held-download)). After an upgrade Streamline checks held downloads again by itself, so one that a since-fixed check held is imported without you (not one held only for its location or by **always ask**, one meant to replace a file when the title holds a file now, nor one whose check needs ffprobe while ffprobe is off or cannot read the file). From the outside this looks identical to a stall, so rule it out before reading a single log line. If holds aren't something you want, the checks are all configurable — see [Import verification](Configuration-Reference#import-verification).

Otherwise this is nearly always a **path problem**, and the logs will name it.

**Streamline and your download client disagree about where files are.** Your client reports `/downloads/Some.Movie.2024/`; Streamline looks under its own `library.download_path` and finds nothing. In Docker, the two containers must see the same files at the *same paths*.

```yaml
# Both containers, identically:
volumes:
  - /srv/data:/srv/data
```

Then set `library.download_path: /srv/data/downloads` and configure your torrent client to save there.

**`invalid cross-device link`.** The classic. Hardlinks can't cross filesystems, and your downloads and media directories are on different ones — which, in Docker, includes being on the same disk but bind-mounted as two separate mounts.

Fix the mounts (one parent mount, per [the folder rule](Installation#before-you-start-the-folder-rule)), or change `library.import_mode` to `copy` or `move`.

**`cannot remove the source of a cross-filesystem move`.** `import_mode: move` across two filesystems copies the file and then deletes the download, and Streamline can't delete it: the download folder is mounted read-only or its user has no write permission there. Make it writable, or set `library.import_mode` to `copy`.

**`destination already exists`.** A file is already at the target path. Streamline won't silently overwrite. Either delete the old file, or re-grab it from manual search and confirm **Download and replace** when it asks.

**`save_path not in allowed download roots`.** You've set `library.allowed_download_roots` and the torrent's save path isn't under any of them. This is a safety fence — it stops a compromised or misconfigured download client persuading Streamline to import from arbitrary paths. Add the correct root, or clear the list to disable the check.

**Season pack matched no episodes.** A pack was downloaded but Streamline couldn't map its files onto episodes you're missing — usually non-standard episode numbering. Import the files by hand via an [import scan](Importing-an-Existing-Library).

**A season pack failed with `season pack imported N episodes`.** One of the pack's files could not be imported; the message starts with that file's own error. The episodes that did import keep their files, the others go back to wanted, and the torrent is left in the download client with the files that were not imported. Fix what the error names, then use **Retry import** on the entry in [Activity › History](Activity-and-Calendar): it takes only the episodes still missing.

**An import scan entry fails with `only N of M files matched an episode`.** The folder is refused rather than adopted into the wrong show. Two things cause it. Either the folder really is a different show — accept a different match in the review list. Or the filenames carry numbering the show doesn't have: `S02E23` for a season with 22 episodes is a re-numbered DVD rip, and the guard is right to refuse it. Check the season and episode numbers on the series page against the filenames before treating it as a bug.

**A failed import is not a dead end.** Expand the row in **Queue & History → History** and use **Retry import** once you've fixed the cause. It clears the attempt counter and hands the record back to the importer. It reads the *same* files as before, so fixing the cause first is the whole point — retrying an unchanged failure just fails again.

## A file ending in .streamline-replaced

When an import replaces a movie's or an episode's file (an upgrade, or a grab with *replace existing*), Streamline first renames the old file to `<name>.streamline-replaced` in the same folder, places the new one, and deletes the old one only once the new one is recorded. If placing or recording fails, the old file is renamed back. You normally never see that name.

One is left behind when the replace did not finish:

- Streamline was stopped or crashed between setting the old file aside and recording the new one.
- The new file was placed, recording it failed, and taking it back out could not be proven safe. That import fails with `replace not undone`, and its reason says where the original and the new file are.
- The new file was recorded, and deleting the old one failed.

**What Streamline does on its own.** The next import that replaces that movie's or episode's file (a restart retries the interrupted one) renames the leftover back and carries on when all of this holds: nothing is at the original path, the leftover has exactly the size Streamline recorded for the file, and the release is still in the download folder. It never deletes a leftover and never renames it over another file. In every other case, and always for a season pack (whose other episodes still import), the import fails and **History** shows:

```
a file set aside by an earlier replace is in the way: /media/movies/Flick (2024)/Flick.mkv.streamline-replaced, its original path is free; compare it with the tracked file before renaming it back
```

**What to do.** The title's page shows the file Streamline tracks, with its size. Compare the leftover with it.

- **`its original path is free`**: the leftover is normally your library file, renamed away. Check that its size is the one on the title's page, then rename it back (remove `.streamline-replaced`). With `import_mode: move`, the interrupted import may already have moved the new release into the title's folder under its own name, untracked: move it back to its download folder before retrying, or delete it and grab again.
- **`its original path holds another file`**: there are two files. If the file at the original path is the one the title's page describes (the replace was recorded), the leftover is the old, replaced copy: delete it. If the page still describes the old file, the file at the path is the new release, placed but never recorded: move it back to its download folder (a `replace not undone` reason names the source it came from), or out of the library, and rename the leftover back.

Then use **Retry import** on the failed row, which runs the replace again from the start, or search and grab again. A leftover nothing complains about (the replacement was recorded under another file name) only takes disk space and can be deleted once you have checked the title's file plays.

---

## A finished download is held with "location"

A download finished in the client, and on **Queue & History** it sits under *Needs attention* as held, with a **location** finding: *Streamline looks in* `library.download_path/<torrent name>`, *The client saved to* another path. Nothing has been imported.

Streamline never tells the client where to save. It expects the files at `library.download_path/<torrent name>`, and when they are not there it tries the save path the client reports, translated through [path mappings](Configuration-Reference#path-mappings). Found at neither, the download is held instead of imported. Two common causes:

- **qBittorrent's torrent management mode is Manual** (its default). In Manual mode a category's save path is ignored, so a grab tagged `streamline` still lands in the default save path. Set Options → Downloads → **Default Torrent Management Mode: Automatic**, and give the `streamline` category your download folder as its save path. For a torrent already downloaded, right-click it → **Automatic Torrent Management** (or **Set location**) to move it. Transmission and Deluge behave the same way whenever their download directory is not your download folder.
- **The client and Streamline see the folder under different paths** (Docker, Kubernetes). Add a [path mapping](Configuration-Reference#path-mappings) from the client's path to Streamline's.

For qBittorrent, **Test connection** in Settings → Download clients warns about both before anything is downloaded, and names the folders.

While qBittorrent is moving a torrent's files (switching it to Automatic Torrent Management, **Set location**, or out of its incomplete folder), Streamline shows it as downloading and waits for the move to end before it imports. You don't need to do anything else: Streamline checks again every 30 seconds and starts the import as soon as the files are at either path. **Import anyway** is not offered, since there is nothing to import yet; **Delete** removes the torrent and its files from the client.

> That is why it waits as held: imported anyway, it would fail `library.import_max_attempts` times on a path nothing was written to and land in History as failed.

## An adopted torrent says "files not found"

You added a torrent in your download client yourself (in qBittorrent, under the `streamline` category so Streamline would pick it up), and it shows on **Queue & History** under *Needs attention* as a proposal reading `files not found — client reports /some/path`.

**qBittorrent only moves files to a category's save path under Automatic Torrent Management.** A torrent added in Manual mode keeps whatever save path it was added with, forever. Setting its category changes the label and nothing else — so Streamline adopts it, looks under `library.download_path/<torrent name>`, and finds nothing.

The proposal names both paths so you can compare them. Two fixes:

- **Move the files.** Right-click the torrent → **Automatic Torrent Management**, and qBittorrent relocates it to the category's save path immediately. (**Set location** does the same thing for a one-off.) To stop it recurring: Options → Downloads → **Default Torrent Management Mode: Automatic**.
- **Teach Streamline the other path.** If the files are somewhere it should be reading from anyway, add a [path mapping](Configuration-Reference#path-mappings) — particularly when your client and Streamline mount the same volume at different roots.

Either way, the proposal re-resolves on the next monitor tick.

> That is why an unlocatable torrent waits as a proposal: auto-imported anyway, it would fail three times on a path that never existed and land in History as permanently failed.

---

## The config file cannot be created

```
error: config: config file /etc/streamline/config.yaml does not exist and cannot be created (this process runs as uid 1000, gid 1000): … permission denied
```

With no config file, Streamline writes the defaults to the `--config` path on its first start, and here it could not. The usual cause is a bind-mounted config folder Docker created itself: a missing host directory is created as `root`, and the container runs as someone else. Give the folder to the uid and gid the message names, then start again:

```bash
sudo chown -R 1000:1000 ./config      # Unraid: chown -R 99:100 /mnt/user/appdata/streamline
```

Or create the file yourself with `streamline config init --output …`, as [Installation](Installation#1-create-the-config) shows.

---

## Permission denied on import

Streamline runs as **uid/gid 1000** in the official image. If your media directories are owned by someone else, it can't write.

```bash
# Check
ls -ln /srv/data/media

# Either fix ownership
sudo chown -R 1000:1000 /srv/data

# Or run the container as the owning user
```

```yaml
services:
  streamline:
    user: "1001:1001"
```

Whatever you choose, your download client should run as the same user, or the hardlinks will be created but unreadable.

On Kubernetes this shows up as a crashloop with `unable to open database file (14)` — a root-owned RWO volume that the non-root container can't open. The chart sets `fsGroup: 1000` to handle it; if you've overridden `podSecurityContext`, put it back.

---

## I can't log in

**You never saw a password.** Streamline generated one and printed it once to standard output, on a line reading `default admin credentials`:

```bash
docker logs streamline 2>&1 | grep 'default admin'      # Docker
journalctl -u streamline | grep 'default admin'         # systemd
```

Gone from the logs? Set a new one from the command line, with the service stopped: `streamline -c /etc/streamline/config.yaml auth set-password admin@streamline.local --generate` prints a fresh password once.

**Too many failed attempts.** Two separate limits apply. The account locks after 10 failures in 15 minutes; clear it with:

```bash
streamline -c /etc/streamline/config.yaml auth unlock you@example.com
```

There's also a per-IP rate limit of 5 attempts per 15 minutes that no command clears: wait it out, or restart Streamline, which keeps it in memory.

**You've genuinely lost the admin password.** `auth.seed_admin` only acts when the user table is empty, so you can't use it to reset an existing install. Another admin can reset the password from Settings → Users; with no other admin, the `auth set-password` command above is the way back in. It works on any account, opens the database directly and revokes the account's sessions. Forgot which email the admin uses? `streamline -c … auth list --role admin` prints them.

---

## Login loops back to the login page

You log in, get redirected, and land back at the login form.

**You're behind a reverse proxy that isn't forwarding the scheme.** Streamline marks the session cookie `Secure` when it believes the connection is HTTPS, and browsers won't send a `Secure` cookie back over a connection they consider plain HTTP. If your proxy terminates TLS but doesn't tell Streamline, the cookie is set and then never returned.

Make sure your proxy sets `X-Forwarded-Proto`:

```nginx
proxy_set_header X-Forwarded-Proto $scheme;
proxy_set_header X-Forwarded-For   $proxy_add_x_forwarded_for;
proxy_set_header Host              $host;
```

Traefik and Caddy do this by default.

**Streamline ignores `X-Forwarded-*` from an untrusted peer.** Sending the header is only half of it: `server.trusted_proxies` is empty by default, which trusts nobody, so the headers are dropped and the connection still looks like plain HTTP. List the proxy itself, as narrowly as you can:

```yaml
server:
  trusted_proxies:
    - 10.42.0.7/32   # the ingress/proxy pod or host, not the client subnet
```

Naming a range clients can also occupy (a pod CIDR, `192.168.0.0/16`) makes every host in it a proxy as far as this gate is concerned.

**Clock skew.** Sessions are JWTs with time-based validity. A container clock badly out of sync will reject tokens the moment they're issued.

---

## Settings are greyed out

A banner reads *"This instance is configured externally and runs read-only."*

That's `read_only: true`. Every runtime config write is refused deliberately — config comes from your config file (or git), not the UI. The Helm chart sets it by default.

Edit your config file and restart, or set `read_only: false` if you'd rather manage things from the UI. See [GitOps and Kubernetes](GitOps-and-Kubernetes).

---

## OIDC changes do nothing

**OIDC providers are only discovered at process start.** Adding or editing one in the UI saves it, but the provider isn't live until you restart. The Settings → Single Sign-On page says so, but it's easy to miss.

Also: **a provider whose discovery fails at startup is unavailable until the next start.** If your IdP was down, or the issuer URL is wrong, its button is still on the login page but leads to a `404`. Look for `OIDC provider discovery failed; provider unavailable` in the startup logs.

The redirect URI to register at your IdP is:

```
<scheme>://<host you reached Streamline on>/auth/oidc/<id>/callback
```

where `<id>` is the provider's `id` (or `name`, its former spelling, exactly as written).

**"Invalid parameter: redirect_uri" from the IdP.** The URI Streamline sends is built per-request from the scheme and host the request arrived on, so behind a TLS-terminating proxy it comes out as `http://…` — never matching the `https://…` you registered — unless `server.trusted_proxies` names that proxy. Same fix as [Login loops back to the login page](#login-loops-back-to-the-login-page). `STREAMLINE_PUBLIC_URL` does **not** override it.

Read the failing `redirect_uri` straight out of the query string on the IdP's error page to see exactly what was sent.

---

## Torrents seed forever but upload nothing

Downloads work, the built-in engine reports torrents as **Seeding**, and upload sits at `0 B/s` with **Aggregate ↑** showing `—`. Every seeding torrent shows 0 seeds and 0 peers.

That combination — outbound fine, inbound dead — means **nothing can open a connection to you**. Your own dials build NAT state on the way out, so trackers and downloads are unaffected; incoming connections have no state to match and need an explicit forward.

Behind a commercial VPN this is the usual cause, and it has a specific trap:

- **The engine's port defaults to 42069** when `listen_port` is unset. No provider forwards that by coincidence, so a forward you set up elsewhere points at a port nothing is listening on.
- **Both halves must agree.** A forward on port X does nothing while the engine listens on 42069, and setting the port does nothing without the forward.
- **A per-session forwarded port can't live in the config file.** Providers reassign it on reconnect. Use [`torrent_listen_port`](Configuration-Reference#torrent_listen_port) for the initial bind, and have your VPN sidecar call `PUT /api/v1/torrents/listen-port` on every reassignment — no restart needed.

Check what the engine actually bound:

```bash
curl -sS -H "X-API-Key: $KEY" "$SL/api/v1/download-clients" \
  | jq '.[] | select(.client_type=="builtin") | {listen_port, port_bound, interface_bound}'
```

If `port_bound` is `42069` and `listen_port` is `0`, nothing ever told the engine which port is forwarded. If it reports the forwarded port and upload is still zero, the forward itself isn't reaching the tunnel address in `interface_bound` — verify from outside with `nc -vz <exit-ip> <port>`.

Allow **both TCP and UDP** on that port: BitTorrent uses TCP, uTP and DHT use UDP, all on the same number. A TCP-only rule looks like it half-works. Most VPN sidecars that manage forwarding open both themselves.

After a fix, give it 10–20 minutes — peers have to find you through tracker and DHT announces before they can connect.

---

## My media server doesn't notice new files

Streamline pokes Plex/Jellyfin/Emby to rescan whenever it changes your library: on import (including a bulk import of an existing folder), after a transcode, on rename, and when you delete a file or a title with its files. If nothing happens:

- **Test the connection.** Settings → Media servers → Test.
- **Check your media server can see the files.** Streamline importing successfully doesn't mean Plex has the path mounted. They're separate containers with separate mounts.
- **Look at the server's card.** Settings → Media servers shows the last rescan Streamline sent — when, whether it failed, and whether it covered just the changed folders or the whole library. Rescans are collected for 30 seconds before they are sent, so a fresh import shows up there a little later. Jellyfin and Emby then wait on their own library-monitor delay (a minute or so) before rescanning the folders they were sent; Plex starts at once.
- **Add path mappings when the server mounts the library elsewhere.** Streamline sends the changed folder by its own path; a server in another container knows it by another one (Streamline's `/srv/streamline/movies` is Plex's `/data/movies`). Without a mapping Streamline cannot find the folder among the server's libraries and rescans the whole library instead — the card then reads "whole library" after every import, and the log says so:

  ```
  INFO plex: a folder lies outside every section, rescanning the library
  WARN plex: no section matches the library path, refreshing all sections
  ```

  Add a mapping for each library root in the server's form ([Path mappings](First-Run-Setup#path-mappings)). For Plex, setting **Movie library section** and **TV library section** (**Discover**) also keeps that fallback to one section instead of all of them.

Check the log for the import itself too. A refresh that failed outright logs at WARN and never stops the import, so the file lands on disk with nothing to show for it:

```
WARN media server refresh failed  name=plex  error=...
```

**A deleted title still shows in Plex, marked unavailable.** The rescan ran; Plex only drops missing items from a library when **Settings → Library → Empty trash automatically after every scan** is on. With it off, empty the trash for that library by hand.

Failing that, media servers have their own scan schedules and will find the files eventually.

---

## A library root is offline

Streamline stores absolute paths, and to it a volume that is not mounted looks exactly like files that were deleted. So every job that touches files first asks whether the root is there at all. A root (`movies`, `series`, `music`, `ebooks`, `audiobooks`) is **offline** when it has tracked files and none of a sample of up to 20 of them, spread across the library, can be reached.

While a root is offline, nothing changes for it:

- `drift-check` and the orphan scans skip it, so no record is removed and no title goes back to wanted.
- Imports for it wait, with no attempt counted. They run as soon as it returns.
- The missing searches and RSS make no automatic grab for it. A grab you make by hand still goes through, and its import waits.
- Scheduled tag writes and transcodes for it wait. Renames, re-identify, applying album tags, deletes with files, uploads and import commits answer `409` with `code: library_offline`.

If the volume comes back, everything resumes by itself. The [health pill](#what-the-health-pill-says) turns red, **Action required**, and **Settings → Library** names the root, its path and the reason, with a way out for each case.

The log carries one `CRITICAL` line when a root goes offline and one `INFO` line when it returns. At boot, a root whose stored paths all sit under another prefix also logs:

```
CRITICAL library root does not match any stored path — held offline if those files cannot be reached
         library.root=movies library.path=/srv/streamline/movies records.total=621
```

**The files really are gone.** Choose **The files are gone** on Settings → Library, or `POST /api/v1/library/roots/{root}/accept-missing`. Streamline checks every tracked file of that root and removes only the records of those it cannot find; their titles go back to wanted. It answers `409` if the root is online by then, so a volume that returned while you were deciding loses nothing.

**A root with every file deleted by hand counts as offline too**, however few files it had, and blocks imports for that root until you accept it. The check only sees whole roots: a renamed subfolder or one dead disk of a pool is still handled file by file by `drift-check`.

**The path moved.** Fix it by re-rooting rather than re-importing. Check what the server sees:

```bash
curl -sS -H "X-API-Key: $KEY" "$SL/api/v1/library/path-migration/roots"
```

`tracked: 0` with a non-zero `total` is the divergence. Preview, then run, over the API or from Settings → Advanced:

```bash
curl -sS -X POST -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"root":"movies","from":"/mnt/media-shared/movies","to":"/srv/streamline/movies"}' \
  "$SL/api/v1/library/path-migration/preview"
```

> [!WARNING]
> Always run the `/preview` call first and check the result before dropping it to apply. Add `"move_files": true` (movies and series only) if the files also need relocating: a wrong `from`/`to` pair then moves real files. Without it Streamline expects the files to already be at the new path, rewrites the records whose file it finds there, and leaves the others as they are, counted in `skipped`. Either way the configured root moves with the migration, however many records were skipped, unless the instance is `read_only` or the root lies outside `from`. Nothing on the server remembers the old prefix, so you have to name it yourself.

**Only some files are outside the root.** `tracked` above zero but below `total` means part of the library is stored elsewhere. That is expected for files adopted where they lay, and a problem when an earlier move left rows behind on the old path. Streamline logs it at each start:

```
WARN some stored paths sit outside their configured root
     library.root=music library.path=/media/music records.outside=84 records.total=5120
```

Settings → Advanced shows the same count and unlocks **From**: enter the folder the stray files are under as From and the root as To to bring them along. Leaving From empty moves the root itself, as usual.

The `downloads` root is the softer case: nothing prunes download records on
drift, so its warning reads `downloads cannot import` instead — the risk is
in-flight downloads failing to import, not data loss. Only live rows
(downloading, importing, held, pending adoption proposals) count toward it;
finished history can't hold the warning on after the root legitimately moved.

---

## A title says "Missing from disk"

The drift check cannot find its file. A folder may have been renamed or a disk may have died. Nothing has been removed or downloaded: the record stays and the title stays available until `library.missing_file_redownload_after` has passed (default 7 days).

**Settings → Library** lists every such file, with the root it belongs to and when it will be downloaded again.

- **The file was moved by accident:** put it back at the same path. The next drift check heals the record.
- **The file moved for good:** a movie's new path is adopted by the next orphan scan and the old record goes once it is confirmed missing, with no download. A show folder, an album or a book goes through the import review.
- **You deleted it on purpose:** press **Forget**. The record goes and the movie, episode, album or book slot stops being monitored, so it is not downloaded again. Turn monitoring back on from its page if you change your mind. A file found back on disk keeps its record. **Forget all** leaves the files of an offline library root alone and says so, and forgets the rest.
- **You want it back now:** an import without replace fills a missing file, so a manual search and grab works straight away.

While a file is missing, nothing tries to tag, transcode, probe or rename it, and the OPDS extension stops offering it. Stats file counts leave it out, but title counts still count the title as available.

## Music and books

**"The metadata provider is limiting requests" on a music search or add.** MusicBrainz allows one request a second, and when it is shedding load it refuses even that. Streamline answers `429` with a retry time and does not retry on its own; wait and search again. Background work (filling in tracks and credits, covers for search tiles) pauses for as long as MusicBrainz asked, so your own searches go first. The warning in the log names MusicBrainz's rate-limit zone: `global` means MusicBrainz is limiting everyone, not you. If this is constant, a [self-hosted MusicBrainz mirror](Configuration-Reference#metadata) (`metadata.musicbrainz_url`, with `metadata.musicbrainz_interval` lowered or `0s`) removes the limit. *MusicBrainz is not answering; try again shortly.* is another case: MusicBrainz, or your mirror, could not serve the request (`musicbrainz unavailable` in the log), and nothing is paused for it.

**"No Hardcover API key is set" or "Hardcover rejected the API key" on Books.** Book search, add, refresh, request approval and book import scans all need `metadata.hardcover_api_key`. The first means no key is set; the second means Hardcover answered `401` to the one you set — make a new token on Hardcover and set it again on Settings → Metadata, then restart. A `429` from Hardcover is its own limit (60 requests a minute, 5,000 a day, with 500 held back for adds); see [Hardcover limits](Music-and-Books#hardcover-limits).

**An app cannot search new music by genre.** That search needs `metadata.listenbrainz_token` in the config file; without it the Subsonic extension does not offer it. With a token, *answered with a browser check instead of data* in the log means ListenBrainz took Streamline for a scraper: nothing is remembered, so try the genre again later, and avoid opening many genres in a row. *listenbrainz token rejected* means the token is wrong or was reset: copy it again from your [ListenBrainz settings](https://listenbrainz.org/settings/) and restart.

**An album is marked Failed.** The import refused the download and the reason is on the album's panel. The usual one is a release that turned out to be one audio file per disc with a `.cue` sheet, which Streamline does not split. A failed album is not searched again automatically, so the same release is not grabbed twice: pick another with *Manual search*, or retry the download from History once the cause is fixed.

**Music files keep their old tags.** Check the album's Tags panel. A file a torrent is still seeding is never written; under the default *Wait* it is tagged once the torrent is removed from its client (a paused torrent still counts as listed). A file marked failed with an ownership reason belongs to a user or group Streamline cannot give the rewritten copy, so it was left untouched: run Streamline as the library's owner, then *Write tags now*. And with *Writing tags* set to *Off*, or an adopted album whose *Keep these files in step* is off, nothing is written by design. See [Tags and artwork](Music-and-Books#tags-and-artwork).

---

## Database is locked

Streamline uses SQLite, which allows exactly one writer.

**You're running more than one replica.** Don't. `replicaCount` must stay 1.

**Two processes share one data directory.** An old service still running, or a stray container.

**Your data directory is on a network filesystem.** SQLite locking over NFS or SMB is unreliable and will corrupt your database. Put `data_dir` on local storage. Your *media* can live on the network; your database can't.

The database is `<data_dir>/streamline.db`, accompanied by `-wal` and `-shm` files. If you ever copy it, copy all three — or use `streamline backup`, which writes one consistent file ([Backups](GitOps-and-Kubernetes#backups)).

---

## Slow start or restarts during boot

Boot first reads the files it would otherwise read a page at a time into the page cache: the database and its WAL, and the built-in engine's piece completion (`.streamline-session/.torrent.bolt.db` in its download directory). Then it opens and migrates the database. The built-in engine's torrents are re-added in the background, and `torrent sessions restored` is logged once they are. The log shows `reading boot files into the page cache` with their size, then `boot files read into the page cache` with how long it took. On local disks it takes a moment. On network storage it runs at the storage's throughput, about 24 s for a 130 MB database on a Ceph RBD volume reached over a WAN, and it saves much more than that: on such storage each cold page read is a round trip, and on CephFS each one also pulls a whole readahead window. The read stops after 2 minutes (`timed_out=true`); what it read by then stays cached. Keep the database itself on a block volume (Ceph RBD, EBS, iSCSI), not a network filesystem: see [Database is locked](#database-is-locked).

On Kubernetes, give boot a startup allowance or liveness kills the pod mid-boot. The Helm chart has a `startupProbe` from 3.1.0 (5 minutes by default); raise `startupProbe.failureThreshold` if the read or a migration needs longer.

---

## Won't start: backup before migrating failed

A new version backs the database up into `<data_dir>/backups` before updating it, and refuses to update it when that fails. Nothing was changed: the log line names the cause, which is nearly always a full disk.

- **Free space** on the volume holding `data_dir` — the backup needs about as much as the database itself. Old backups in `<data_dir>/backups` can go; lowering `backup.retention.*` keeps fewer from now on.
- **Permissions**: Streamline's user must be able to create `<data_dir>/backups`.
- For a database too large to copy on every upgrade, set `backup.pre_migration: false` and take your own backup before each update.

---

## Where the logs are

Docker: `docker compose logs -f streamline`. systemd: `journalctl -u streamline -f`. Kubernetes: `kubectl logs -n streamline deploy/streamline-streamline -f` (`deploy/<release>-streamline`).

Turn up the detail:

```yaml
log:
  app:
    level: debug
```

For a full treatment — file output, rotation, JSON, and OpenTelemetry — see [Observability and Logging](Observability-and-Logging).

---

## Filing a good bug report

[Open an issue](https://github.com/datahearth/streamline/issues) with:

- Version and build info — **Settings → General** shows it, and it's there for exactly this reason
- How you're running it (Docker / binary / Helm) and on what
- Your config with secrets removed
- The relevant log lines, at `debug` if you can

Validate your config before reporting a startup failure — it often answers the question outright:

```bash
streamline config validate --config /etc/streamline/config.yaml
```

Found a **security** vulnerability? Don't open an issue — follow [SECURITY.md](https://github.com/datahearth/streamline/blob/main/SECURITY.md).
