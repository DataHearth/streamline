# Requests and Users

Streamline has a built-in request system, so you don't need to run Overseerr/Jellyseerr alongside it. Household members ask for things; you approve them; Streamline adds and downloads them.

[![Requests](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/requests.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/requests.png)

- [The three roles](#the-three-roles)
- [Letting people in](#letting-people-in)
- [Making a request](#making-a-request)
- [Reviewing requests](#reviewing-requests)
- [Managing users](#managing-users)
- [Your own account](#your-own-account)

---

## The three roles

| Capability | Admin | Member | Request only |
| --- | --- | --- | --- |
| Settings, indexers, download clients, imports | Yes | No | No |
| Manage users | Yes | No | No |
| Add, search, grab, upload, rename and delete titles | Yes | Yes | No |
| Pause, cancel or resolve downloads, adopted torrents, metadata changes | Yes | No | No |
| Browse the library, the calendar and the download queue | Yes | Yes | Yes |
| Search for titles and submit requests | Yes | Yes | Yes |
| See everyone's requests | Yes | Yes | No (own only) |
| Approve requests | Yes | Yes | No |
| Reject or reopen requests | Yes | Yes | No |

**Request only** is the role for the people you're running this *for* — housemates, family, the friend who keeps asking for films. They get the library to browse, a search box and a request button, and can change nothing in it.

**Member** is for someone you trust to help run the library but not to reconfigure it.

---

## Letting people in

Who may create an account is controlled by `auth.registration_mode` at **Settings → Authentication**. Changes take effect immediately.

[![Sign in](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/login.png)](https://raw.githubusercontent.com/DataHearth/streamline/main/docs/assets/login.png)

| Mode | Behaviour |
| --- | --- |
| **disabled** | Nobody can self-register, with a password or through SSO. Admins create accounts by hand. This is the default |
| **invite** | An invite is required, whether the person registers with a password or signs in through SSO |
| **open** | Anyone who can reach the login page can create an account, with a password or through SSO |

The mode governs **both** ways a new account gets created — the registration form and a first-time SSO login — and only new accounts. People who already have an account sign in regardless.

> [!WARNING]
> `open` on an internet-facing instance means anyone who finds your URL gets an account. Use `invite`.

### Invites

**Settings → Users → Invites → Create invite.**

You choose the email address, the role the invite grants and how long it stays valid (1, 3, 7 or 30 days). Streamline generates a token and shows you the registration link — **once**. It is not stored in a retrievable form; if you lose it, revoke the invite and make another.

Send the link. When they open it, the registration form is pre-filled with the bound email address (read-only), and the account is created with the role you picked. Signing up with a different email than the invite was bound to is rejected.

> [!TIP]
> If they sign in through SSO instead, skip the link. An invite is matched by email, so all they have to do is sign in with your identity provider using the address you invited — the invite is consumed on that first login and grants the role you picked. The link and the SSO path redeem the same invite; whichever happens first uses it up.

Invites are single-use and expire.

### Creating a user directly

**Settings → Users → New user.** Set email, display name, password and role yourself. Fine for a handful of people; invites scale better because you never handle their password.

### SSO

If you'd rather not manage passwords at all, Streamline speaks OIDC — Authentik, Keycloak, Authelia, Google, whatever you already run. See [Authentication and SSO](Authentication-and-SSO).

---

## Making a request

From a request-only user's side, this is what there is to do besides browsing: search, find, ask.

Search returns titles from TMDB (films), TVDB (shows), MusicBrainz (artists and albums) and Hardcover (books and series, when a Hardcover key is configured), including things not in the library. Pick one, optionally state a quality preference, and submit.

The app's own search (the search bar at the top of the page, the search icon on a phone, or <kbd>Ctrl</kbd>/<kbd>⌘</kbd>+<kbd>K</kbd>) looks in the library first, and from two typed characters shows a **Not in your library? Request** strip, pinned below the results (above them on a phone or tablet), whether or not the library matched: **Movie**, **Series**, **Artist** and **Book** open the request screen already searching what was typed. A title the household doesn't have is therefore one tap from a request rather than a "no matches".

Their **Requests** page lists what they've asked for and where each one stands. They can't see anyone else's.

---

Music and books can be requested too: an artist, a single album, a single book or a whole series of books, and, from an extension, a single track. A requester never chooses what to monitor: approving an artist monitors all of its albums of the types ticked under Settings → Music, approving an album adds its artist unmonitored (if the library lacks it) and monitors just that album, a book is added with both its ebook and audiobook slots, and a series with every volume's ebook monitored (placeholders for the later volumes fill in afterwards); change that on the title's page afterwards. The profile you pick at approval comes from that medium's own profiles (music, or books); one from another medium is refused and the request stays pending. A music or book request turns *available* when its first file lands. See [Music and Books](Music-and-Books).

## Reviewing requests

**Requests**, for admins and members. *"Review and approve what your household asks for."*

Each request shows the title, poster, synopsis, who asked, when, and any quality profile they preferred — enough to decide without opening TMDB in another tab.

| Status | Meaning |
| --- | --- |
| **Pending** | Waiting on you |
| **Approved** | Added to the library; being searched for and downloaded |
| **Rejected** | Refused, with any reason you gave shown to the requester (`denied` in the API) |
| **Available** | Downloaded and imported — ready to watch |

**Approve & add** creates the library item there and then. You pick the quality profile at approval time; leaving it blank uses your server default, and you're free to override whatever the requester asked for.

**Reject** asks for a reason, which is shown to the requester — the placeholder text suggests the tone: *"Still in cinemas — let's revisit when it's on digital."* It's a message, not a log entry.

**Reopen as pending** undoes a rejection when circumstances change.

Filter by status and media type, or search by title or requester.

---

## Managing users

**Settings → Users** (admins only). Per user, you can:

- **Change their role**
- **Reset their password** — replaces the password *and* revokes every active session they have
- **Clear a lockout** — resets the failed-login counter after too many bad password attempts
- **Revoke individual sessions** — kick a specific device without touching the others
- **Revoke their API keys**
- **Set what an extension keeps for them**: the settings card of an extension that has one
- **Delete the account** — permanently removes it and every resource they own

Two guard rails: you can't delete your own account, and Streamline refuses to remove or demote the last remaining admin. It will not let you lock yourself out of your own instance.

You can also clear a lockout from the command line if the UI is unreachable:

```bash
streamline --config /etc/streamline/config.yaml auth unlock user@example.com
```

`--config` must name the file the server runs with, since that is where the database path comes from. In Docker, prefix the command with `docker exec streamline`.

---

## Your own account

Click your name at the bottom of the sidebar (on a phone, under **More** in the bottom bar).

- **Profile**: your display name
- **Change your password**
- **Language**: of the web UI, for this browser only
- **Sessions** — every device you're logged in on, with the option to revoke any of them
- **API keys** — create keys for scripts and mobile apps, each **read-only** or **full** and lasting 30, 90 or 365 days, or never expiring. Shown once at creation; store it immediately
- **Players & readers** — a separate credential for each app an extension serves, such as the OPDS token an e-reader signs in with (see the [OPDS extension](Extensions) and [Music and Books](Music-and-Books#reading-from-other-apps))
- **Send to Kindle / e-reader** — your e-reader's email address, for [Send to Kindle](Send-to-Kindle)

> [!IMPORTANT]
> A **full** API key carries the same permissions as the user that owns it: a full key made by an admin is an admin key. If you're wiring up something that only needs to read, give it a **read-only** key, which can send `GET` and `HEAD` requests only, whatever your role. Keys can't touch account security either way — password changes, key/session management, user administration, and JWT rotation refuse keys with `403` and require a logged-in session. Changing your password revokes every API key you hold. See [API keys](Authentication-and-SSO#api-keys).

Sessions last `auth.session_ttl` (default 168h — one week) before requiring a fresh login.

---

**Next:** [Troubleshooting](Troubleshooting), or the advanced half starting at [Configuration Reference](Configuration-Reference).
