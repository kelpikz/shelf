# Run shelf with Docker

Run these commands from the repo root on the Linux droplet.
Install Docker Engine and the Compose plugin first.
Keep the existing nginx on the host.

## Set the config

```sh
cp server/prod.example.env .env
chmod 600 .env
```

Edit `.env` and replace the example Owner and GitHub values.
Use the Owner's numeric GitHub ID and verified email address.
Set `ADMIN_URL` and `FILES_URL` to the public HTTPS addresses, with no path or trailing slash.
Set `MCP_RESOURCE_URL` to the public HTTPS address of the MCP, with `/mcp` at the end, and set `MCP_EXCHANGE_SECRET` to a random secret (`openssl rand -hex 32`). See [The MCP for AI apps](#the-mcp-for-ai-apps).
Set the GitHub OAuth app callback URL to:

```text
https://files-admin.ajitha.fyi/auth/github/callback
```

The example config caps total Site file bytes at 1 GiB.
The server reserves space for a full upload (`UPLOAD_MAX_UNPACKED_BYTES`, 50 MiB by default) before it accepts another upload.
It also leaves at least 1 GiB of free disk space, plus space for file and folder entries.
Adjust `SITE_STORAGE_MAX_BYTES` and `UPLOAD_MIN_FREE_BYTES` for your disk.
The Site quota excludes SQLite and container logs. It is not a limit on the Docker volume itself.

Compose fixes `DATA_DIR=/data` and the container port at `8080`.
The named volume `shelf_data` holds SQLite and Site files.
A new volume starts empty. The local `server/data` folder does not move into it.
Run only one shelf container with this volume.

## Build the images

```sh
docker compose config --quiet
docker compose build --pull
```

This builds two images: `shelf:local` and `shelf-mcp:local`.
The first one includes the server, the `logout-all` recovery tool, and the `shelf-db` database tool.
The Rust CLI stays on your computer.
Build on a machine with the same CPU architecture as the droplet.
The Rust build of the MCP needs much memory. If the 1 GB droplet cannot build the images, build them on another Linux Docker host:

```sh
docker compose build --pull
docker image save -o /tmp/shelf-images.tar shelf:local shelf-mcp:local
```

Copy `/tmp/shelf-images.tar` to the droplet outside the repo, then load it:

```sh
docker image load -i /path/to/shelf-images.tar
```

Copy the Compose file and your private `.env` to the droplet too.
The start command below uses the images you built or loaded.

## Create the containers

To create the containers and volumes without starting them:

```sh
docker compose create --no-build
docker compose ps --all
```

For a new local setup, copy `server/local.example.env` to `server/.env` and fill in the values.
Keep your existing `server/.env` if it is already configured. If it has no `MCP_RESOURCE_URL`, add `MCP_RESOURCE_URL=http://localhost:8081/mcp` and `MCP_EXCHANGE_SECRET` (make one with `openssl rand -hex 32`).
For local Docker use, add `--env-file server/.env` after `docker compose` in each command.
Also add `shelf` at the end of the build, create, and start commands, because the MCP container needs an HTTPS address.
To run the MCP locally, see [mcp/README.md](../mcp/README.md#test-the-mcp-locally).
The local volume starts empty. It does not copy your existing development data.

## Connect your proxy

Configure nginx separately on the droplet.
The container publishes HTTP at `127.0.0.1:8080` on the Docker host.
Forward both shelf hosts there and preserve the original `Host` header.
Use the public HTTPS addresses in `.env`.

The upload API accepts up to `UPLOAD_MAX_BYTES` (10 MiB by default).
It has a deadline of `UPLOAD_TIMEOUT_SECONDS` (120 by default), plus 30 seconds to send an error response.
The CLI gets these values from the server, so set them only in `.env`.
Allow for these limits in your proxy:

- Set `client_max_body_size` above `UPLOAD_MAX_BYTES`. The nginx default is 1 MB.
- Set `proxy_read_timeout` and `proxy_send_timeout` above `UPLOAD_TIMEOUT_SECONDS` plus 30 seconds. The nginx default is 60 seconds.

Disable automatic upload retries and preserve the server's cache headers.

## Start and check shelf

These commands start the server and the MCP. Run them when you are ready to deploy.

```sh
docker compose up -d --no-build
docker compose logs --tail=50
curl --fail http://127.0.0.1:8080/healthz
```

The health request returns `ok`. This checks local HTTP access, not GitHub login or uploads.
After you configure nginx, check `/healthz` through both public HTTPS hosts too.
Open the Admin page and complete GitHub login.
Run `shelf login` on your computer, then upload a test Site.
Check replacement, Public, Unlisted, and Private Visibility, archive, unarchive, and delete.
The signed-in Owner can open Private and Archived Sites. Visitors get 404 for both.
Log out of the Admin page and confirm that Owner viewing access ends.

The container runs as UID and GID `65532`. Its root filesystem is read-only.
Only `/data` is writable. A fresh named volume gets the required ownership from the image.
If you use an existing volume, check its ownership before you start the container.

## The MCP for AI apps

The MCP is a second container, and it starts together with shelf. It lets an AI app upload and manage Sites. See [mcp/README.md](../mcp/README.md) for the tools.

### Set it up

1. Make a DNS record for a third host, for example `files-mcp.ajitha.fyi`, and get its HTTPS certificate.
2. Set the MCP address and a random shared secret in `.env` (make a secret with `openssl rand -hex 32`):

   ```sh
   MCP_RESOURCE_URL=https://files-mcp.ajitha.fyi/mcp
   MCP_EXCHANGE_SECRET=<your-random-secret>
   ```

3. Add the host to nginx. Put the `limit_req_zone` line in the `http` block:

   ```nginx
   limit_req_zone $binary_remote_addr zone=shelf_mcp:1m rate=2r/s;

   server {
       listen 443 ssl;
       server_name files-mcp.ajitha.fyi;
       # ssl_certificate and ssl_certificate_key: the same as for your other hosts

       client_max_body_size 17m;       # above the 16 MiB limit of the MCP
       location / {
           limit_req zone=shelf_mcp burst=20 nodelay;
           proxy_pass http://127.0.0.1:8081;
           proxy_set_header Host $host;   # the MCP refuses all other hosts
           proxy_read_timeout 200s;       # above UPLOAD_TIMEOUT_SECONDS plus 60 seconds
           proxy_send_timeout 200s;       # a large request waits for the one before it
           proxy_next_upstream off;       # do not repeat an upload
       }
   }
   ```

4. The login addresses are open to the internet. Limit their request rate on the **admin** host.
   Put the first line in the `http` block, and the two `location` blocks in the `server` block of `files-admin.ajitha.fyi`:

   ```nginx
   limit_req_zone $binary_remote_addr zone=shelf_oauth:1m rate=5r/s;

   location /oauth/ {
       limit_req zone=shelf_oauth burst=20 nodelay;
       proxy_pass http://127.0.0.1:8080;
       proxy_set_header Host $host;
       proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
   }

   # The MCP checks each request here. No limit_req.
   location = /oauth/session {
       proxy_pass http://127.0.0.1:8080;
       proxy_set_header Host $host;
       proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
   }
   ```

   All the checks at `/oauth/session` come from one address, the droplet. With a limit there, strangers who send bad tokens to the MCP can block your AI apps.

### Start and check it

If you changed `.env`, start the containers again to read the new settings:

```sh
docker compose up -d --no-build
docker compose logs --tail=50 mcp
curl --fail http://127.0.0.1:8081/healthz
curl --fail https://files-mcp.ajitha.fyi/.well-known/oauth-protected-resource/mcp
```

The MCP sends its requests to `ADMIN_URL`, so the droplet must be able to open its own public address:

```sh
curl --fail https://files-admin.ajitha.fyi/healthz
```

### Connect an AI app

All apps use the same address: `https://files-mcp.ajitha.fyi/mcp`. The app registers itself in Shelf, so you do not need a client ID or a secret.

- **Claude:** add a custom connector with the address.
- **Claude Code:** run this command, then use `/mcp` to log in:

  ```sh
  claude mcp add --transport http shelf https://files-mcp.ajitha.fyi/mcp
  ```

- **ChatGPT, Gemini, and other apps:** find the page for a custom MCP server or a custom connector, and give it the address.

Shelf shows an approval page. Read where the access goes before you approve, because any app can call itself "Claude".
After you approve once, the app can list and manage Sites immediately. No second CLI login is needed.

If the app says that Shelf does not know it, remove Shelf from the app and add it again.
Shelf forgets an app that you do not approve in one day.

An app that cannot register itself cannot connect.

The MCP container is stateless and uses no persistent data volume.
To stop only the MCP, run `docker compose stop mcp`. To cancel access for one app, open the Admin page and select **Cancel** under **MCP connections**.

### Upgrade from an older MCP with a CLI key

1. Add `MCP_EXCHANGE_SECRET` to `.env` (generate one with `openssl rand -hex 32`).
2. Deploy the Go `shelf` server first, then rebuild and start `mcp`.
3. Open the Admin page and cancel the old MCP CLI key (for example "Shelf MCP"). `logout-all` does not cancel CLI keys.
4. Refresh the Shelf connector in ChatGPT or Claude so the removed login tools disappear.
5. Optionally remove the unused old volume with `docker volume rm shelf_mcp-data`. Never run `docker compose down -v`, because `-v` also deletes `shelf_data` (your SQLite database and all Site files).

## Stop or update shelf

The volume exists outside the container. A replacement container mounts the same `shelf_data` volume at `/data`.
On the same Docker host, a redeploy keeps the database and Site files.
Keep the Compose project name `shelf` to use this volume.
An image rebuild does not change the stored data.
A new server can run database migrations when it starts. See [Database migrations and backups](#database-migrations-and-backups).

A different Docker host has different volumes. Transfer the data separately if you move to another droplet.
Docker Desktop stores local volumes in its Linux virtual machine. These volumes do not sync to the droplet.

To stop the server and keep its data:

```sh
docker compose down
```

Do not add `--volumes` or `-v`. Those flags delete the database and all Site files.

If your `.env` is from before the MCP, first add `MCP_RESOURCE_URL` and `MCP_EXCHANGE_SECRET`. Without them, all `docker compose` commands stop with an error, and the running containers continue.

To update, build or load the new images, then run:

```sh
docker compose up -d --no-build
docker compose logs --tail=50
```

Expect a short outage during the update.

To end all browser sessions and MCP connections with the existing recovery tool:

```sh
docker compose exec shelf /app/logout-all
```

This command changes the database. It also ends the linked Owner viewing sessions.
It does not cancel CLI keys.

## Database migrations and backups

When the server starts, it runs the pending migrations.
If the database already exists, it first makes a backup in `/data/backups/`.
If the backup fails, the server stops and changes nothing.
The server keeps the newest 5 of these `auto-*` backups.

The server does not start if the database does not match its migrations.
For example, the database is newer than the image, or an old migration was changed.
The log shows the cause. Nothing is changed.

Use `shelf-db` to see the state and to make, restore, or undo changes:

```sh
docker compose exec shelf /app/shelf-db status    # migrations, backups, waiting restore
docker compose exec shelf /app/shelf-db backup    # a manual backup; the server can run
```

To restore a backup:

```sh
docker compose exec shelf /app/shelf-db restore manual-20261221-063102.db
docker compose restart shelf
```

At the start, the server saves the current database as a `before-restore-*` backup, then uses the restored one.
A restore loses all changes made after that backup.

**Warning:** Sites that you uploaded or replaced after the backup are lost, with their files.
At start, the server deletes Site folders that the restored database does not know.
A replaced Site points to its old folder, which is already gone, so it shows 404.
After the restore, upload these Sites again.

To undo the last migration (for example, to go back to an older image):

```sh
docker compose stop shelf
docker compose run --rm --entrypoint /app/shelf-db shelf down          # shows what it undoes
docker compose run --rm --entrypoint /app/shelf-db shelf down --yes
```

Run `down` with the newer image, because the older image does not know the newer migrations.
Then start the older image. `down` makes a `before-down-*` backup first.
An undo can lose data, for example the values in a column that it removes.

Only `auto-*` backups are removed. Delete old `manual-*`, `before-down-*`, and `before-restore-*` backups yourself.
Old `shelf.db.bak-*` files from the earlier migration system are next to `shelf.db`. You can delete them.

These backups hold only the database, and they are on the same volume.
They do not hold the Site files, and a disk failure loses them too.
To keep a full copy somewhere else, stop shelf and copy the complete volume:

```sh
docker compose stop shelf
docker run --rm -v shelf_data:/data:ro -v "$PWD":/backup busybox \
  tar czf /backup/shelf-data-$(date +%F).tar.gz -C /data .
docker compose start shelf
```

Then copy the `.tar.gz` file off the droplet. Do not copy only `shelf.db` while SQLite is running.

## References

- [Docker Compose service settings](https://docs.docker.com/reference/compose-file/services/)
- [Distroless runtime images](https://github.com/GoogleContainerTools/distroless)
