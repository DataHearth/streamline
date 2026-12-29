# MCP server and connected apps

> **Read before touching** `internal/mcpserver/`, `internal/oauth/`, `internal/server/middleware/delegated.go`, the `/oauth/consent` and connected-apps handlers, or the `mcp` config section.
>
> **Covers** — how `/mcp` authenticates and dispatches, who may write and where that is decided, the tools and their contract, the OAuth authorization server (client documents, codes, tokens, refresh), and what is left out on purpose.
>
> **Load-bearing** — a tool holds no permission of its own: every one goes through the API as the user, so the auth middleware and the role table decide. `effectiveScope` is the only place a call becomes a writing one. Tokens of connected apps are good at `/mcp` and nowhere else.

## The endpoint
- `/mcp` is Streamable HTTP through `github.com/modelcontextprotocol/go-sdk`, **stateless with JSON answers**: no session survives a request, so there is no list-change notification either. `mountMCP` (`internal/server/server.go`) mounts `/mcp`, `/oauth/token` and `/.well-known/*` whether or not they are on, answering `404` while off: unmounted, they would fall through to the SPA shell with a `200`, and a client given that stops instead of trying something else. All three are in `authExcludePaths`, since each authenticates by itself or needs no credential.
- **`handler` authenticates every request in front of the SDK**, which neither reads `X-API-Key` nor tells a failing store from a bad token (a store failure is a `503`, never a `401` that makes a client throw its token away). A credential starting with `sla_` is an access token, anything else an API key, from `X-API-Key` or `Authorization: Bearer`. The real credential is dropped from the headers before the SDK, which hands headers to the tools.
- User, role, switch and grant are **read again on every request**, so a change counts from the next one.
- **Invalid API keys spend the `/api/v1` failure budget; invalid access tokens do not.** Hosted assistants call for all their users from a few addresses, and every connection's token expires hourly: metering those would lock everyone out.
- `DisableLocalhostProtection` is on because the SDK's check refuses a public `Host` on a loopback connection, which is every request behind a reverse proxy on the same machine. It guards against a rebound page, and such a page has no credential to send.
- The SDK runs requests on goroutines of its own, past the router's `Recoverer`: `guard` recovers panics, and ties each request to its HTTP call so a client hanging up cancels the work.

## In-process dispatch
- `Dispatcher.Do` sends a request to the server's **own router** with a `middleware.Delegated` in the context (user, effective scope, key). The middleware treats it as an API key of that user and scope through the same `keyRefusal`, so the identity band, `/backups` and the role table all hold. See `auth-and-oidc.md`.
- It clears chi's route context, or chi would match the inner request with the routing state of `/mcp`. It opens its own span, `mcp.dispatch`, since the router's `RouteTagger` renames whichever span it finds. The access log skips it (`httpAccessSkip`): the outer request is already logged.
- An API refusal reaches the assistant in the API's own words (`APIError`). That is why a new `422` meant for people needs a message that reads on its own.
- `parallelCalls` is 3, under the four read connections of the database, or one long walk would keep the web interface waiting.

## Who may write
- **`effectiveScope(granted, serverWrites, userWrites)`**: `mcp.writes` (file-only, everyone), `User.assistant_writes` (the account page, default on) and the connection's own scope (`full` grant or key) must all allow it. `Block` names the first that does not.
- `gate` leaves out of `tools/list` what the caller may not use, and answers a call to such a tool with the reason (`refusal`). **That is a courtesy, not the control**: the API enforces it, and the delegated scope is `read` whenever anything blocks. Clients cache listings, which is why a call still gets a worded answer.
- A tool has one `audience`: `everyone` (reads), `requesters` (`request_only` accounts) or `adders` (`member`, `admin`). `define` derives `ReadOnlyHint` from it, because clients skip their confirmation for a read-only tool and the two must not be able to disagree. A spec holds both to each other.

