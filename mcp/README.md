# The Shelf MCP

`shelf-mcp` lets an AI app do the work of the `shelf` CLI. MCP is the protocol that AI apps use to call tools.
To host it, see [deploy/README.md](../deploy/README.md#the-mcp-for-ai-apps).

## Tools

| CLI command | MCP tool | Access |
|---|---|---|
| `shelf status`, `shelf config get` | `shelf_status` | Read |
| `shelf login` | `shelf_login`, then `shelf_login_finish` | Write |
| `shelf logout` | `shelf_logout` | Write |
| `shelf set --name` | `shelf_set_device_name` | Write |
| `shelf list` | `shelf_list` | Read |
| `shelf info` | `shelf_info` | Read |
| `shelf files` | `shelf_list_files` | Read |
| `shelf fetch` | `shelf_fetch` | Read |
| `shelf info --name --description` | `shelf_set_info` | Write |
| `shelf public`, `unlisted`, `private` | `shelf_set_visibility` | Write |
| `shelf archive`, `unarchive` | `shelf_set_archived` | Write |
| `shelf check` | `shelf_check` | Read |
| `shelf upload` | `shelf_upload` | Write |
| `shelf delete` | `shelf_delete` | Write |
| `shelf config set`, `unset` | None. Set `SHELF_URL` on the MCP server. | |

No tool can change the server address. A bad instruction in a web page or a file could then send your files to a different server.

### Two permissions

1. **The AI app to the MCP.** You approve the app on Shelf's approval page. It shows if the app can only read, or can also change Sites. Read access (`shelf:read`) includes the file contents of all Sites: Public, Unlisted, Private, and Archived.
2. **The MCP to Shelf.** The MCP has its own CLI key. Ask the AI app to log in to Shelf. It calls `shelf_login` and shows you an address and a code. Approve the code. The key is on the Admin page as "Shelf MCP". It ends after 30 days, and then you log in again.

All the apps that you approve use the same key. If you cancel the key, no app can use the Site tools.
No tool returns the key.

### Uploads

- The app sends the contents of the files. The MCP cannot read files on your computer.
- The CLI's Upload checks run on the files. Errors stop the upload. For warnings, the app must set `accept_warnings`.
- To replace a Site, the app must set `replace`. To delete a Site, it must send the path two times.
- One request can have 16 MiB, which is approximately 12 MiB of images or other binary files. For larger Sites, use the CLI.

These arguments stop mistakes. They do not prove that you said yes, because the app sets them itself.
Keep the tool approvals of your AI app on for the write tools.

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

Add this line to `server/.env` one time:

```bash
MCP_RESOURCE_URL=http://localhost:8081/mcp
```

Then, from the repo root:

```bash
cd server
go run .
```

The OAuth routes stay disabled when `MCP_RESOURCE_URL` is unset.

## Start the MCP in terminal 2

From the repo root:

```bash
cd cli
cargo run -p shelf-mcp
```

It needs no settings for this test. It does not read `server/.env` or need the GitHub client secret.
It saves the key from `shelf_login` in `cli/.shelf-mcp-key.json`. Git ignores this file.

To change a setting, put it in `cli/.env`. Git ignores this file too.
`shelf-mcp` reads `.env` from the current folder. The `shelf` command does not. The defaults are:

| Setting | Default | Purpose |
|---|---|---|
| `SHELF_MCP_URL` | `http://localhost:8081/mcp` | The resource URL in OAuth requests and tokens. Must match `MCP_RESOURCE_URL`. |
| `SHELF_MCP_BIND` | `127.0.0.1:8081` | The local listener. |
| `SHELF_URL` | `http://localhost:8080` | The trusted Shelf issuer. |
| `SHELF_MCP_KEY_FILE` | `.shelf-mcp-key.json` | The file for the key from `shelf_login`. |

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
7. The MCP checks the opaque access token with Shelf's `/oauth/session` endpoint on every protected request. Shelf accepts only the token of a connection that you approved. The MCP checks the issuer, audience, scope, and expiry of the result.

Codes last one minute. Pending login requests last ten minutes.
Access tokens last up to 15 minutes. A grant lasts 30 days from the first exchange.
Refresh rotates the refresh token. It does not extend the grant's 30-day limit.
Reuse of an old refresh token revokes the whole grant.
Both tokens stop working when the grant is revoked.
Only hashes of credentials are stored in SQLite.

The Rust process sends access tokens only to the configured Shelf issuer, over HTTPS or local loopback HTTP.
It does not follow redirects or cache accepted tokens. If Shelf cannot check a token, the MCP refuses the request.
`/oauth/session` accepts only the token in the Authorization header. Browser cookies and CLI keys do not grant MCP access.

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
