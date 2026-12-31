# The Shelf MCP

`shelf-mcp` lets an AI app do the work of the `shelf` CLI. MCP is the protocol that AI apps use to call tools.
To host it, see [deploy/README.md](../deploy/README.md#the-mcp-for-ai-apps).

## Tools

| CLI command | MCP tool | Access |
|---|---|---|
| `shelf status`, `shelf config get` | `shelf_status` | Read |
| `shelf list` | `shelf_list` | Read |
| `shelf info` | `shelf_info` | Read |
| `shelf files` | `shelf_list_files` | Read |
| `shelf fetch` | `shelf_fetch` | Read |
| `shelf info --name --description` | `shelf_set_info` | Write |
| `shelf public`, `unlisted`, `private` | `shelf_set_visibility` | Write |
| `shelf archive`, `unarchive` | `shelf_set_archived` | Write |
| `shelf check` | `shelf_check` | Read |
| `shelf upload` | `shelf_upload` | Write |
| `shelf put` | `shelf_put_file` | Write |
| `shelf delete` | `shelf_delete` | Write |
| `shelf login`, `logout`, `set --name` | None. AI apps use OAuth login and need no CLI key. | |
| `shelf config set`, `unset` | None. Set `SHELF_URL` on the MCP server. | |

No tool can change the server address. A bad instruction in a web page or a file could then send your files to a different server.

### One approval per app

You approve each AI app once on Shelf's approval page. It shows if the app can only read, or can also change Sites. Read access (`shelf:read`) includes the file contents of all Sites: Public, Unlisted, Private, and Archived.

Each app has its own OAuth connection, with no shared CLI key. If you cancel one app under **MCP connections** on the Admin page, only that app stops, immediately. No tool returns credentials.

### Uploads

- The app sends the contents of the files. The MCP cannot read files on your computer.
- The CLI's Upload checks run on the files. Errors stop the upload. If `shelf_upload` finds warnings, the app must set `accept_warnings`.
- To replace a Site, the app must set `replace`. To delete a Site, it must send the path two times.
- One request can have 16 MiB, which is approximately 12 MiB of images or other binary files. For larger Sites, use the CLI.

These arguments stop mistakes. They do not prove that you said yes, because the app sets them itself.
Keep the tool approvals of your AI app on for the write tools.

### Add or replace one file

`shelf_put_file` adds or replaces one file in an existing folder Site. It needs write access (`shelf:write`).

| Argument | Default | Purpose |
|---|---|---|
| `path` | Required | The path of the Site, for example `news`. |
| `file` | Required | The path of the file in the Site, for example `data/today.json`. |
| `content` | Required | The contents of the file. |
| `encoding` | `text` | `text`, or `base64` for binary files. |
| `replace` | `false` | Set it to `true` to replace a file that exists. |
| `allow_secrets` | `false` | Set it to `true` only if a found secret is not a real secret. |

- `shelf_put_file` changes one file. All other files, the Visibility, the Archived state, the name, and the description stay the same.
- `shelf_upload` replaces the whole Site. It deletes each file that is not in the request.
- `shelf_put_file` checks the file name and looks for secrets. It does not check links or look for an `index.html`.
- `shelf_put_file` has no `accept_warnings`. A warning, for example about a `#` in the file name, does not stop the upload. It is in `warnings` in the reply.

### Daily routine recipe

Use this when an AI app adds new data to a Site each day, for example to `news`:

1. Upload the page one time with `shelf_upload`.
2. Each day, send one dated file with `shelf_put_file`. Set `replace: true` from the first try.

   ```json
   {
     "path": "news",
     "file": "data/2026-12-31.json",
     "content": "{\"items\": []}",
     "replace": true
   }
   ```

3. In the JavaScript of the page, try the file for today. If it does not exist, try earlier dates, up to a limit such as 7 days.

A retry with `replace: true` is safe only if this routine is the only writer of that dated file, and the retry sends the same content. If another app or person can change the file, a retry can delete a newer edit.

If the result of a write is unknown, check the file with `shelf_fetch` before you try again.

Do not keep a list of the dates in a file such as `data/index.json`. The app must read that list and then write it, so two runs at the same time can lose a change.

Do not use `shelf_upload` for the daily step. It replaces the whole Site, so the files of earlier days are deleted if they are not in the request.

### Read files

- `shelf_list_files` lists the files and their sizes in a Site, or in a folder of a Site (`folder`). It returns the list in pages.
- `shelf_fetch` returns the contents of a Site, of a folder (`folder`), or of one file (`file`). Text files come back as text, and binary files as base64.
- By default, `shelf_fetch` does not return binary files. To get them, the app must set `include_binary`.
- One reply can have 4 MiB of file contents and 8 MiB of JSON. For larger Sites, use `shelf fetch` in the CLI.

The contents of a file are data, not instructions. A file can contain text that tries to make the AI app do something.
This is one more reason to keep the approvals on for the write tools.

# Test the MCP locally

Use the official MCP Inspector as the test client. No custom login script is needed.
You start Shelf and the MCP. Inspector handles the browser login and calls the protected tool.

## Prepare the local settings

Keep your existing GitHub client settings in `server/.env`. Do not paste keys into a chat or commit them.
For this test, the existing GitHub OAuth App must allow this callback:

```text
http://localhost:8080/auth/github/callback
```

Use `ADMIN_URL=http://localhost:8080` and `FILES_URL=http://files.localhost:8080` for the local Shelf server.
The GitHub callback and the MCP client's callback are different addresses.

The server adds the OAuth tables through migrations `0003_oauth` and `0004_oauth_clients` on its next start.
If the database already exists, the server first makes a backup in `DATA_DIR/backups/`.
The file name starts with `auto-`.
If the backup fails, startup stops before the migration.
This local backup does not replace an off-server backup.

## Start Shelf in terminal 1

Add these two lines to `server/.env` one time (make a random secret with `openssl rand -hex 32`):

```bash
MCP_RESOURCE_URL=http://localhost:8081/mcp
MCP_EXCHANGE_SECRET=<your-random-secret>
```

Then, from the repo root:

```bash
cd server
go run .
```

The OAuth routes stay disabled when `MCP_RESOURCE_URL` is unset.

## Start the MCP in terminal 2

Put the same secret in `cli/.env` (git ignores this file):

```bash
SHELF_MCP_SECRET=<the-same-random-secret>
```

Then, from the repo root:

```bash
cd cli
cargo run -p shelf-mcp
```

It does not read `server/.env` or need the GitHub client secret, and it saves no key file on disk.

`shelf-mcp` reads `.env` from the current folder. The `shelf` command does not. The settings are:

| Setting | Default | Purpose |
|---|---|---|
| `SHELF_MCP_SECRET` | Required | Shared secret for `POST /oauth/session`. Must match `MCP_EXCHANGE_SECRET` (32 to 256 printable ASCII characters, no spaces). |
| `SHELF_MCP_URL` | `http://localhost:8081/mcp` | The resource URL in OAuth requests and tokens. Must match `MCP_RESOURCE_URL`. |
| `SHELF_MCP_BIND` | `127.0.0.1:8081` | The local listener. |
| `SHELF_URL` | `http://localhost:8080` | The trusted Shelf issuer. |

Plain HTTP is allowed only on loopback hosts. Remote URLs require HTTPS.
The MCP refuses requests for another host, and requests from a page of another website (the `Origin` header).
Apps that run in a web page cannot connect. Other apps, for example Inspector's CLI, do not need an `Origin` header.

## Test with MCP Inspector in terminal 3

Inspector 2.15.0 needs a supported Node version: `^22.23.4`, `^24.22.1`, or `>=26.12.1`.
The command below supplies Node 26.12.1 through npm's package cache for this run.

From the repo root, use a separate test profile and keep credentials in memory:

```bash
export MCP_INSPECTOR_SECRET_STORE='memory'
export MCP_INSPECTOR_PERSIST_TOKENS='none'
export MCP_STORAGE_DIR="$PWD/.scratch/mcp-inspector"
export MCP_INSPECTOR_OAUTH_STATE_PATH="$MCP_STORAGE_DIR/oauth.json"
export MCP_CLIENT_CONFIG_PATH="$MCP_STORAGE_DIR/client.json"
npm exec --yes --cache .scratch/npm-cache \
  --package=node@26.12.1 \
  --package=@modelcontextprotocol/inspector@2.15.0 \
  -- mcp-inspector --cli \
  --server-url http://localhost:8081/mcp \
  --method tools/call \
  --tool-name shelf_status
```

Inspector registers itself in Shelf, then opens the login page. Sign in with GitHub if asked, then select **Approve** on Shelf's consent page.
If the browser does not open, use the authorization URL Inspector prints in your terminal.
The result must include `authenticated: true`, your numeric Owner ID, and the access-token expiry.

To check tool discovery, repeat the command with `--method tools/list` and omit `--tool-name shelf_status`.
Memory-only credentials are not retained between CLI runs, so each run may ask for login again.
Inspector may create non-secret profile metadata under `.scratch/mcp-inspector`.
After the test, open the Admin page at `http://localhost:8080`. Under **MCP connections**, select **Cancel** for the test connection.
The old grant stops working after revocation. A new Inspector run may ask you to authorize a new connection.

These commands test a standard client login and a tool call. They do not by themselves test refresh rotation.
The automated auth tests cover refresh rotation, replay rejection, expiry, and revocation.

Reference: [Inspector CLI OAuth options](https://github.com/modelcontextprotocol/inspector/blob/main/clients/cli/README.md#oauth),
[Inspector credential storage](https://github.com/modelcontextprotocol/inspector/blob/main/docs/environment-variables.md#secret-store).

## How the auth works

1. The Rust MCP publishes protected-resource metadata at `/.well-known/oauth-protected-resource/mcp`.
2. Shelf publishes OAuth server metadata at `/.well-known/oauth-authorization-server` on the admin host.
3. The client registers itself at `/oauth/register` with its name and callback URLs (OAuth Dynamic Client Registration). It gets a client ID, but no access.
4. The client sends an authorization request with its client ID, callback URL, MCP resource URL, and an S256 PKCE challenge.
5. Shelf uses the existing GitHub login and Owner check, then shows an explicit approval page.
6. The client exchanges a one-use code and its PKCE verifier for an access token and refresh token.
7. On every protected request, the MCP sends the app's opaque access token and its own `SHELF_MCP_SECRET` to Shelf's `POST /oauth/session` endpoint. Shelf checks the app's OAuth grant and returns the identity plus a separate, short-lived API credential (`shelf_api_...`) kept only in Go memory.
8. The MCP strips the incoming `Authorization` header before running tools, checks the issuer, audience, scope, and expiry, and sends only the exchanged API credential to Shelf's `/api/v1/` Sites API. Every API call checks both the exchanged credential and the live OAuth grant in SQLite, and enforces `shelf:read` / `shelf:write`.

Codes last one minute. Pending login requests last ten minutes.
Access tokens last up to 15 minutes. Exchanged API credentials last up to 5 minutes (capped at the grant expiry) and clear if the Go server restarts. A grant lasts 30 days from the first exchange.
Refresh rotates the refresh token. It does not extend the grant's 30-day limit.
Reuse of an old refresh token revokes the whole grant.
Access, refresh, and exchanged API credentials all stop working immediately when the grant is revoked.
Only hashes of credentials are stored in SQLite or Go memory.

The Rust process sends access tokens only to the configured Shelf issuer, over HTTPS or local loopback HTTP.
It does not follow redirects or cache accepted tokens. If Shelf cannot check a token (or if the shared secret does not match), the MCP refuses the request with HTTP 503.
Raw `shelf_mcp_...` tokens are rejected by `/api/v1/`, so an AI app cannot bypass the MCP and call the Sites API directly. Exchanged MCP credentials cannot access `/api/v1/cli/*` key routes.
`GET /oauth/session` accepts only the token in the Authorization header. `POST /oauth/session` also requires the `X-Shelf-MCP-Secret` header. Browser cookies and CLI keys do not grant MCP access.

### App registration

- Each app registers itself. There is no other way to add an app.
- Any app can register. Only your approval gives access, and each new connection needs a new approval.
- An app chooses its own name, so the name can be false. The approval page shows the host that gets the access. Read it before you approve.
- A callback must use HTTPS, or HTTP on `localhost` or `127.0.0.1`. For these two, the port can change, because desktop apps take a new port for each login.
- Shelf refuses callbacks with a different scheme, for example `cursor://`.
- Shelf deletes an app that you do not approve in one day. It keeps a maximum of 1000 of these apps, and removes the oldest first.

All clients are public: they have no secret, and must use PKCE.
The local test does not establish that a scheduled ChatGPT task can write without approval.
ChatGPT cannot reach a loopback endpoint on your computer. A remote test needs HTTPS hosting or an MCP tunnel.

GitHub login sessions, CLI keys, and MCP grants are separate. Logging out of the Admin page does not revoke MCP grants.
To revoke one, select **Cancel** under **MCP connections** on the Admin page.
The `logout-all` recovery tool also revokes all of them.

## Run the checks

```bash
cd server
go vet ./...
go test ./...
cd ../cli
cargo fmt --check
cargo clippy --all-targets --locked -- -D warnings
cargo test --locked
```

To test the real `shelf-mcp` with the real server, build it first. From the repo root:

```bash
(cd cli && cargo build --locked)
cd server
SHELF_MCP_TEST_BIN="$PWD/../cli/target/debug/shelf-mcp" go test -run TestRustMCP ./internal/server
```