## Tools
- Reads: `search_library`, `get_title`, `recently_added`, `library_summary`, `downloads`, `recent_activity`, `my_requests`, `lookup`, `library_stats`. Changes: `request_title`, `add_title`, `set_monitoring`, `search_releases`, `grab_release`.
- **No tool deletes, edits a setting, manages an account, decides a request or resolves a held download, for any role.** Adding one is a product decision, not an extension of this list.
- `search_releases` writes nothing and is still a writing tool: it spends the indexers' request quota.
- **`grab_release` takes only a sealed handle** (`restapi.ReleaseHandlePrefix`). The API accepts a plain link or a magnet too, and text the assistant read somewhere must not get a torrent of its choosing downloaded. `replace_existing` is refused; the one replacing case left is the API's own, a book slot whose edition was switched, which the description states.
- `library_stats` walks the list endpoints rather than having an endpoint of its own: 600 movies with files took 16 ms ungrouped and about 70 ms grouped by `source` on a local disk. Its buckets separate `unknown` (Streamline does not know) from `no file` (nothing on disk). Descriptions are what the model reads to choose a tool: say what is counted, in which unit, and when to use another tool.
- Answers are capped, and what was left out is counted (`omitted`, `groups_omitted`) or named (`failures`), never dropped silently.

## Signing apps in (`internal/oauth`)
- **OAuth is on only when `Issuer()` says so**: `mcp.enabled` and `STREAMLINE_PUBLIC_URL` an `https://` URL with a host and nothing else. A path would need the metadata documents at addresses the operator's proxy owns. Otherwise the service is nil, API keys still work, and boot logs why. The issuer is fixed at construction, like the routes.
- An app is a **Client ID Metadata Document**: `client_id` is the https URL of a page the app publishes. There is no dynamic registration and no client secret. Only the host is verified, so the consent page and the lists lead with `client_host`, and `client_name` is always shown as the app's own claim.
- **`GuardedHTTPClient` fetches that document from public addresses only**, checked on the address being dialled, after resolution, so a name pointing inside is refused too. It ignores `HTTP_PROXY`: the only address the check would see is the proxy's. An instance that reaches the internet through a proxy alone cannot sign apps in. 5 s, 5 KiB, cached 10 minutes, 256 entries.
- Redirects are https or loopback `http` (`localhost`, `127.0.0.1`, any port). Custom schemes are dropped, because the SPA navigates to the redirect itself and a `javascript:` one would run on Streamline's origin. A non-ASCII host is dropped, because it can be drawn like another one.
- `check` settles the client and the redirect first: until both are known an error has nowhere safe to go, so `ErrInvalidClient` and `ErrInvalidRedirect` are shown to the user and everything after is a `RedirectError` to the app, always with `iss`.
- **The scope the app asks for decides nothing**; the user's choice on the consent page does. `full` is refused while `mcp.writes` is off.
- A code lives 1 minute, in memory, single use, and is bound to the redirect, the PKCE challenge, the session it was approved from and the password hash read **before** the client document was fetched. A session ended or a password changed in between makes the exchange an `invalid_grant`. The grant row is written at the exchange, not at the approval.
- One row per user and client (`OAuthGrant`), hashes only. Access 1 hour, refresh 30 days from each rotation, 20 live apps per account. A password change or reset deletes them all (`internal/auth`). The hourly `purge-oauth-grants` job deletes them a week after expiry, and runs with OAuth off too, since the rows outlive the setting.
- **A refresh token rotates on every use, and a retired one presented again disconnects the app**, since a copy is in use. For a minute (`refreshGrace`) it gets the tokens that replaced it instead: answers get lost and clients refresh twice at once. Those are in memory, the database having only hashes, so within that minute after a restart it is an `invalid_grant` that revokes nothing. All refresh tokens of a consent share a prefix (`refresh_family_hash`), so only someone who held one can trigger the revocation. `exchangeMu` is held across the whole exchange, database included.
- `/oauth/consent` is API surface for the SPA page `/oauth/authorize`, and takes a real session: an API key, or the trusted-network principal that has no account, is `401 login_required`, on which the page goes to `/login`.

## Observability
- `streamline.mcp.tool_calls{tool,outcome}` (`success|refused|error`); a tool name the client invented never reaches the metric. `streamline.oauth.tokens{grant_type,outcome}`.
- Spans `mcp.call_tool` › `mcp.dispatch` › the API's own, and `oauth.*`. One INFO line per tool call, naming the tool and never its arguments or its answer.

## Tests
- `internal/server/mcp_integration_test.go` drives the whole flow with the SDK's own OAuth client against the real router: discovery, consent, token, a read, a change, the user's switch, refresh, disconnect. It is in `internal/server` because that package imports `mcpserver`.
- Specs of a tool run against `fakeapi_test.go`; what the API really accepts is the integration spec's to say.
- Claude, Claude Code and ChatGPT's real client documents are in `internal/oauth/testdata`.

User docs: `docs/wiki/MCP.md`, and "Connected apps" in `docs/wiki/Authentication-and-SSO.md`.
