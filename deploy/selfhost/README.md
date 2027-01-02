# Install Tollarch on one host

[中文](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/README.zh-CN.md)

> If you downloaded `tollarch-selfhost.tar.gz`, extract it in an empty directory and follow [Install from the release bundle](#install-from-the-release-bundle). For a Git checkout, follow [Install from source](#install-from-source). Decide between local accounts and OIDC before the first start. See [Installation and sign-in](https://github.com/caoergou/tollarch/blob/main/docs/guide/install.md).

This is the Compose setup, for a host that runs Tollarch for other people. For a first instance of your own, [one `docker run`](https://github.com/caoergou/tollarch/blob/main/docs/guide/install.md#start-a-new-instance) is enough. If you already run such an instance, stop here: the steps below create a second, empty one. They do not move its data, and they need the port that it holds.

## Start Tollarch

### Install from the release bundle

The `compose.yaml` in the bundle pins the image of that release. Put it in an empty directory. For OIDC, fill in `.env` first as described under [Use OIDC instead of local accounts](#use-oidc-instead-of-local-accounts). Then start Tollarch. The command returns when Tollarch is ready. If it fails, `docker compose logs tollarch` says why.

```sh
docker compose up -d --wait
```

With local accounts, which is the default, read the one-time setup code and continue with step 3 below. With OIDC there is no setup code and no setup page. The identity provider sends the browser back to the address in `TOLLARCH_PUBLIC_URL`, so set up [the public HTTPS address](#use-a-public-https-address) first, then open it and sign in through your identity provider.

```sh
docker compose exec tollarch tollarch-server setup-token
```

### Install from source

The repository copy of `compose.yaml` uses the local `tollarch` image and never pulls automatically. Build any local override before starting. For a verified registry release, set `TOLLARCH_IMAGE`, check the reference with `docker compose config --images` and fetch it with `docker compose pull --policy always tollarch`. The release bundle has its own file that pulls the pinned digest.

1. In the repository root, run `docker build -t tollarch .`. Copy `deploy/selfhost/compose.yaml` to an empty directory. Choose an unused Compose project name so existing volumes stay separate.
2. In that directory, set `COMPOSE_PROJECT_NAME=tollarch-pilot` and `TOLLARCH_IMAGE=tollarch` on separate lines in `.env`. Verify `docker compose config --images` prints `tollarch`. For OIDC, add the settings from [Use OIDC instead of local accounts](#use-oidc-instead-of-local-accounts) now, then start Tollarch. The command returns when Tollarch is ready.

   ```sh
   docker compose up -d --wait --pull never
   ```

   With local accounts, read the one-time setup code. With OIDC, skip this and step 3. Set up [the public HTTPS address](#use-a-public-https-address) first, then open it and sign in through your identity provider.

   ```sh
   docker compose exec tollarch tollarch-server setup-token
   ```

3. With local accounts, open [the setup page](http://localhost:8080/setup) on the Docker host and enter the one-time code. Create the administrator, download the credential sealing key and keep the backup outside the data volume. Set up HTTPS before inviting remote users. Then [connect a provider](https://github.com/caoergou/tollarch/blob/main/docs/guide/connect-provider.md) and [give a person or a service account access](https://github.com/caoergou/tollarch/blob/main/docs/guide/member-setup.md).

## Use a public HTTPS address

Put an HTTPS reverse proxy in front of Tollarch before inviting remote members. Point the proxy at `127.0.0.1:8080`, preserve the public `Host` and scheme, and disable response buffering for streaming. Keep Tollarch's own HTTP port on loopback. Set `TOLLARCH_PUBLIC_URL` in `.env` to the HTTPS origin, such as `https://ai.example.com`, and, with local accounts, open `/setup` at that address for a new installation. Set `TOLLARCH_TRUSTED_PROXIES` in `.env` to the reverse proxy's address or CIDR as seen by Tollarch (comma-separated, for example `127.0.0.1/32` or the internal proxy network CIDR) and have the proxy forward `X-Forwarded-For` or `X-Real-IP`, so sign-in, setup and connect-code rate limits count each client separately instead of sharing the proxy's address.

Optional settings and their defaults are listed in `.env.example`. Empty overrides retain the defaults. `TOLLARCH_PORT` changes the host port (default `8080`). If you change `TOLLARCH_PORT` and access Tollarch directly on that host port (without a reverse proxy), open `/setup` on that port or set `TOLLARCH_PUBLIC_URL` to match (for example `http://localhost:<port>`), because Tollarch inside the container cannot see the mapped host port. Apply changes with `docker compose up -d`.

## Use OIDC instead of local accounts

Choose OIDC before first setup. An initialized local installation cannot switch to OIDC in place. Register the public HTTPS origin plus `/auth/callback` with your identity provider. In `.env`, set `TOLLARCH_PUBLIC_URL`, `TOLLARCH_OIDC_ISSUER`, `TOLLARCH_OIDC_CLIENT_ID`, `TOLLARCH_OIDC_CLIENT_SECRET` and `TOLLARCH_ADMIN_SUB` (the exact `sub` of the administrator). Also set `TOLLARCH_SESSION_SECRET` (at least 32 bytes) and `TOLLARCH_CREDENTIAL_SEAL_KEY`. Tollarch skips local setup once OIDC is configured, so it shows no setup page and generates neither key.

`init-selfhost.sh` in the source repository is optional. Use it if you want it to prepare `.env` for OIDC or generate session and sealing keys you will manage. Local setup can generate and store both keys without the script.

## Back up the credential key

Download the credential key from the setup success page. That download works once; a second `POST /setup/backup` returns `404`, and restarting Tollarch before downloading ends it with `404` too. Closing the page only hides the download button; the backup stays available to that signed-in administrator session until it is downloaded or Tollarch restarts. If you missed it, copy the same key out of the `tollarch-keys` volume with `docker compose cp tollarch:/keys/credential-key tollarch-credential-key.txt` (or `docker cp <container>:/keys/credential-key tollarch-credential-key.txt` with `docker run`), then store it in a restricted secret store outside the Tollarch host and data volume and remove the local copy. If you supply `TOLLARCH_CREDENTIAL_SEAL_KEY`, back up that value instead. Keep the `tollarch-keys` volume as well as `tollarch-data`: the keys volume holds the generated keys, and without the sealing key Tollarch cannot decrypt saved upstream credentials or proxy secrets.

## Connect a private upstream

Tollarch blocks private and loopback destinations by default. In `.env`, set `TOLLARCH_EGRESS_ALLOW_CIDRS` to a comma-separated list of trusted upstream addresses or networks, for example `10.20.30.12/32,10.20.31.0/28`. Prefer a single host address. `TOLLARCH_ALLOW_LOOPBACK_EGRESS=1` also permits loopback destinations **inside Tollarch's network namespace**; leave it off unless the upstream is there. These settings allow Tollarch to reach additional internal services, so keep the list narrow and reserve changes for trusted operators. Link-local addresses in `169.254.0.0/16`, including cloud metadata endpoints, are always blocked.

## Memory for video

The Compose file sets no memory limit. At rest, Tollarch takes about 90 MiB. A video clip takes about ten times its size while its request is on the way: one clip of 7 MiB took up to 210 MiB in total, and eight at once up to 800 MiB. If you limit the memory of the container and members send video, use at least 1 GiB. With 256 MiB, two such clips at once end the process.

## Load signed packages

Signed packages add optional plugins, such as the usage readers in [tollarch-plugins](https://github.com/caoergou/tollarch-plugins). An installation without these steps loads none. The commands are for a Linux host.

1. Put [compose.extensions.yaml](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/compose.extensions.yaml) next to `compose.yaml`. The release bundle contains it.
2. Create the host directory and copy the packages you signed into it, here from `local/bundles`. Tollarch runs as user and group `65532`. The group gets read access, other accounts get none, and new files inherit the group.

   ```sh
   sudo install -d -m 2750 -o "$(id -u)" -g 65532 /srv/tollarch-extensions /srv/tollarch-extensions/reports
   install -m 0640 local/bundles/*.tollarch.json /srv/tollarch-extensions/
   ```

3. Add three lines to `.env`. The key is the base64-encoded DER public key that belongs to the signing key. Keep the signing key itself off this host. If you already use a `compose.override.yaml`, name it in `COMPOSE_FILE` too, between the other two: Compose stops loading it by itself once `COMPOSE_FILE` is set.

   ```env
   COMPOSE_FILE=compose.yaml:compose.extensions.yaml
   TOLLARCH_EXTENSION_HOST_DIR=/srv/tollarch-extensions
   TOLLARCH_EXTENSION_PUBLIC_KEY=<base64 public key>
   ```

4. Start Tollarch with the same `docker compose up -d` command as before, then open **Plugins**. Compose mounts the directory read-only and refuses to start when the directory or the key is not set. `COMPOSE_FILE` keeps the packages in later commands, upgrades included, as long as you do not pass `-f`: a command with `-f` uses only the files it names. A value exported in the shell wins over `.env`, so run `docker compose` in a shell where `TOLLARCH_EXTENSION_PUBLIC_KEY` and `TOLLARCH_EXTENSION_HOST_DIR` are not set to something else. New and replaced files need no restart.

Usage reports go into `reports/` with mode `0640`. The tools in tollarch-plugins write mode `0600`, which Tollarch cannot read. Use `--group-readable` where a tool has it, or run `chmod 0640` on the report after each write. A collector with its own account must run with group `65532` and own `reports/`. It can then write reports and cannot change packages.

```sh
sudo install -d -m 2750 -o <collector> -g 65532 /srv/tollarch-extensions/reports
```

The log does not say why a package is missing. Use the message in the console.

| Message | What to check |
| --- | --- |
| The package directory or signing key is unavailable. | The key is base64-encoded DER, not PEM. The directory has group `65532` and mode `2750`. |
| Invalid packages skipped | The public key belongs to the key that signed the packages. The files have group `65532` and mode `0640`. |
| No matching plugins, and nothing else | The directory contains `*.tollarch.json` files. |
| Could not complete the request, after **Connect report** | The source name is the file name without `.usage.json`. The report has group `65532` and mode `0640`. |

## Upgrade and restore

Keep the previous image tag and your credential sealing key before changing `TOLLARCH_IMAGE` and recreating the container. Tollarch saves a SQLite snapshot before opening an existing database with a different program version or applying a data migration. Look under `/var/lib/tollarch/backups/pre-<old-version>-<UTC>.db` in the data volume. `unknown` means the database predates version tracking; use the previous image tag you recorded. If Tollarch cannot save the snapshot or finds newer data it cannot read, it refuses to start.

After a successful start, Tollarch keeps the five most recent snapshots by default. Failed starts reuse the original snapshot for that upgrade without deleting older snapshots. Set `TOLLARCH_BACKUP_RETENTION` (a positive integer) or `TOLLARCH_BACKUP_DIR` (a directory name within the data volume) in `.env`. Compose passes both settings to Tollarch; an unset or empty value uses the default. A directory you create yourself must be writable by Tollarch and have mode `0700`.

Automatic snapshots live on the same volume as the database. Copy backups off the host so they survive loss of the volume.

To restore a snapshot:

1. Run `docker compose stop tollarch` and make sure no other process is using the data volume. Before replacing any files, save a separate copy of the current database and any sidecar files.
2. From a shell with access to the stopped container's data volume, copy the chosen snapshot to `tollarch.db.restore` in the volume root, preserving owner and mode (`0600`). Remove `tollarch.db-wal`, `tollarch.db-shm` and `tollarch.db-journal` if present, then rename `tollarch.db.restore` over `tollarch.db`. If you configured a different database path, use that path and its matching sidecar names.
3. Set `TOLLARCH_IMAGE` back to the snapshot's program version in `.env` and run `docker compose up -d --pull never tollarch`. Keep the original sealing key available. Verify that an existing personal key works, historical usage is visible, and the upstream connection can still use its saved credential.
