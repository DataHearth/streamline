# Authentication and SSO

Streamline authenticates every request by default, supports OIDC single sign-on alongside local accounts, and enforces a three-role permission model. This page covers the auth modes, how sessions and API keys work, the OIDC round trip, and how to size roles, registration and lockout for your deployment.

[![Sign in](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/login.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/login.png)

- [Auth modes](#auth-modes)
- [Transport split](#transport-split)
- [Roles and RBAC](#roles-and-rbac)
- [Sessions](#sessions)
- [API keys](#api-keys)
- [Connected apps](#connected-apps)
- [Registration and invites](#registration-and-invites)
- [Rate limiting and lockout](#rate-limiting-and-lockout)
- [OIDC](#oidc)
- [Reverse proxies](#reverse-proxies)

---

## Auth modes

`auth.mode` picks one of three postures.

### `full` (default)

Every request authenticates. This is the only mode appropriate for anything reachable from outside your network.

### `trusted-network`

Requests originating from a CIDR in `auth.trusted_networks` are **automatically granted `auth.trusted_role`** without credentials. Everything else authenticates normally.

The grant is a role with no account behind it. The web UI shows it as *Trusted network*, and everything that belongs to an account (your sessions, API keys, password, requests, extension credentials, sending a book to your device) is refused to it. A request that presents a credential (a session cookie, a bearer token or an API key) is never given the grant: it is checked like anywhere else, so signing in from a trusted machine makes you yourself, and signing out brings the grant back. A cookie that no longer signs anyone in is expired on the spot.

A write (anything but `GET`/`HEAD`/`OPTIONS`) that a browser marks as coming from another site gets no grant: otherwise any web page opened on a trusted machine could post to Streamline with `trusted_role`. It falls back to ordinary authentication, so a script with a real token still works.

The grant also depends on the address you typed into the browser. It applies when you reach Streamline by IP address, `localhost`, a bare machine name (`http://nas:8080`), a name under `.lan`, `.local`, `.home.arpa`, `.internal`, `.localdomain` or `.localhost`, or the host in `STREAMLINE_PUBLIC_URL`. Any other domain name gets a login page instead. This blocks *DNS rebinding*, where a malicious site points its own domain at your server's LAN address to drive it from your browser. If you reach Streamline through a public domain, set `STREAMLINE_PUBLIC_URL` to it.

```yaml
auth:
  mode: trusted-network
  trusted_networks:
    - 10.0.0.0/8
    - 192.168.1.0/24
  trusted_role: member
```

The client IP is the TCP peer's address unless that peer is one of the reverse proxies listed in `server.trusted_proxies`. Only then is `X-Forwarded-For` read, walked from the right with every trusted-proxy hop skipped, so the address used is the one the outermost of your own proxies saw — the last entry nobody outside can forge. With `server.trusted_proxies` empty (the default) the header is ignored entirely.

> [!WARNING]
> List the proxies themselves in `server.trusted_proxies`, ideally one `/32` (or `/128`) each — **never a client subnet**. Every host inside a listed range counts as a proxy, so naming `192.168.0.0/16` or a Kubernetes pod CIDR lets any machine in it send an `X-Forwarded-For` naming an address in `auth.trusted_networks` and be granted `trusted_role` with no credentials at all. Set `trusted_role` to the least-privileged role that does the job. The default is `member`; `admin` is rarely what you want here.

### `disabled`

No login. Every request is let through as an admin with no account: the web UI shows *Trusted network*, as it does for a [`trusted-network`](#trusted-network) grant, and the same things are held back from it: what belongs to an account, a write another site sends through your browser, and a host name that could be rebound (reach it by IP address, `localhost` or a local name).

Reasonable for local development. Never for anything else — this is not "auth handled by my proxy", it's *no identity at all*, so every request is anonymous and unattributable.

---

## Transport split

In `full` mode, the middleware picks its credential source by path prefix. This is deliberate: browsers and API clients have different threat models.

**`/api/v1/*`** accepts, in order:

1. `X-API-Key: <key>`
2. `Authorization: Bearer <jwt>`
3. The `streamline_session` cookie — **only** when the request is demonstrably same-origin: `Sec-Fetch-Site: same-origin`, or, with that header absent, a single matching `Origin`, or (`GET`/`HEAD` only) a single matching `Referer`. Any other `Sec-Fetch-Site` value is refused

Failure is a `401` with a plain-text body.

That third case exists so the SPA can call the API without a second credential. It's gated twice: `SameSite=Lax` on the cookie already blocks cross-origin POSTs, and the same-origin check additionally blocks cross-origin `GET`-via-`fetch`. A request with none of the three headers, or one that does not match, is refused; the `Origin`/`Referer` fallback is what keeps a browser on plain-http LAN installs working, where some omit `Sec-Fetch-Site`.

**Everything else** authenticates by session cookie only. Failure is a `302` to `/login?next=<escaped>`. Bearer tokens are ignored here.

### Unauthenticated paths

These bypass auth entirely:

| Path | Purpose |
| --- | --- |
| `/health` | Liveness/readiness probe. Bare JSON, not in the OpenAPI spec |
| `/api/docs`, `/api/v1/openapi.yaml` | The Scalar API browser and the spec it reads |
| `/static/` | Prefix match — the SPA's scripts, styles, fonts and icons |
| `/login`, `/register` | SPA shell |
| `/auth/login`, `/auth/register` | The POST endpoints behind them |
| `/auth/config`, `/auth/invite/` | What the login page needs before anyone is signed in: the registration mode and SSO buttons, and an invite's bound email |
| `/auth/oidc/` | Prefix match — the whole OIDC start/callback flow |
| `/mcp` | Where [assistants](MCP) call. It checks the API key or access token itself, and answers `404` while `mcp.enabled` is off |
| `/oauth/token`, `/.well-known/` | How a connected app gets and renews its access, and finds where to sign in. `404` while apps cannot sign in |
| A mount of an [extension](Extensions) declared `self` | Passed through while the extension is running; the extension checks credentials itself (the OPDS extension, by HTTP Basic with your email and its token) |

The OPDS token works nowhere else, and no session cookie, Bearer token or API key works on `/extensions/opds`. An extension never sees your session cookie, and sees your Bearer token or API key only on a `self` mount.

---

## Roles and RBAC

Three roles, ranked `admin` (3) > `member` (2) > `request_only` (1):

| Capability | `admin` | `member` | `request_only` |
| --- | :---: | :---: | :---: |
| Create / view own requests | ✅ | ✅ | ✅ |
| List requests | ✅ (all) | ✅ (all) | ✅ (own only) |
| Approve a request | ✅ | ✅ | ❌ |
| Deny / reopen a request | ✅ | ✅ | ❌ |
| Browse the library, the calendar and the download queue | ✅ | ✅ | ✅ |
| Add, edit and delete titles, trigger searches and grabs | ✅ | ✅ | ❌ |
| Manage own API keys, sessions, password | ✅ | ✅ | ✅ |
| Settings, users, indexers, download clients, media servers, quality profiles, schedules, library admin, torrents, transcoding, queue control, adoption review | ✅ | ❌ | ❌ |

That last row is admin-gated end to end: `/config/*`, `/users/*`, `/indexers/*`, `/download-clients/*`, `/media-servers/*`, `/schedules/*`, `/library/*` (except `/library/recent` and `/library/summary`, the dashboard's arrivals and library figures), `/torrents/*`, `/transcoding/*`, adding, editing and approving `/extensions`, `/cardigann/*`, `/metadata-changes/*`, `/stats`, every write under `/quality-profiles/*`, `/music/quality-profiles/*`, `/books/quality-profiles/*`, `/custom-formats/*`, `/activity/*` and `/downloads/*` (pausing, cancelling, clearing, retrying, resolving held imports and deciding adoption proposals), re-identifying a movie or a series, the library-wide actions (`/music/tags/retag`, `/music/monitored-types/apply`, `/series/specials/apply`), plus invites, rotating the signing secret and system info. The reads under the three quality-profile families, `/custom-formats` and `/activity` stay open to every role.

Music and books follow the same split as movies and series: browsing is open to every role, while adding, editing, searching, grabbing, renaming and a release's tag panel need `member`. Sending a book to your own e-reader is open to every role, `request_only` included.

> [!IMPORTANT]
> Streamline refuses to delete or demote the **last remaining admin** — regardless of who's asking.

### Sign-in method

Each account carries a sign-in method an admin can change on the user's page (`auth_method` on `PATCH /users/{uid}`):

| Method | Password | SSO |
| --- | --- | --- |
| *Local* | ✅ | ❌ refused with `oidc_password_only`, even for an identity already linked |
| *OIDC* | ❌ refused like a wrong password, whatever password is stored | ✅ |
| *Both* | ✅ | ✅ |

An account created with a password starts as *Local* and becomes *Both* when a provider adopts it; one created by an SSO login starts as *OIDC*. Changing the method ends no session and revokes no API key: revoke those on the same page when the change follows a leaked password.

---

## Sessions

Sessions are JWTs signed with HMAC using `auth.session_secret`, carried in the `streamline_session` cookie:

- `HttpOnly`
- `SameSite=Lax`
- `Secure` when the request arrived over TLS, when a proxy listed in `server.trusted_proxies` reported `https` (`Forwarded: proto=https`, `X-Forwarded-Proto` or `X-Forwarded-Ssl: on`), or when `STREAMLINE_PUBLIC_URL` is an `https://` address

Each JWT carries a `jti` matched against a server-side session row, so sessions are genuinely revocable rather than merely expiring. Every authenticated request touches the row asynchronously to refresh last-seen.

`auth.session_ttl` defaults to `168h`. A `purge-sessions` system job sweeps expired rows hourly.

### The signing secret

Generated on first boot and persisted to your config file via an atomic YAML write-back.

**If the config has no writable backing file, the secret is ephemeral** — regenerated at every start, invalidating all sessions on restart. Any deployment with a read-only config must supply `auth.session_secret` (or `auth.session_secret_file`) explicitly.

A configured `auth.session_secret_file` has to hold the secret by the time Streamline starts: a file that is missing, empty or only whitespace **stops the start with an error** naming it, and nothing is generated in its place.

A secret you supply, inline or by file, must be **at least 16 bytes** — shorter also stops the start. That is a floor against placeholders and files that only look empty (a byte-order mark, an empty UTF-16 file), not a recommendation: use `openssl rand -hex 32`. `streamline config validate` reports both conditions before you restart, and the other `streamline` commands (`auth`, `backup`, `restore`) refuse such a config as well.

Rotating it logs everyone out. There's also `POST /api/v1/auth/jwt/rotate` (Settings → Authentication, or your account page) for doing that deliberately: it signs out every session, the one that asked included, and answers the new bearer token for an API caller to carry on with. It needs a signed-in admin account, so the `trusted-network` admin gets a `403`, as does an instance whose secret comes from `session_secret_file` or the environment, where the secret is rotated at its source.

---

## API keys

Created per user at **Account settings → API keys**, or `POST /api/v1/auth/me/api-keys`. Shown once at creation.

```bash
curl -H "X-API-Key: $KEY" https://streamline.example.com/api/v1/movies
```

Each key is created with an **access scope** and an **expiry**, both fixed for its lifetime:

| Scope | What it may do |
|---|---|
| **Read only** (`read`) | `GET` and `HEAD` only. Every other method answers `403`, checked before the owner's role is consulted — an admin's read-only key still cannot write anything. Fits a dashboard widget, a Home Assistant sensor or a monitoring script. |
| **Full access** (`full`) | Everything its owner's *current* role allows — an admin's full key is an admin key. |

The expiry is 30, 90 or 365 days from creation, or never. Past it the key is refused with the same `401` as an unknown key. It stays listed (marked expired) for a week, then the hourly `purge-api-keys` system job deletes it; expired keys do not count against the limit of 20 keys per account. The account page shows each key's scope, expiry and last use; the create form defaults to read only, 90 days.

Keys created before scopes existed are full-access keys with no expiry, exactly what they could already do.

> [!WARNING]
> Keys are **read-only on the identity surface**. Any request but `GET` and `HEAD` under `/api/v1/auth/me`, `/auth/password`, `/auth/invites`, `/auth/jwt`, `/account`, `/oauth`, `/users`, `/config/auth`, `/config/oidc` or `/extensions` (except an extension's own `/extensions/<name>/api`) returns `403` when authenticated with a key, whatever the key's scope — creating or revoking keys, changing passwords, managing sessions, administering users, rotating the JWT secret, changing the registration mode, editing OIDC providers and adding or approving extensions all require a logged-in session (Bearer JWT or the browser cookie). A leaked key therefore can't mint replacement credentials or reshape accounts; it grabs and browses, nothing more. Media endpoints and the other settings sections are unaffected. No key reaches `/api/v1/backups` at all: a [database backup](GitOps-and-Kubernetes#backups) holds every account.

Admins can revoke any user's keys from Settings → Users. Changing your password deletes every key you hold, disconnects your [connected apps](#connected-apps) and signs out your other sessions; an admin resetting a user's password deletes that user's keys, disconnects their apps and ends all of their sessions.

---

## Connected apps

With `mcp.enabled` and an `https://` `STREAMLINE_PUBLIC_URL`, an [assistant](MCP) such as Claude signs in through Streamline rather than with an API key. Streamline is then an OAuth 2.1 authorization server for one thing, its own `/mcp`:

- The app opens `/oauth/authorize` in your browser. You need a real account there: a browser let in by `trusted-network` is sent to the login page.
- It gets an access token (1 hour) and a refresh token (30 days, renewed each time it is used). They work at `/mcp` and nowhere else: `/api/v1` refuses them. Streamline stores only their hashes.
- Apps identify themselves by an https page of their own (a *client ID metadata document*). There is no registration endpoint and no client secret, and PKCE (S256) is required.
- An app acts with your *current* role, at most, and each connection is *Read only* or *Full access*, as for an API key.

Connected apps are listed, and disconnected, on your account page; an admin does it from a user's page. Changing your password disconnects them all, and changing it, or ending the session you approved from, also cancels an approval the app has not completed yet.

---

## Registration and invites

`auth.registration_mode`, runtime-editable:

| Mode | Behaviour |
| --- | --- |
| `disabled` | No self-registration, by password or through SSO. Default |
| `invite` | A valid invite is required, by password or through SSO — unless the provider sets `auto_provision` |
| `open` | Anyone can register, by password or through SSO |

**The mode covers both doors onto a new account** — the registration form *and* a first-time SSO login — and it covers **only new accounts**. An existing user signs in whatever the mode is, and so does an existing local account that a provider adopts by email under `email_linking`: adoption links an identity to an account that already exists, so it is governed by that key, not by `registration_mode`.

An admin is seeded on a fresh install, so there is no first-user-registration special case to race. The exception is an `auth.seed_admin.email` of your own with no password, or an empty `password_file`: nothing is created, and the log says `seed admin has no usable password; skipping`.

### Two ways an invite is redeemed

Under `invite` mode the same invite can arrive through either door:

- **By link** — `POST /auth/register` must carry the raw token, or it is refused with `403 invite_required`. The email binding is enforced at submit time.
- **Through SSO** — the invited person never sees the token. On their first login the earliest unused, unexpired invite bound to the email the IdP asserts is consumed automatically; no match rejects the login with `oidc_no_invite`. A provider that reports `email_verified: false` is rejected one step earlier, so an IdP whose users can self-assert an address cannot claim someone else's invite.

So inviting an SSO user is just: issue an invite for their email, tell them to sign in with the provider. There is no link for them to click.

To skip the invite for SSO entirely, set `auto_provision: true` on the provider (`auth.oidc[]`, file-only like `allow_admin`). A first login through it then creates the account on `auth.default_role`, while the registration form still needs an invite. An invite bound to the email is still consumed and its role applied, and `registration_mode: disabled` still refuses. The provider becomes the gate: turn this on only for an IdP whose own sign-up you control.

### Which role a new account gets

`auth.default_role` (default `member`) is the role a user lands on when they register **themselves** — one key for both paths:

- an anonymous `POST /auth/register` in `open` mode;
- an OIDC login provisioning a new account whose claims map to no role.

It is only ever a **fallback**. An invite carries its own role, chosen by the admin who issued it, and a claim mapped through `role_claim`/`role_mapping` outranks it.

`admin` is clamped to `member` on both self-registration paths: always on the local one, and on the federated one unless that provider sets `allow_admin: true`. So setting `auth.default_role: admin` for an IdP you trust cannot also hand admin to whoever posts `/auth/register` first. An invite is not clamped locally — naming a role for one specific account is a direct decision — but an invite consumed *through SSO* still passes the provider's ceiling.

> **Upgrading from before 3.0.0:** this key was called `auth.oidc_default_role`, and the old name is not read — see [Upgrading](Upgrading#authoidc_default_role-is-now-authdefault_role).

Invites: `POST /api/v1/auth/invites` returns the raw token **once**, and answers `403` while `registration_mode` is `disabled`. It takes a `ttl` as a Go duration string (default `168h`) and answers `422` to one it cannot parse; the Invites card offers 1, 3, 7 and 30 days. The SPA fetches `GET /auth/invite/{token}` to prefill the form; that lookup deliberately skips the email match so the page can render, while `RegisterWithInvite` enforces the binding atomically inside a transaction at submit time. Registration failures are mapped to user-safe messages — raw service errors are logged, never returned.

---

## Rate limiting and lockout

Three independent mechanisms.

**Per-IP rate limit** on login, registration and the OIDC callback: **5 attempts / 15 minutes**, beyond which the answer is `429`. A successful login is not counted. Not configurable; wait it out, or restart Streamline, which keeps it in memory.

**Per-IP limit on refused API credentials**: **20 failures / 15 minutes** on `/api/v1`, beyond which a failing request answers `429` instead of `401`. A request with a working credential is never refused by it.

**Per-account lockout**, configurable:

```yaml
auth:
  lockout:
    threshold: 10    # failures before locking
    window: 15m      # counted over this window
    duration: 15m    # lock lasts this long
```

Clear a lock from Settings → Users, or:

```bash
streamline --config /etc/streamline/config.yaml auth unlock user@example.com
```

`--config` must name the file the server runs with, since that is where the database path comes from. In Docker, prefix the command with `docker exec streamline`.

---

## OIDC

Multi-provider. Each entry is discovered at startup; **a provider whose discovery fails is unavailable until the next start**, and the login page shows no button for it. Look for `OIDC provider discovery failed; provider unavailable` in the boot log.

With at least one provider configured, the login page leads with the provider buttons (the first one listed in `auth.oidc` is the highlighted one) and folds the email and password form behind **Sign in with email**. The form opens on its own after a failed password attempt, and in a browser whose last sign-in used it. Local accounts keep working; with no provider, the form is all the page shows.

```yaml
auth:
  oidc:
    - name: authentik
      issuer: https://auth.example.com/application/o/streamline/
      client_id: streamline
      client_secret_file: /run/secrets/oidc-client-secret
      allow_admin: true          # without it, no login here ever grants admin
      role_claim: groups
      role_mapping:
        streamline-admins: admin
        streamline-users: member
        family: request_only
```

### Flow

Authorization code with **PKCE (S256)**, plus state and nonce. All three are held in short-lived `_oidc_*` cookies scoped to `/auth/oidc/`.

```mermaid
sequenceDiagram
  participant B as Browser
  participant S as Streamline
  participant I as Identity provider

  B->>S: GET /auth/oidc/{id}/start
  S-->>B: Set _oidc_* cookies, redirect to IdP
  B->>I: Authorization request (PKCE, state, nonce)
  I-->>B: User authenticates
  I-->>B: Redirect to callback (code, state)
  B->>S: GET /auth/oidc/{id}/callback
  S->>I: Exchange code for tokens (PKCE verifier)
  I-->>S: ID token + claims
  S->>S: Verify state/nonce, link or create account
  S-->>B: Set streamline_session cookie, redirect
```

Redirect URI:

```
<scheme>://<host you reached Streamline on>/auth/oidc/<id>/callback
```

Register that exact URI at your IdP. `<id>` is the provider's `id`. `label` is the text of its sign-in button, and defaults to the `id`:

```yaml
auth:
  oidc:
    - id: keycloak      # a-z, 0-9, _ and -; the callback URL and linked accounts use it
      label: Keycloak   # shows "Continue with Keycloak"
```

`name` is the former spelling of `id` and is still read when `id` is absent, as written and with no character restriction, so a config that names its providers keeps its callback URLs and linked accounts. Renaming `name: keycloak` to `id: keycloak` changes nothing; setting both is allowed only when they are equal. Changing the `id` changes the callback URL to register and leaves the accounts linked under the old one unreachable. Two providers may not share an `id`.

> The redirect URI is derived per-request from the host you connect on, so multi-domain SSO works without extra config — register each domain's callback at the IdP. `STREAMLINE_PUBLIC_URL` does not change it.

### Account linking

On callback, in order:

1. **Known `(provider, subject)`** → log that user in.
2. **`email_verified` is false** → reject (`oidc_email_unverified`). Streamline will not link on an unverified email; that would let anyone who can assert an address take over the matching account.
3. **Existing user with that (lowercased) email** → linked only if the provider's `email_linking` allows adopting that account (`non_admin` or `all`; the default `disabled` never does), then `auth_method` goes from `local` to `both`. Otherwise the login is refused with `oidc_link_not_allowed`, and the log says `oidc login refused: unlinked identity matched an existing account by email`.
4. **New user** → apply `registration_mode`:
   - `open` → create with `auth.default_role`
   - `invite` → consume the earliest unused, unexpired invite bound to that email; no match → `oidc_no_invite`, or `auth.default_role` when the provider sets `auto_provision`
   - `disabled` → `oidc_registration_disabled`

### Role mapping

With `role_claim` and `role_mapping` both set, the claim is **authoritative** — the mapped role is applied on every login but the one that adopts an existing account, so demotions in your IdP take effect. `role_claim` may be a dotted path into nested claims. A login that changes the role also signs the user out of every other session, which would otherwise keep the old role until it expired. The claim value may be a string or an array; every value is checked and the **highest-privilege match wins** (`admin` 3 > `member` 2 > `request_only` 1).

**`allow_admin` is the ceiling.** With it `false`, the default, no login through that provider yields `admin`: a claim mapped to `admin` is ignored (a user also mapped to `member` lands there; one in the admin group alone keeps the role they had, or gets `auth.default_role` when new), and an `admin` default role or invite becomes `member`.

With no mapping configured, or no claim value that maps, new users get `auth.default_role` and existing users keep whatever role they have.

Every authorization request asks for the `openid email profile` scopes. Some IdPs — Dex, Authelia and Okta among them — only put a `groups` claim in the ID token when the `groups` scope is requested too; without it `role_claim: groups` finds nothing and every user lands on `auth.default_role`. If your IdP only sends groups when asked, add the scope to that provider:

```yaml
auth:
  oidc:
    - name: dex
      issuer: https://dex.example.com
      client_id: streamline
      client_secret_file: /run/secrets/oidc-client-secret
      scopes: [groups]
      allow_admin: true
      role_claim: groups
      role_mapping:
        streamline-admins: admin
```

`scopes` lists **extra** scopes only; the three base scopes are always sent and a repeated entry is sent once. Name only scopes the IdP grants this client: providers that check requested scopes (Google, or Authelia when the client's `scopes` list lacks one) refuse the whole login with `invalid_scope` — on their own error page, or back on Streamline's login page as `oidc_provider_error`. Keycloak needs none — its roles come from a mapper (`role_claim: realm_access.roles`), not a scope. Like the role mapping, `scopes` is set in the config file only, and takes effect on restart.

### Errors

Callback failures redirect to `/login?error=<code>`:

| Code | Meaning |
| --- | --- |
| `oidc_state_missing`, `oidc_state_mismatch`, `oidc_nonce_mismatch` | Flow cookies expired or were tampered with — usually just a stale tab |
| `oidc_email_unverified` | IdP reported the email as unverified |
| `oidc_registration_disabled` | New user, `registration_mode: disabled` |
| `oidc_no_invite` | New user, `invite` mode, no matching invite, provider without `auto_provision` |
| `oidc_password_only` | The account is linked to this provider, but an administrator set its sign-in method to *Local* |
| `oidc_link_not_allowed` | An account with that email exists and the provider's `email_linking` does not allow adopting it. The page opens the password form |
| `oidc_provider_error` | The IdP returned an error, or the login failed on the server. The log says which |

### Restart requirement

**OIDC providers are only loaded at process start.** A provider added or removed in the UI is saved but doesn't take effect until you restart. The Settings → Single Sign-On page says so; it's the most common OIDC support question.

A provider whose config entry sets `allow_admin: true` or an `email_linking` other than `disabled` can't have its issuer changed through the API (`403`). That trust was granted to the issuer you named in the file, so move it there.

Changing the issuer of any other provider through the API needs its client secret in the same request (`422`, `code: secret_required`, otherwise). Streamline sends that secret to the issuer at every login, and keeping it across an issuer change would hand it to an identity provider that never issued it. A secret read from `client_secret_file` can't follow an issuer change through the API at all (`403`): change both in the config file.

### OIDC from an installed app

When Streamline is opened from a phone's home screen (see [Install as an app](Installation#install-as-an-app)), an OIDC login navigates to the IdP, which iOS opens in an in-app browser sheet. Recent iOS versions hand the session cookie back to the installed app when the sheet closes; older ones did not, and the login appeared to succeed in the sheet and then land on `/login` again. Local username-and-password login is unaffected. If a standalone OIDC login loops, sign in once from Safari — the installed app shares that session.

---

## Reverse proxies

List the proxy in `server.trusted_proxies` (its own address, not your LAN) and have it forward the scheme. Streamline believes `X-Forwarded-*` and `Forwarded` headers only from an address in that list; from anyone else they are ignored, so behind an unlisted proxy every client looks like the proxy, and an https login can loop because the cookie's `Secure` flag and the scheme disagree.

```yaml
server:
  trusted_proxies:
    - 10.0.0.5/32      # the reverse proxy itself
```

```nginx
location / {
    proxy_pass         http://streamline:8080;
    proxy_set_header   Host              $host;
    proxy_set_header   X-Forwarded-Proto $scheme;
    proxy_set_header   X-Forwarded-For   $proxy_add_x_forwarded_for;
    proxy_set_header   Upgrade           $http_upgrade;
    proxy_set_header   Connection        "upgrade";
}
```

Caddy and Traefik set these by default.

Set `STREAMLINE_PUBLIC_URL=https://streamline.example.com` so invite links are absolute and correct.

**If you use `trusted-network` mode behind a proxy**, the `server.trusted_proxies` entry is what makes the forwarded client address count at all; keep it to the proxy's own address, for the reason in the warning under [`trusted-network`](#trusted-network).
