# Assistants (MCP)

Streamline can be used from an AI assistant such as Claude or ChatGPT: ask what is in your library, how many remuxes it holds and how much room they take, have a film added, pick a release. It speaks the [Model Context Protocol](https://modelcontextprotocol.io) (MCP) at `/mcp`, and an assistant always acts as **you**: it sees what your account sees and can never do more than your account can.

- [Turning it on](#turning-it-on)
- [Connecting an assistant](#connecting-an-assistant)
- [Reading and making changes](#reading-and-making-changes)
- [What an assistant can do](#what-an-assistant-can-do)
- [Disconnecting](#disconnecting)
- [What leaves your server](#what-leaves-your-server)
- [When it does not work](#when-it-does-not-work)

## Turning it on

It is off by default, and set in the config file only:

```yaml
mcp:
  enabled: true
  writes: true    # optional: let assistants make changes, off by default
```

Then give Streamline the address you reach it at, as an environment variable, and restart it:

```bash
STREAMLINE_PUBLIC_URL=https://streamline.example.com
```

That address decides how an app can sign in:

| `STREAMLINE_PUBLIC_URL` | How an app connects |
| --- | --- |
| `https://…` with no path | It signs in through Streamline (OAuth), or uses an [API key](Authentication-and-SSO#api-keys) |
| Not set, `http://…`, or with a path | API key only. The log says so at startup |

`mcp.enabled` is refused with `auth.mode: disabled`, where nobody has an account for an assistant to act as.

## Connecting an assistant

The address to give is your public address followed by `/mcp`, for example `https://streamline.example.com/mcp`. Your account page shows it in the **Assistants** section, with a button to copy it.

### Claude

Claude connects from Anthropic's servers, not from your computer or phone, so Streamline must be reachable from the internet over https on port 443.

On a personal plan:

1. Open [Connectors](https://claude.ai/customize/connectors), then **+ Add** and **Add custom connector**.
2. Enter the address and continue.
3. Choose **OAuth** as the sign-in method, then **Add**.
4. Approve the connection on the Streamline page that opens.

On a Team or Enterprise plan, an owner adds the connector under **Organization settings > Connectors** first, and each member then connects their own account. Anthropic's own [instructions](https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp) are the reference if a screen has changed.

If a firewall or a proxy filters who may reach Streamline, let in the [ranges Anthropic calls from](https://platform.claude.com/docs/en/api/ip-addresses): `160.79.104.0/21` and `153.61.216.0/21`. Your own browser must reach `/oauth/authorize` too, but that request comes from you.

### ChatGPT

ChatGPT also needs a public https address.

1. Open [Plugins](https://chatgpt.com/plugins), select the plus button, then **Add custom MCP server**.
2. Give it a name, and enter the address, `/mcp` included.
3. Set the authentication to OAuth, read the warning and create the plugin.
4. Install it, approve the connection on the Streamline page that opens, and type `@` in a new conversation to use it.

OpenAI's [instructions](https://developers.openai.com/apps-sdk/deploy/connect-chatgpt) are the reference. Whether your plan or workspace allows it is up to OpenAI and your workspace's settings.

### Claude Code and other local apps

An app running on your own computer only needs to reach Streamline itself, so a LAN address is enough with an API key. Create one at **Account settings → API keys**, *Read only* or *Full access*, then:

```bash
claude mcp add --transport http streamline https://streamline.example.com/mcp \
  --header "X-API-Key: $KEY"
```

Any MCP client that speaks *Streamable HTTP* and can send a header works the same way, with `X-API-Key: <key>` or `Authorization: Bearer <key>`. Over plain `http://` the key travels in clear: keep that to a network you trust.

With an https public address, leave the header out and the app signs in through your browser instead. Two kinds of app cannot and need a key: one that returns to an address of its own such as `cursor://…` or `http://[::1]`, and one that does not identify itself by a web page (a *client ID metadata document*).

An assistant running inside a web page of another site needs that site's origin in [`server.cors_origins`](Configuration-Reference#server).

### Behind a reverse proxy

Nothing special is needed: forward everything to Streamline as in [Reverse proxies](Authentication-and-SSO#reverse-proxies). If your proxy only lets some paths through, or puts a login page of its own in front, these must reach Streamline untouched, since the assistant calls them without your cookies:

| Path | What for |
| --- | --- |
| `/mcp` | The assistant's requests |
| `/oauth/token` | Getting and renewing its access |
| `/.well-known/oauth-protected-resource`, `/.well-known/oauth-protected-resource/mcp`, `/.well-known/oauth-authorization-server` | How the app finds where to sign in |

### The approval page

The page shows two things about the app. The **address** in large type is checked: the app proved it speaks for it. The **name** under it is only what the app calls itself. You then choose *Read only* or *Full access*.

When the app runs on your computer, Streamline cannot tell which program is asking and says so: approve only if you just started the connection yourself.

## Reading and making changes

A connection is one of two things: **Read only**, or **Full access**, which also makes changes. A change goes through only when all three of these allow it:

| Who decides | Where |
| --- | --- |
| The server | `mcp.writes` in the config file, for everyone |
| You | **Let assistants make changes** in the *Assistants* section of your account page, for all your assistants at once, API keys included |
| The connection | *Full access* on the approval page, or a *Full access* API key |

Your switch is on to begin with. Turned off, it applies from the next request: your connected apps stay connected and can only read, and show as *Full access, paused*. While the server's setting is off, the switch is locked and *Full access* cannot be chosen.

An assistant is not shown the tools it may not use, so it may answer that it has no way to add a title rather than that you turned changes off.

## What an assistant can do

Any connection can:

- search the library, and open a movie, a series and its seasons, an artist, an album, a book or a book series
- count titles and their size, by status, genre, year, quality, source, resolution and more
- list what was added last, the downloads in progress and the recent activity
- list your own requests
- look up a title that is not in the library

A *Full access* connection can also, depending on your [role](Authentication-and-SSO#roles-and-rbac):

| Role | Changes |
| --- | --- |
| `request_only` | File a request, for someone to approve. Nothing else |
| `member`, `admin` | Add a title, choose what is monitored, search your indexers for releases and download one of them |

It can never delete a title or a file, change a setting, manage users, approve a request or decide on a held download, whatever your role. It only downloads a release that one of your indexers returned, never a link or a magnet it read somewhere.

It does not replace the files you have, with one exception: when you switched a book to another edition, downloading that edition replaces the old one's file once the new one is imported.

In the counts, `unknown` means Streamline does not know (a file not analysed yet, for example), and `no file` that there is nothing on disk.

## Disconnecting

**Account → Assistants** lists your connected apps, with what each may do and when it was last used. **Disconnect** cuts one off at once. An admin can do the same from a user's page, and the user can connect it again. An account can have 20 apps connected.

An app also loses its access when:

- you change your password, or an admin resets it: every app is disconnected
- it has not been used for 30 days
- a renewal code it already used is presented again more than a minute later, which means a copy may be in someone else's hands

An assistant using an API key is not in that list: delete the key.

## What leaves your server

Whatever a tool answers goes to the company running the assistant, and into the conversation: titles, sizes, statuses, your requests, and, when you have it search for a release, the release names, your indexers' names and the release pages. It never gets a password, an API key or a download link: what it hands back to download a release is sealed, and only your Streamline can open it.

Text an assistant reads can try to steer it, including the overview of a film or the name of a release. Keep a connection *Read only* unless you want it to make changes, and let the assistant ask you before each one.

## When it does not work

| What you see | Why |
| --- | --- |
| The app says it cannot find the server, or `/mcp` answers `404` | `mcp.enabled` is off, or Streamline was not restarted |
| The app asks for an API key, or never opens the sign-in page | `STREAMLINE_PUBLIC_URL` is missing, is not `https://`, or has a path. Streamline logs *assistants can only connect to /mcp with an API key* at startup |
| *This app can't be checked* | Streamline reads a page on the app's own site and could not. It needs direct internet access for that: `HTTP_PROXY` is not used, and an address inside your network is refused |
| *This app asked for the wrong address* | The app wants to return somewhere it has not declared. Nothing was shared |
| *Too many connected apps* | Disconnect one of the 20 first |
| The approval stops working after you changed your password or signed out | Start again from the app |
| `429` | Too many invalid API keys from one address, counted together with those on `/api/v1` |
| It says it cannot make changes | One of the [three settings](#reading-and-making-changes) is off |
