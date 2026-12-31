# shelf

[![CI](https://github.com/kelpikz/shelf/actions/workflows/ci.yml/badge.svg)](https://github.com/kelpikz/shelf/actions/workflows/ci.yml)

`shelf` is a small self hostable software to upload and view static files.

```sh
shelf upload ./my-notes notes
# Now online at https://yourdomain.com/notes/
```
The site is currently live at https://files.ajitha.fyi

## Screenshots

**Upload a folder, then make it Public:**

![An upload in the terminal](assets/screenshots/cli-upload.png)

**The Index page lists the Public Sites:**

![The Index page](assets/screenshots/index-page.png)

**The Admin page manages Public, Unlisted, Private, and Archived Sites:**

![The Admin page](assets/screenshots/admin-page.png)

## Features

- **One command to upload.** Upload a file or a folder to a path. An upload to a path that is in use replaces the Site in one step.
- **Change one file.** Add or replace one file in a folder Site. All other files stay.
- **Public, Unlisted, and Private Sites.** A new Site is Private. Only the Owner can see it. When you make it Public, it shows on the Index page. When you make it Unlisted, anyone with the link can open it, but it is not on the Index page.
- **Archive and delete.** Archive takes a Site offline but keeps its files. Delete removes it permanently.
- **Download.** Get a copy of a Site, a folder in it, or one file back to your computer.
- **Upload checks.** Before an upload, the CLI finds broken links, links that start with `/`, and secrets such as API keys.
- **GitHub login.** One Owner only, and no sign-up. The CLI logs in through the browser, the same as `gh auth login`.
- **Admin page.** Manage Sites and CLI keys in the browser.
- **MCP for AI apps.** An AI app such as Claude can read, upload, and manage Sites, after your approval. See [mcp/README.md](mcp/README.md).
- **Small and simple.** One Go process, one SQLite file, and one Docker image. The MCP is a second image.

## The CLI

### Install

Download `shelf` for Windows, macOS, or Linux from the [latest release](https://github.com/kelpikz/shelf/releases/latest), and put it on your `PATH`. Or build it with the current stable Rust toolchain:

```sh
cargo install --path cli/shelf
```

### Log in

```sh
shelf config set --server https://files-admin.example.com   # your admin host
shelf login                                                  # opens the browser
shelf status
```

### Download a Site

```sh
shelf files notes                 # list the files and sizes in a Site
shelf files notes/img             # list the files in a folder of a Site
shelf fetch notes                 # download the Site to ./notes
shelf fetch notes/img ./pictures  # download a folder to ./pictures
shelf fetch notes/index.html      # download one file to ./index.html
```

- `shelf fetch` works for all Sites: Public, Unlisted, Private, and Archived.
- For one file, `shelf fetch` stops if that file already exists (it can write a new file into a folder that is not empty). For a folder, it stops if the target folder is not empty. Add `--force` to replace matching files while keeping other local files.

### Add or replace one file

```sh
shelf put <file> <site>/<file-path> [--yes] [--allow-secrets]

shelf put style.css notes/css/style.css  # add or replace css/style.css in notes
shelf put today.json news/data/          # a / at the end keeps the file name: data/today.json
```

- The Site must exist, and it must be a folder Site. `shelf put` keeps all other files, the Visibility, the Archived state, the name, and the description.
- If the file is already in the Site, `shelf put` asks before it replaces the file. Without a terminal, for example in a script, it stops. Add `--yes` to replace the file and accept warnings without a question.
- `shelf put` checks the file name and looks for secrets. If a found secret is not a real secret, add `--allow-secrets`. Then it is a warning, not an error.
- It does not check links or look for an `index.html`, because it does not see the whole Site. It refuses local files that start with `.`, and links to them.

**Warning:** `shelf upload` replaces the whole Site. It deletes the files in the Site that are not in your local folder. To change one file, use `shelf put`. To change many files, get the full Site with `shelf fetch` first.

### Rules for uploads

- A path is one level, with lower case letters, digits, and `-`.
- A folder must have an `index.html`.
- Files that start with `.` are not uploaded.
- By default, the limits are 10 MiB for the archive and 50 MiB after it is unpacked. The server sets them with `UPLOAD_MAX_BYTES` and `UPLOAD_MAX_UNPACKED_BYTES`, and the CLI gets them from the server.
- Links in HTML must be relative. A link that starts with `/` goes to the root of the host, not to your Site. The CLI warns you about these links.

## Run the server

### Deploy

The server and the MCP run as two Docker images, behind your own HTTPS proxy. Only the server uses a data volume; the MCP is stateless. See [deploy/README.md](deploy/README.md) for the steps.

You need:

- Three host names: one for the Sites, one for the Admin page, and one for the MCP.
- A [GitHub OAuth app](https://github.com/settings/developers) for the login.
- The email address and the numeric GitHub ID of the Owner.

[server/prod.example.env](server/prod.example.env) lists all the settings.

### Local development

You need Go and Rust.

```sh
# Server
cd server
cp local.example.env .env    # then fill in the values
go run .

# CLI, in a second terminal
cd cli
SHELF_URL=http://localhost:8080 cargo run -- status
```

With the local settings, the Admin page is at `http://localhost:8080` and the Sites are at `http://files.localhost:8080`.

### Database changes

Each change to the tables is a numbered pair of SQL files in [server/internal/store/migrations/](server/internal/store/migrations/):

```text
0003_add_tags.up.sql      # the change
0003_add_tags.down.sql    # undoes the change
```

- Add a new step with the next number. Never change or delete an `up` file that is on `main`. CI and the server check this.
- The tests run each `down` file, and check that a new database and an upgraded database have the same tables.
- The server runs new steps when it starts, after a backup. To see, back up, restore, or undo a change on the server, use `shelf-db`. See [deploy/README.md](deploy/README.md#database-migrations-and-backups).

### Tests

```sh
cd server && go test ./...
cd cli && cargo test
```

To test the real CLI with the real server, build the CLI first:

```sh
cargo build --manifest-path cli/Cargo.toml
cd server && SHELF_CLI_TEST_BIN=$PWD/../cli/target/debug/shelf go test -run TestRustCLI ./internal/server
```

CI runs the tests, the format and lint checks, the race detector, and a Docker build for each pull request. It also checks the Go and Rust dependencies for known security issues, each week too.

## How it works

```mermaid
flowchart LR
    cli["shelf CLI<br/>(Rust)"]
    browser["Browser"]

    subgraph droplet["Droplet"]
        nginx["nginx<br/>(HTTPS)"]
        subgraph docker["Docker container"]
            server["shelf server (Go)"]
            db[("SQLite")]
            files[("Site files")]
        end
    end

    cli -- "API + key" --> nginx
    browser -- "yourdomain.com" --> nginx
    browser -- "admin.yourdomain.com" --> nginx
    nginx --> server
    server --> db
    server --> files
```

**An upload, step by step:**

1. The CLI runs the Upload checks on your computer.
2. The CLI packs the files into one `tar.gz` archive and sends it to the API.
3. The server checks the archive limits, unpacks it into a new folder, and then switches the Site to that folder.
4. If something fails, the old Site stays online as it was.

## Repo layout

| Path | What it is |
|---|---|
| `server/` | The Go server: login, Admin page, API, Sites, and serving. |
| `cli/shelf/` | The Rust CLI. The command is `shelf`. |
| `cli/mcp/` | The Rust MCP server. The program is `shelf-mcp`. |
| `cli/core/` | The Rust library with the Upload checks, the packer, and the API client. |
| `deploy/` | How to run the server with Docker. |
| `Dockerfile`, `compose.yaml` | The image and the container settings. |
| `CONTEXT.md` | The glossary. |

## Licence

[MIT](LICENSE)
