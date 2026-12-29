# GitOps and Kubernetes

Running Streamline declaratively: config from git, secrets from your secret store, nothing mutated at runtime.

```mermaid
flowchart LR
  V[values.yaml] --> CM[ConfigMap: config.yaml]
  V --> ENV[Secret: env vars]
  V --> SF[Secret: mounted files]
  CM --> Pod[streamline pod]
  ENV --> Pod
  SF --> Pod
  Pod --> RO{read_only: true}
  RO -->|blocks| UI[Settings UI writes]
```

- [Read-only mode](#read-only-mode)
- [The Helm chart](#the-helm-chart)
- [Storage layout](#storage-layout)
- [Secrets](#secrets)
- [Ingress and public URL](#ingress-and-public-url)
- [Library path migration](#library-path-migration)
- [Backups](#backups)

---

## Read-only mode

```yaml
read_only: true
```

Every runtime config write — `config.Update` — is refused with `ErrReadOnly`. The Settings pages render with a banner (*"This instance is configured externally and runs read-only. Editing controls are disabled."*) and their controls disabled; the corresponding API calls return an error rather than silently no-op'ing.

This is the right posture when your config file comes from git: without it, a change made in the UI is written to a file your next reconcile overwrites, so the change silently vanishes. Read-only mode turns that silent loss into an upfront refusal.

The Helm chart sets `read_only: true` by default.

### What you must supply yourself

Two values are normally generated on first boot and persisted back into the config, the session secret and the Plex client id; the seed admin's password is generated and only printed. With read-only mode there's nowhere to persist the first two, so supply all three yourself:

| Value | Consequence of omitting it |
| --- | --- |
| **`auth.session_secret`** | Falls back to an ephemeral secret regenerated at every start — every user is logged out on every restart and every pod reschedule |
| **`media_server.plex_client_id`** | A new client identity per restart; Plex sees a new device each time |
| **`auth.seed_admin.password`** | With `seed_admin.email` unset, a generated password for `admin@streamline.local` is printed once to the pod's stdout (`kubectl logs … \| grep 'default admin'`) and never persisted. With an email of your own and no password, no admin is created at all |

> [!WARNING]
> `auth.session_secret` is the one that will actually bite you — it's the row above, but easy to skip past in a table. Generate one and store it:

```bash
openssl rand -hex 32
```

```yaml
secrets:
  STREAMLINE_AUTH__SESSION_SECRET: "..."
```

Also note: **`registration_mode`, `session_ttl`, schedule intervals, indexers, download clients, media servers, extensions and every quality-profile family (movie/series, music, book) all become file-only** under read-only mode. Every change is a commit. Per-title state lives in the database, not the config, so adding titles, monitoring, requests, users and API keys keep working.

---

## The Helm chart

```bash
helm install streamline oci://ghcr.io/datahearth/charts/streamline \
  --namespace streamline --create-namespace \
  --version X.Y.Z -f values.yaml
```

The chart versions independently of the app: `--version` selects the *chart*, and `image.tag` (**required** since chart 2.0.0) selects the app — the chart has no default, so your values file pins the exact Streamline version and upgrades are an explicit `image.tag` bump in git. App releases are tagged `vX.Y.Z`, chart releases `chart-vX.Y.Z`.

### Non-negotiables

**`replicaCount: 1`.** SQLite is a single-writer database. A second replica corrupts it. There is no HA story; scale vertically.

**`podSecurityContext`.** The image runs as uid/gid 1000. The chart sets:

```yaml
podSecurityContext:
  runAsUser: 1000
  runAsGroup: 1000
  fsGroup: 1000
  runAsNonRoot: true
```

> [!IMPORTANT]
> `fsGroup` is what makes a root-owned RWO PVC (Ceph RBD, for instance) group-writable. Drop it and the pod crashloops on `unable to open database file (14)`.

**`server.port` must equal `service.port`.** Probes and the container port both target it.

**Every path the app writes must be on a mounted volume.** The container's root filesystem is read-only, so the chart refuses to render when `config.data_dir`, `config.library.movie_path` or `series_path`, an enabled built-in client's `download_dir` or an absolute log output falls outside the data PVC and the library volumes, or on `/tmp`. Paths set through `extraEnv` or `secrets` are not checked.

**Give boot a startup allowance.** `/health` answers once boot is wired (the database read, opened and migrated, then every service, the built-in torrent engine included), which on a large database and slow storage can take minutes. The chart's `startupProbe` (from chart 3.1.0) holds liveness off for `startupProbe.periodSeconds` × `startupProbe.failureThreshold`, 5 minutes by default; raise `failureThreshold` if a boot needs longer. See [Slow start or restarts during boot](Troubleshooting#slow-start-or-restarts-during-boot).

### The config block

`values.yaml`'s `config:` is rendered into `/etc/streamline/config.yaml`. The chart deliberately carries **only keys that deviate from the binary's built-in defaults**, so it can't silently drift from them:

```yaml
config:
  data_dir: /data          # the binary default ./data is relative — must pin to the PVC
  read_only: true
  server:
    port: 8080
  log:
    app:
      format: json
  otel:
    endpoint: ""           # auto-set when observability.enabled; http:// also sets insecure
```

Add any other key and koanf merges it over the defaults. Check your result before rolling it out:

```bash
helm template streamline ... --show-only templates/configmap.yaml \
  | yq '.data."config.yaml"' | STREAMLINE_DATA_DIR="$(mktemp -d)" streamline config validate
```

Validation creates `data_dir` and reads every `*_file` the config names, so override `data_dir` as above, and expect an error for secret files that only exist in the pod.

---

## Storage layout

### Data

```yaml
persistence:
  enabled: true
  size: 5Gi
  storageClass: ""
  accessMode: ReadWriteOnce
```

Holds the SQLite database and cached posters.

> [!WARNING]
> Keep it on local or block storage. SQLite locking over NFS or SMB is unreliable and will corrupt the database.

### Library

The chart defaults to **one shared volume mounted once**, which is what makes hardlinking work:

```yaml
library:
  shared:
    enabled: true
    mountPath: /srv
    size: 50Gi
```

The chart then points `config.library` at conventional subdirectories: `<mountPath>/media/movies`, `<mountPath>/media/series`, `<mountPath>/media/music`, `<mountPath>/media/books`, `<mountPath>/media/audiobooks` and `<mountPath>/downloads`. Set any of those keys explicitly if you want a different layout and the chart leaves it alone. With separate `library.media` and `library.downloads` volumes instead, the music and book roots default to `<media.mountPath>/music`, `/books` and `/audiobooks`.

> [!WARNING]
> **Upgrading from chart 2.4.0 or older:** those versions left the music and book roots at the binary's defaults of the time, `/data/music`, `/data/books` and `/data/audiobooks` (the binary now defaults them under `/media`). That is the data PVC, a different filesystem from the downloads, where a hardlink import of an album or a book fails. If you already keep albums or books under `/data`, pin the old paths before upgrading, or move the folders to the new ones:
>
> ```yaml
> config:
>   library:
>     music_path: /data/music
>     ebook_path: /data/books
>     audiobook_path: /data/audiobooks
> ```

Separate media and downloads volumes are available:

```yaml
library:
  shared:
    enabled: false
  media:
    enabled: true
    mountPath: /media
  downloads:
    enabled: true
    mountPath: /downloads
```

Two filesystems can't hardlink across each other, so **you must also set `config.library.import_mode` to `copy` or `move`** if you do this. It's the same constraint as [the folder rule](Installation#before-you-start-the-folder-rule), just in Kubernetes clothing.

---

## Secrets

Two mechanisms, for two shapes of secret.

### Scalars → environment variables

```yaml
secrets:
  STREAMLINE_METADATA__TMDB_API_KEY: "..."
  STREAMLINE_AUTH__SESSION_SECRET: "..."
```

Rendered into a Secret and mounted with `envFrom`, prefix preserved. Koanf's `STREAMLINE_*` env source overrides the file config.

Fine for flat keys. Useless for anything nested inside an array.

### Array-nested → mounted files

Indexer API keys, download-client passwords, media-server tokens and OIDC client secrets all live inside YAML arrays, which don't map onto environment variables. Mount a pre-existing (SOPS-managed, sealed, whatever) Secret as files and reference the paths:

```yaml
secretFiles:
  enabled: true
  existingSecret: streamline-secrets
  mountPath: /etc/streamline/secrets
```

```yaml
config:
  indexers:
    - name: prowlarr
      protocol: prowlarr
      host: prowlarr.media.svc.cluster.local
      port: 9696
      api_key_file: /etc/streamline/secrets/prowlarr-key
      enabled: true
  auth:
    oidc:
      - name: authentik
        issuer: https://auth.example.com/application/o/streamline/
        client_id: streamline
        client_secret_file: /etc/streamline/secrets/oidc-secret
```

Each Secret key becomes a file under `mountPath`. The ConfigMap stays free of secret values while the config itself remains fully declarative and reviewable. The same goes for scalars you would rather not put in an environment variable — `metadata.hardcover_api_key_file`, or `smtp.password_file` for [Send to Kindle](Send-to-Kindle), whose whole `smtp` section is file-only anyway.

Every secret-bearing key has a `_file` twin — the full list is in the [Configuration Reference](Configuration-Reference#secrets).

---

## Ingress and public URL

```yaml
ingress:
  enabled: true
  className: nginx
  hosts:
    - host: streamline.example.com
      paths: [{ path: /, pathType: Prefix }]
  tls:
    - secretName: streamline-tls
      hosts: [streamline.example.com]
```

Gateway API is supported as an alternative:

```yaml
gateway:
  enabled: true
  parentRefs: [{ name: my-gateway, namespace: gateway-system }]
  hostnames: [streamline.example.com]
```

Make sure whatever's in front forwards `X-Forwarded-Proto`, **and** that `server.trusted_proxies` names it — the header is ignored from an untrusted peer, which loops logins (no `Secure` cookie) and makes OIDC send an `http://` `redirect_uri` your IdP will reject:

```yaml
config:
  server:
    trusted_proxies:
      - 10.42.0.7/32   # the ingress controller pod, not the pod CIDR
```

**OIDC redirect URIs are derived per-request from the host you connect on**, so multi-domain SSO needs no configuration — just register each domain's `/auth/oidc/<id>/callback` at your IdP.

`STREAMLINE_PUBLIC_URL` sets the canonical base for **invite links**; without it they fall back to `http://<host>:<port>`. It also marks the session cookie `Secure` when it is `https://` (the fallback for a proxy that forwards no scheme), its host is trusted for the same-origin and trusted-network checks, and [assistants](MCP) can sign in only when it is `https://`. It does not change the OIDC redirect URI, which is built from each request:

```yaml
extraEnv:
  - name: STREAMLINE_PUBLIC_URL
    value: https://streamline.example.com
```

---

## Library path migration

Moved your library, or re-pointed a mount? Changing `library.movie_path` alone doesn't help — every stored file path still carries the old prefix, so Streamline loses track of files that are physically present.

Path migration rewrites those stored paths.

**Check what's tracked where first:**

```bash
curl -sS -H "X-API-Key: $KEY" $SL/api/v1/library/path-migration/roots
```

Each root reports `tracked`, the number of stored paths currently under its configured prefix, and `total`, the number stored for that kind of media wherever they sit. **`tracked: 0` on a non-empty library means the config was re-pointed without the stored paths following** — which is exactly the situation migration fixes, and it means you must supply the old prefix explicitly via `from`.

**Preview before committing:**

```bash
curl -sS -X POST -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"root":"movies","from":"/old/media/movies","to":"/srv/data/media/movies"}' \
  $SL/api/v1/library/path-migration/preview
```

**Run it:**

```bash
curl -sS -X POST -H "X-API-Key: $KEY" -H 'Content-Type: application/json' \
  -d '{"root":"movies","to":"/srv/data/media/movies","move_files":false}' \
  $SL/api/v1/library/path-migration
```

| Field | Notes |
| --- | --- |
| `root` | `movies` \| `series` \| `music` \| `ebooks` \| `audiobooks` \| `downloads` |
| `from` | Old prefix. Defaults to the root's current configured value |
| `to` | New prefix |
| `move_files` | If true, relocate each file first — a rename when both sides share a filesystem, a copy when they don't. **Only for `movies` and `series`.** `downloads` data belongs to your download client, and music and book folders hold lyrics and cover art with no record of their own, so move those yourself and re-point |

Without `move_files`, the files must already be at the new path: a stored path whose file is not found there is left alone and counted in `skipped` (a record already marked missing from disk is rewritten all the same). `preview` reports that count first.

Returns `202`; it runs in the background. Poll `GET /library/path-migration` for progress. Only one migration runs at a time (`409` otherwise). While it runs, a change made by hand to that library's files (renaming, deleting a file, re-identifying a title) is refused with `409` and `code: library_moving`: wait for the migration to finish. Orphan reviews left open on the old path are closed, since they name files that have moved; the next orphan scan files what is still untracked under the new path.

It's also available in the UI at **Settings → Advanced** — *"Maintenance tools that rewrite stored data. Preview before you run anything here."* Take that literally: preview first.

Migration also re-points the config at the new root, unless the configured root lies outside `from` or it found records and skipped every one: then the run ends with an error and the root stays where it was. A root with no records at all moves. Under `read_only: true` it leaves the configured root untouched and rewrites only the stored rows, so in a GitOps deploy, update the path in git and let the migration handle the rows.

---

## Backups

The database, `<data_dir>/streamline.db`, is the irreplaceable part: library contents, request history, users, API keys, monitoring state. Your config file lives in git (or is rendered by the chart), and your media is your media.

Streamline backs the database up itself, into **`<data_dir>/backups`**:

| Kind | When | Kept (default) |
| --- | --- | --- |
| `pre-migration` | At boot, before a new version applies its database migrations — only when there is something to apply | 5 (`backup.retention.pre_migration`) |
| `scheduled` | Daily, by the `database-backup` job ([Scheduled Jobs](Scheduled-Jobs)) | 7 (`backup.retention.scheduled`) |
| `manual` | **Back up now** in Settings → Backups, or `streamline backup` | 10 (`backup.retention.manual`) |
| `pre-restore` | The database a `streamline restore` replaced | never pruned |

Each backup is one self-contained file written with SQLite's `VACUUM INTO`: consistent, safe to take while Streamline runs, and with no `-wal`/`-shm` to carry along. It is named `streamline-<kind>-<schema version>-<UTC time>.db`, owner-only (`0600`, in a `0700` directory), since it holds password hashes, API key hashes, sessions, email addresses and the login cookies of your indexers.

[Extensions](Extensions) keep their own databases at `<data_dir>/extensions/<name>/data.db`. The daily `scheduled` job snapshots each configured one into `<data_dir>/backups/extensions/<name>` (same retention), after Streamline's own and only when that backup is not skipped. `streamline restore` does not touch them: to restore one, stop Streamline, copy the snapshot over its `data.db`, start it. Extension data lives under `data_dir`, so a PVC or volume that holds `data_dir` already carries it.

**The pre-migration backup is what makes automated updates safe.** With Renovate, Flux or Argo CD rolling out new images, a new version boots and migrates with nobody there to take a copy. Streamline takes it first; if the copy fails (a full disk, most often) it **refuses to migrate** and the pod fails to start with the reason in its log, rather than migrating without a way back. For a database too large to copy on every upgrade, set `backup.pre_migration: false` and back up some other way.

### From the web UI

**Settings → Backups** (admins only) lists every backup and lets you make one, download one or delete one. It works the same when the configuration is read-only.

- **Back up now** makes a `manual` backup in the background: you can leave the page. Streamline first checks that the disk has room for the copy plus 100 MB, and makes nothing when it does not. Once the new backup is complete, the oldest manual ones past `backup.retention.manual` are deleted; the page says which one will go.
- **Download** saves the file on your computer, and an interrupted download can resume. Keep it somewhere safe, for the reason above.
- **Delete** works on every kind, `pre-restore` included, which Streamline never deletes on its own.

The kinds read *Automatic* (`scheduled`), *Before an update* (`pre-migration`), *Manual* and *Before a restore* (`pre-restore`) there. Extensions' own backups are not in the list. Restoring is done from the command line, with Streamline stopped: the page gives the command for the backup you pick.

The same is available at [`/api/v1/backups`](REST-API#config-schedules-system), to a signed-in admin only: **no API key can list, make or download a backup**. A script can start an automatic one with `POST /api/v1/schedules/database-backup/run`.

### From the command line

These commands need the same configuration as the server — pass the same `--config` (or the same `STREAMLINE_*` environment), since that is where `data_dir` comes from.

```bash
streamline --config config.yaml backup          # a manual backup; prints its path
streamline --config config.yaml backup list     # every backup, newest first
streamline --config config.yaml restore <file>  # a path, or a name from `backup list`
```

`streamline backup` works with the server running or stopped, and never migrates the database: a newer binary run for a backup before an upgrade copies the database as it stands.

`streamline restore` needs the server **stopped** — it refuses while anything holds the database open. It checks the file before touching anything: it must open, pass SQLite's integrity check, and hold a schema version no newer than the binary's (restore a newer backup with the release that wrote it). The database it replaces is kept in `<data_dir>/backups` as a `pre-restore` backup, so restoring the wrong file can be undone with another restore. Restoring an older backup with a newer binary is fine: the next start migrates it forward, taking a pre-migration backup first. Into a `data_dir` that holds no database yet (a new machine), add `--force` — without it, a restore pointed at the wrong configuration would land where nothing reads it.

```bash
docker compose stop streamline
docker compose run --rm streamline --config /etc/streamline/config.yaml restore streamline-pre-migration-20261021140000-20261026T020000Z.db
docker compose start streamline
```

On Kubernetes, scale to zero and run the restore from a pod mounting the same PVC, with the same image and config:

```bash
kubectl scale -n streamline deploy/streamline-streamline --replicas=0
# in a helper pod using the streamline image, the config and the data PVC:
streamline --config /etc/streamline/config.yaml restore <file>
kubectl scale -n streamline deploy/streamline-streamline --replicas=1
```

### Off the machine

`<data_dir>/backups` sits on the same disk as the database, so it protects against a bad migration or a mistake, not against losing the disk. Copy it elsewhere too: download one from **Settings → Backups**, or copy the files — any backup file can be copied while Streamline runs, since each is complete once it appears under its final name. On Kubernetes, a PVC volume snapshot (CSI snapshots, Velero) of the data volume carries it along.

To take a fresh backup in a running pod without the web UI (`deploy/<release>-streamline`; `streamline-streamline` with the documented `helm install streamline`), which prints its path:

```bash
kubectl exec -n streamline deploy/streamline-streamline -- streamline --config /etc/streamline/config.yaml backup
```

The image is distroless: it has no shell, no `cat` and no `tar`, so neither `kubectl exec … cat` nor `kubectl cp` can copy the file out. Download it from **Settings → Backups**, read it from a helper pod (busybox, say) that mounts the same data PVC (`<release>-streamline-data`) on the same node, or take a volume snapshot (CSI snapshots, Velero) of that PVC.

Copying `streamline.db` by hand instead needs the server stopped, or its `-wal` and `-shm` files taken at the same instant — a hot copy of `streamline.db` alone is missing recent writes. `streamline restore` refuses a file with a non-empty `-wal` beside it for that reason.
