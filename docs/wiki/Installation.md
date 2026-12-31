# Installation

Streamline is a single binary with no external dependencies — no database server, no runtime, no CGO. Pick whichever install method matches how you already run things.

A few features are gated behind two binaries from the FFmpeg suite, `ffprobe` and `ffmpeg`. Each is an opt-in extra on its own and never a requirement. Without `ffprobe`, Streamline runs the same but has no media info, no import verification and no transcoding. Without `ffmpeg`, it has no transcoding. See [Optional: ffmpeg and ffprobe](#optional-ffmpeg-and-ffprobe).

## Which install method?

| Method | Pick this if… |
| --- | --- |
| [Docker Compose](#docker-compose) | You want the simplest self-hosted setup, with ffmpeg included out of the box |
| [Plain binary](#plain-binary) | You'd rather not run a container, or your hardware doesn't suit one |
| [Unraid](#unraid) | You run Unraid: there is a template for its Docker page |
| [Synology, TrueNAS](#synology-truenas) | You run one of these NAS OSes and prefer its own Docker UI |
| [Proxmox VE (LXC)](Proxmox) | You run Proxmox and want Streamline in its own LXC container, without Docker |
| [Kubernetes / Helm](#kubernetes--helm) | You already run Kubernetes and want a GitOps-style, declarative deploy |
| [NixOS / Nix](NixOS) | You run NixOS, or want the service declared in a flake |

- [Before you start: the folder rule](#before-you-start-the-folder-rule)
- [Docker Compose](#docker-compose) — recommended for most people
- [Plain binary](#plain-binary)
- [Unraid](#unraid)
- [Synology, TrueNAS](#synology-truenas)
- [Proxmox VE (LXC)](Proxmox) — install script, media mounts, ID mapping, GPU passthrough
- [Kubernetes / Helm](#kubernetes--helm)
- [NixOS / Nix](NixOS) — package, NixOS module and home-manager module
- [Optional: ffmpeg and ffprobe](#optional-ffmpeg-and-ffprobe)
- [Upgrading](#upgrading)
- [Install as an app](#install-as-an-app)
- [Verifying what you downloaded](#verifying-what-you-downloaded)

---

## Before you start: the folder rule

This is the single most common setup mistake, so it goes first. Streamline needs two directories:

- **Downloads** — where your torrent client puts finished files
- **Media** — where your organised library lives, the folder Plex/Jellyfin/Emby reads

By default Streamline **hardlinks** files from downloads into media. A hardlink is a second name for the same data on disk: the file appears in both places but occupies space once, and your torrent client can keep seeding the original untouched.

> [!IMPORTANT]
> Hardlinks only work **within one filesystem**. If downloads and media are on different disks, different volumes, or mounted into the container as two unrelated paths, hardlinking fails and Streamline errors out rather than silently doubling your disk usage. **Mount one parent directory, not two children.**

Do this:

```yaml
volumes:
  - /srv/data:/data-root          # contains both media/ and downloads/
```

Not this:

```yaml
volumes:
  - /srv/data/media:/media        # ✗ two separate mounts — different
  - /srv/data/downloads:/downloads # ✗ filesystems as far as the container knows
```

> [!WARNING]
> Your torrent client needs the *same* layout mounted at the *same* paths. If they don't match, the paths it reports won't resolve inside Streamline's container, and imports silently break.

If you genuinely can't put them on one filesystem, set `library.import_mode` to `copy` (keeps the torrent seeding, uses double the space) or `move` (saves space, kills seeding). See the [Configuration Reference](Configuration-Reference#library).

---

## Docker Compose

The image is self-contained: Streamline plus static `ffmpeg` and `ffprobe` binaries in `/usr/local/bin`, so the [optional media features](#optional-ffmpeg-and-ffprobe) work out of the box with no extra config and no second container.

### 1. Create the config

```bash
mkdir -p config data
docker run --rm -v "$PWD/config:/etc/streamline" \
  ghcr.io/datahearth/streamline:latest \
  config init --output /etc/streamline/config.yaml
```

This writes a config file with every key at its default. You'll edit it in [First-Run Setup](First-Run-Setup).

You can also skip this step: when the file `--config` names does not exist, Streamline writes the same defaults there on its first start, as long as the directory is writable by the container's user (uid 1000 in the official image). The default library folders (`/media/movies` and friends) are not writable by that user, though, so that first start then stops on `create library path …: permission denied` until you set them — in the file, or as `STREAMLINE_LIBRARY__MOVIE_PATH`-style variables, which are written into the file when it is created. Doing this step first lets you edit the file before anything reads it.

### 2. Write `compose.yaml`

```yaml
services:
  streamline:
    image: ghcr.io/datahearth/streamline:latest
    container_name: streamline
    restart: unless-stopped
    ports:
      - "8080:8080"
    volumes:
      - ./data:/data
      - ./config:/etc/streamline
      # One mount covering both media and downloads — see the folder rule above.
      - /srv/data:/srv/data
```

Then tell Streamline where things live, in `config/config.yaml`:

```yaml
library:
  movie_path: /srv/data/media/movies
  series_path: /srv/data/media/series
  music_path: /srv/data/media/music
  ebook_path: /srv/data/media/books
  audiobook_path: /srv/data/media/audiobooks
  download_path: /srv/data/downloads
```

Set the music and book roots even if you start with films only: their defaults (`/media/music`, `/media/books`, `/media/audiobooks`) only suit a share mounted at `/media`. Earlier releases defaulted them to `/data/music`, `/data/books` and `/data/audiobooks`, inside the container's `/data` volume beside the database; a config file written by Streamline names its roots, so an existing instance stays where it is.

### 3. Start it

```bash
docker compose up -d
docker compose logs -f streamline
```

Open <http://localhost:8080>.

> [!IMPORTANT]
> Mounting the config read-only? `:ro` is safe for a GitOps-style deploy, but Streamline writes a few generated values back on first boot (session signing secret, Plex client ID). With a read-only mount you must supply those yourself — see [GitOps and Kubernetes](GitOps-and-Kubernetes).

### Image tags

| Default image | [VAAPI image](#hardware-encoding-vaapi) | What it tracks |
| --- | --- | --- |
| `latest` | `latest-vaapi` | Most recent stable release |
| `X.Y.Z` | `X.Y.Z-vaapi` | One release (no `v`: release `v4.0.0` is image `4.0.0`) |
| `X.Y`, `X` | `X.Y-vaapi`, `X-vaapi` | Most recent stable release of that minor or major line |
| `main` | `main-vaapi` | Every push to `main`: expect breakage |
| `sha-<short>` | `sha-<short>-vaapi` | An exact commit of `main`, or the commit of a release |

> [!TIP]
> Pin to `X.Y.Z` or at least `X.Y` for anything you care about.

#### Trying a pull request

Every open pull request opened from a branch of this repository gets an image in a separate package, `ghcr.io/datahearth/streamline-pr`, rebuilt on each push. It is `linux/amd64` only, and unsigned. For PR 159 at commit `3e5928c`:

| Tag | What it tracks |
| --- | --- |
| `pr-159`, `pr-159-vaapi` | The PR's latest push |
| `pr-159-3e5928c`, `pr-159-3e5928c-vaapi` | That commit |

The run's summary under the PR's checks lists the tags. A PR changing nothing that goes into the image (docs, the chart, CI) gets none, and so does a pull request from a fork or a Renovate update.

> [!WARNING]
> These tags are temporary. They are deleted when the PR closes, merged or not, so a deployment left on one fails at its next image pull. Switch it back to a release tag first.

### Hardware encoding (VAAPI)

The [transcoder](Quality-Profiles-and-Custom-Formats#transcoding-a-profiles-files) can encode on an Intel or AMD GPU through VAAPI instead of the CPU. **The default image cannot do this**: its `ffmpeg` is a static build with no libva, and passing a GPU into it changes nothing. Every release also publishes a second image with a `-vaapi` tag suffix, built on [linuxserver's ffmpeg image](https://github.com/linuxserver/docker-ffmpeg) (ffmpeg 9, ~1.2 GB), for exactly this case — no Debian, Ubuntu or Alpine ffmpeg package is built with `libvmaf`, so this is also the only image where [`transcoding.verify.min_vmaf`](Configuration-Reference#transcoding) is actually enforced rather than silently skipped, and it carries `av1_vaapi` alongside the h264/hevc encoders.

<details>
<summary>Enabling VAAPI in a container, on Kubernetes, or bare metal</summary>

It is not distroless, and it is the image to run if you want hardware encoding in a container.

The container needs the render node and the host group that owns it:

```bash
docker run ... \
  --device /dev/dri/renderD128 \
  --group-add "$(stat -c %g /dev/dri/renderD128)" \
  ghcr.io/datahearth/streamline:X.Y.Z-vaapi
```

Or in `compose.yaml`:

```yaml
services:
  streamline:
    image: ghcr.io/datahearth/streamline:X.Y.Z-vaapi
    devices:
      - /dev/dri/renderD128:/dev/dri/renderD128
    group_add:
      - "989"   # the gid of /dev/dri/renderD128 on the host: stat -c %g /dev/dri/renderD128
```

With the Helm chart, set `hwAccel.enabled: true` and pick the `-vaapi` image tag. The chart requests the GPU through a device plugin rather than a hostPath or a privileged pod, so the cluster needs one installed: `hwAccel.resourceName` defaults to `gpu.intel.com/i915` and is `amd.com/gpu` for AMD's plugin. `hwAccel.device` is the node inside the pod (default `/dev/dri/renderD128`), and `hwAccel.supplementalGroups` is the list of `video`/`render` gids to grant, which depends on the host distribution.

Then set `transcoding.hw_accel` (default `auto`, so usually nothing to do) and `transcoding.hw_device` if your node is not `renderD128`. Settings → Transcoding reports whether the device answered. Set it to `vaapi` instead of `auto` when the CPU is not an acceptable fallback — on a memory-capped container, say: jobs then wait an hour and re-probe rather than encoding in software. A bare-metal install needs no image at all: any ffmpeg with VAAPI on `$PATH` or in `ffmpeg.path` will do. See [Configuration Reference](Configuration-Reference#transcoding) for the two keys.

</details>

---

## Plain binary

Requires nothing but the binary itself — no runtime, no database server, and no ffmpeg unless you want the [optional extras](#optional-ffmpeg-and-ffprobe). Grab it from the [Releases page](https://github.com/datahearth/streamline/releases/latest) — Linux, macOS and Windows, amd64 and arm64.

```bash
# Linux amd64 — substitute the real version number
curl -fsSL -o streamline.tar.gz \
  https://github.com/datahearth/streamline/releases/latest/download/streamline_<version>_linux_amd64.tar.gz
tar xzf streamline.tar.gz

mkdir -p ~/.config/streamline
cp config.example.yaml ~/.config/streamline/config.yaml
# edit data_dir and the library.*_path keys to folders you can write, then:
./streamline --config ~/.config/streamline/config.yaml
```

Each archive ships a `config.example.yaml` with every key at its default value. The defaults file movies under `/media/movies` and series under `/media/series`, which an ordinary user cannot create: without your own paths the binary exits with `create library path /media/movies: … permission denied`.

### Running it as a service (systemd)

```ini
# /etc/systemd/system/streamline.service
[Unit]
Description=Streamline
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
User=streamline
Group=streamline
ExecStart=/opt/streamline/streamline --config /etc/streamline/config.yaml
Restart=on-failure
RestartSec=5

[Install]
WantedBy=multi-user.target
```

```bash
sudo useradd --system --home /var/lib/streamline --shell /usr/sbin/nologin streamline
sudo install -D -m 0755 streamline /opt/streamline/streamline
# Both owned by the service user: the config is written back to (the generated
# session secret, every save from Settings), and is created on first start if missing.
sudo install -d -o streamline -g streamline -m 0750 /var/lib/streamline /etc/streamline
sudo -u streamline /opt/streamline/streamline config init --output /etc/streamline/config.yaml
# edit /etc/streamline/config.yaml: data_dir: /var/lib/streamline, and every
# library.*_path to folders the streamline user can write
sudo systemctl enable --now streamline
sudo journalctl -u streamline -f
```

The admin password is printed once to the journal on the first start; `journalctl -u streamline | grep 'default admin'` finds it.

---

## Unraid

Install from the template, which fills in everything below:

```bash
wget -O /boot/config/plugins/dockerMan/templates-user/my-streamline.xml \
  https://raw.githubusercontent.com/DataHearth/streamline/main/deploy/unraid/streamline.xml
```

Then **Docker → Add Container → Template → streamline**, check the paths and **Apply**. It is not in Community Applications yet; once it is, searching for *Streamline* there installs the same template.

| Template field | Default | What it is |
| --- | --- | --- |
| Web UI port | `8080` | Web UI, REST API and any [extension](Extensions) mounts |
| Data share | `/mnt/user/data` → `/mnt/user/data` | **One** share holding both downloads and media, at the same path inside the container — the folder rule above applies with full force, and Unraid users hit it constantly |
| Config | `/mnt/user/appdata/streamline/config` → `/etc/streamline` | `config.yaml`, written with the defaults on first start |
| App data | `/mnt/user/appdata/streamline/data` → `/data` | Database, poster cache, built-in torrent state — back this up |
| Download, Movies, TV, Music, Ebooks, Audiobooks folders | `/mnt/user/data/downloads`, `/mnt/user/data/media/…` | The library folders, as `STREAMLINE_LIBRARY__*_PATH` variables |
| Extra parameters | `--user 99:100` | Runs as `nobody:users`, who owns Unraid's shares and appdata |

On first start Streamline writes `config.yaml` into the Config folder, with the folders from the template already in it, and creates the admin account `admin@streamline.local` with a generated password, printed **once** in the container's log: **Docker → streamline → Logs**, the line reading `default admin credentials` (or `docker logs streamline 2>&1 | grep 'default admin'` in the terminal). Log in and continue with [First-Run Setup](First-Run-Setup). Metadata keys and the rest are edited in that file or in the web UI; the library folders are fixed by the template, so change them there.

Map the share identically in your torrent client's container, and point its `streamline` category at the Download folder.

> [!NOTE]
> **Permission denied on first start?** A folder Docker had to create itself belongs to `root`, and the container runs as `99:100`. Fix it once from the Unraid terminal: `chown -R 99:100 /mnt/user/appdata/streamline`.

**Hardware transcoding.** Switch the repository to `ghcr.io/datahearth/streamline:latest-vaapi`, add `/dev/dri` as a device, and add `--group-add <gid>` to Extra parameters with the group of the render node (`stat -c %g /dev/dri/renderD128` in the Unraid terminal). See [Hardware encoding](#hardware-encoding-vaapi).

---

## Synology, TrueNAS

There's no first-party app-store package for these yet — you install the Docker image through whatever container UI your NAS provides.

<details>
<summary>Settings translation table and per-NAS notes</summary>

The settings translate like this:

| Field in your NAS's Docker UI | Value |
| --- | --- |
| Repository / Image | `ghcr.io/datahearth/streamline:latest` |
| Port | `8080` → `8080` |
| Volume: config | host `…/streamline/config` → container `/etc/streamline` |
| Volume: data | host `…/streamline/data` → container `/data` |
| Volume: media + downloads | **one** host share (e.g. `/volume1/data`) → same path in container |
| Restart policy | Unless stopped |

Set the container path identical to the host path so paths reported by your torrent client resolve unchanged.

**Synology specifics.** Container Manager (or Docker on older DSM) works fine. Create one shared folder holding both `media` and `downloads` subfolders. Note that Synology's Btrfs shares do support hardlinks, but only within a single shared folder — across two shared folders they'll fail.

**TrueNAS SCALE specifics.** Use the Apps custom-app flow with the same mounts. Releases before 24.10 run their apps on Kubernetes, where the [Helm chart](#kubernetes--helm) installs directly.

You don't need to create a config file first: on its first start Streamline writes the defaults to `config/config.yaml`. Give it the six library folders as environment variables on that first start — `STREAMLINE_LIBRARY__DOWNLOAD_PATH`, `…__MOVIE_PATH`, `…__SERIES_PATH`, `…__MUSIC_PATH`, `…__EBOOK_PATH`, `…__AUDIOBOOK_PATH`, all under the shared folder — and they are written into the file; without them it writes the file and stops on `create library path /media/movies: permission denied` until you set them there. The container runs as uid/gid 1000, so the host folders must be writable by that user, or set the container's user to the one owning your share.

</details>

---

## Kubernetes / Helm

```bash
helm install streamline oci://ghcr.io/datahearth/charts/streamline \
  --namespace streamline --create-namespace \
  --set image.tag=X.Y.Z
```

Pin a chart version with `--version X.Y.Z`.

**`image.tag` is required** (chart 2.0.0+, see [Upgrading](Upgrading#helm-chart-200)): the chart never picks a Streamline version for you — you choose the app release to deploy and bump it yourself to upgrade. Installing without it fails with `image.tag is required`. App releases are tagged `vX.Y.Z` (the image tag is `X.Y.Z`), chart releases `chart-vX.Y.Z`. To pin the exact image, append its digest: `image.tag=X.Y.Z@sha256:<digest>`.

The chart is versioned **independently** of Streamline itself: a chart fix ships without an app release and vice versa. `--version` selects the chart; `image.tag` selects the app.

Two things about the chart that surprise people:

- **`replicaCount` is 1 and must stay 1.** Streamline stores state in SQLite, which is a single-writer database. A second replica will corrupt it.
- **The chart defaults to `read_only: true`.** Config changes flow through git, not the web UI; the settings pages will reject writes. This is deliberate for declarative deploys — see [GitOps and Kubernetes](GitOps-and-Kubernetes) for the full treatment, including how to supply the secrets the app would normally generate for itself.

---

## Optional: ffmpeg and ffprobe

Streamline runs perfectly well with no `ffmpeg` or `ffprobe` anywhere on the machine. The two are
found separately and each is optional on its own: `ffprobe` *reads* files, `ffmpeg` *writes* them.
These features are gated behind them, and only these:

| Feature | Needs | What you lose without it |
| --- | --- |
| **Media info** | `ffprobe` | Resolution, codecs, duration, channels, bitrate and stream languages on files and episodes. The rest of the page is unaffected |
| **Import verification** | `ffprobe` | Downloads are imported on the strength of the release name alone. With ffprobe, a file whose real resolution, duration or codec contradicts the claim is *held* for you to resolve instead of landing in your library |
| **Scoring a file you already have** | `ffprobe` | The `audio_tracks`, `audio_language` and `subtitle_language` conditions are answerable only from a probe. Without one they are unanswerable for a file on disk, so automatic upgrades compare the two sides on the parsed release name alone — see [What a file can be scored on](Quality-Profiles-and-Custom-Formats#what-a-file-can-be-scored-on) |
| **Measured music and audiobook quality** | `ffprobe` | An imported album's real tier (a "FLAC" that is a 128k transcode) and an audiobook's real bit rate are checked against the profile only when they can be measured; the import review shows a file's extension instead of `FLAC 24/96` |
| **[Transcoding](Quality-Profiles-and-Custom-Formats#transcoding-a-profiles-files)** | `ffmpeg` + `ffprobe` | Every job reads its source and checks its output with `ffprobe`. With either one missing the transcode worker stays idle and **Scan library** refuses |
| **WAV music releases** | `ffmpeg` + `ffprobe` | A WAV release is rejected at search and a WAV upload is refused. With both, its files are [converted to FLAC](Music-and-Books#wav-releases) as they are imported |

Everything else — searching, grabbing, importing, renaming, requests, notifications — works
identically either way. A missing binary is a **graceful degrade, never a boot error**: nothing
fails, nothing is retried forever, and imports fall back to filename parsing without `ffprobe`.

**Where the binaries come from:**

- **Docker / Helm** — already there, nothing to do. The official image copies static `ffmpeg` and
  `ffprobe` binaries into `/usr/local/bin` from a digest-pinned
  [`mwader/static-ffmpeg`](https://hub.docker.com/r/mwader/static-ffmpeg) stage, so the default
  `ffmpeg.path: ""` finds them on `$PATH`
- **Plain binary / from source** — install them however your OS does. The `ffmpeg` package of most
  package managers carries both binaries (`apt install ffmpeg`, `brew install ffmpeg`,
  `pacman -S ffmpeg`, …). Or drop the two static binaries in a directory of your choosing. Either one
  alone works too: just `ffprobe` gives you every read-side feature

**Turning it off, or pointing it elsewhere** — two keys, both in [Configuration
Reference](Configuration-Reference#ffmpeg):

```yaml
ffmpeg:
  enabled: true    # false switches off probing and transcoding; runtime-editable
  path: ""         # a DIRECTORY holding ffmpeg/ffprobe. Empty resolves via $PATH. Read at boot
```

If probing is enabled but ffprobe can't be found, `GET /api/v1/system/info` returns
`ffmpeg_warn: true`, Settings → General shows a notice, and the [health pill](Troubleshooting#what-the-health-pill-says) lists it under **Needs attention**.
That's the signal that `path` is wrong or the binaries aren't installed. With `enabled: false` the
key is absent: you opted out, so it isn't a warning.

A missing `ffmpeg` with `ffprobe` present raises no such warning, since everything on the read side
works. It shows up in three places instead: the boot log line `transcoding worker idle: needs both
ffmpeg and ffprobe` (its `ffmpeg.found` and `ffprobe.found` name the missing one), the missing
`version` on Settings → Media probe (`GET /api/v1/config/ffmpeg`), and **Scan library** on the
Transcoding page answering `409`.

---

## Upgrading

Install the new version and start it: it updates the database on its own at boot, and backs it up into `<data_dir>/backups` first ([Backups](GitOps-and-Kubernetes#backups)). If that backup cannot be written — a full disk, most often — it refuses to update the database and stops, with the reason in its log.

The update only goes forward. An older version will not start on a database a newer one has updated (it logs `no migration found for version …`); nothing is changed, but to go back you stop Streamline, restore the backup taken before the update with the older version (`streamline restore <file>`, see [Backups](GitOps-and-Kubernetes#backups)), and lose whatever happened since.

Some releases need a step from you, such as a renamed key or a default that changed. [Upgrading](Upgrading) lists them by version: read every section between the one you run and the one you install.

---

## Install as an app

[![Streamline on a phone](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/mobile.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/mobile.png)

Streamline ships a web-app manifest, so the browser can pin it to a home screen and open it full-screen without browser chrome. Nothing runs offline: it is the same web UI, just without the address bar.

- **Android / desktop Chrome and Edge** — open Streamline, then use the browser's install prompt (the icon in the address bar, or the browser menu → *Install app*).
- **iOS Safari** — Safari never prompts. Tap *Share* → *Add to Home Screen*.

The installed app uses the same session cookie as the tab, so a login in one is a login in both. If you sign in through OIDC, see the [standalone note](Authentication-and-SSO#oidc-from-an-installed-app) on the Authentication page.

---

## Verifying what you downloaded

Every release artefact is signed. If you care about supply-chain integrity, verify before running.

**Binaries.** `checksums.txt` is signed with [cosign](https://github.com/sigstore/cosign) (keyless, via GitHub OIDC). Verify the signature first, then the hashes:

```bash
curl -fsSL -O https://github.com/datahearth/streamline/releases/latest/download/checksums.txt
curl -fsSL -O https://github.com/datahearth/streamline/releases/latest/download/checksums.txt.bundle

cosign verify-blob checksums.txt --bundle checksums.txt.bundle \
  --certificate-identity-regexp="https://github.com/DataHearth/streamline/.github/workflows/release.yaml@.*" \
  --certificate-oidc-issuer=https://token.actions.githubusercontent.com

sha256sum -c checksums.txt --ignore-missing
```

**Images.** Signed in cosign's bundle format, which takes cosign 3 or later to read (cosign 2 reports `no signatures found`):

```bash
cosign verify ghcr.io/datahearth/streamline:latest \
  --certificate-identity-regexp="https://github.com/DataHearth/streamline/.github/workflows/image.yaml@.*" \
  --certificate-oidc-issuer=https://token.actions.githubusercontent.com
```

**SBOMs.** Each archive ships an SPDX SBOM alongside it (`<archive>.sbom.spdx.json`); images carry theirs as a cosign attestation:

```bash
cosign download attestation ghcr.io/datahearth/streamline:latest \
  --predicate-type=https://spdx.dev/Document
```

Every image push is also scanned by [grype](https://github.com/anchore/grype) before it is tagged: a fixable vulnerability of severity high or above leaves the image untagged and fails the run. The report is attached to the Image workflow run and shown in its summary.

---

**Next:** [First-Run Setup](First-Run-Setup) — logging in and connecting your indexers and download client.
