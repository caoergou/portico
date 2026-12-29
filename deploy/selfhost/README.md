# Install Portico on one host

[中文](https://github.com/caoergou/portico/blob/main/deploy/selfhost/README.zh-CN.md)

> This file ships alone in the release bundle, so its links point to the repository. Before the first public release (v0.1.0) there is no bundle. Use **Install from source** below. [Installation and sign-in](https://github.com/caoergou/portico/blob/main/docs/guide/install.md) has the full steps. Decide between local accounts and OIDC before the first start.

This is the Compose setup, for a host that runs Portico for other people. For a first instance of your own, [one `docker run`](https://github.com/caoergou/portico/blob/main/docs/guide/install.md#start-a-new-instance) is enough. If you already run such an instance, stop here: the steps below create a second, empty one. They do not move its data, and they need the port that it holds.

## Start Portico

### Install from the release bundle

The `compose.yaml` in the bundle pins the image of that release. Put it in an empty directory. For OIDC, fill in `.env` first as described under [Use OIDC instead of local accounts](#use-oidc-instead-of-local-accounts). Then start Portico. The command returns when Portico is ready. If it fails, `docker compose logs portico` says why.

```sh
docker compose up -d --wait
```

With local accounts, which is the default, read the one-time setup code and continue with step 3 below. With OIDC there is no setup code and no setup page. The identity provider sends the browser back to the address in `PORTICO_PUBLIC_URL`, so set up [the public HTTPS address](#use-a-public-https-address) first, then open it and sign in through your identity provider.

```sh
docker compose exec portico portico-server setup-token
```

### Install from source

The repository copy of `compose.yaml` uses the local `portico` image and never pulls automatically. Build any local override before starting. For a verified registry release, set `PORTICO_IMAGE`, check the reference with `docker compose config --images` and fetch it with `docker compose pull --policy always portico`. The release bundle has its own file that pulls the pinned digest.

1. In the repository root, run `docker build -t portico .`. Copy `deploy/selfhost/compose.yaml` to an empty directory. Choose an unused Compose project name so existing volumes stay separate.
2. In that directory, set `COMPOSE_PROJECT_NAME=portico-pilot` and `PORTICO_IMAGE=portico` on separate lines in `.env`. Verify `docker compose config --images` prints `portico`. For OIDC, add the settings from [Use OIDC instead of local accounts](#use-oidc-instead-of-local-accounts) now, then start Portico. The command returns when Portico is ready.

   ```sh
   docker compose up -d --wait --pull never
   ```

   With local accounts, read the one-time setup code. With OIDC, skip this and step 3. Set up [the public HTTPS address](#use-a-public-https-address) first, then open it and sign in through your identity provider.

   ```sh
   docker compose exec portico portico-server setup-token
   ```

3. With local accounts, open [the setup page](http://localhost:8080/setup) on the Docker host and enter the one-time code. Create the administrator, download the credential sealing key and keep the backup outside the data volume. Set up HTTPS before inviting remote users. Then [connect a provider](https://github.com/caoergou/portico/blob/main/docs/guide/connect-provider.md) and [give a person or a service account access](https://github.com/caoergou/portico/blob/main/docs/guide/member-setup.md).

## Use a public HTTPS address

Put an HTTPS reverse proxy in front of Portico before inviting remote members. Point the proxy at `127.0.0.1:8080`, preserve the public `Host` and scheme, and disable response buffering for streaming. Keep Portico's own HTTP port on loopback. Set `PORTICO_PUBLIC_URL` in `.env` to the HTTPS origin, such as `https://ai.example.com`, and, with local accounts, open `/setup` at that address for a new installation. Set `PORTICO_TRUSTED_PROXIES` in `.env` to the reverse proxy's address or CIDR as seen by Portico (comma-separated, for example `127.0.0.1/32` or the internal proxy network CIDR) and have the proxy forward `X-Forwarded-For` or `X-Real-IP`, so sign-in, setup and connect-code rate limits count each client separately instead of sharing the proxy's address.

Optional settings and their defaults are listed in `.env.example`. Empty overrides retain the defaults. `PORTICO_PORT` changes the host port (default `8080`). Apply changes with `docker compose up -d`.

## Use OIDC instead of local accounts

Choose OIDC before first setup. An initialized local installation cannot switch to OIDC in place. Register the public HTTPS origin plus `/auth/callback` with your identity provider. In `.env`, set `PORTICO_PUBLIC_URL`, `PORTICO_OIDC_ISSUER`, `PORTICO_OIDC_CLIENT_ID`, `PORTICO_OIDC_CLIENT_SECRET` and `PORTICO_ADMIN_SUB` (the exact `sub` of the administrator). Also set `PORTICO_SESSION_SECRET` (at least 32 bytes) and `PORTICO_CREDENTIAL_SEAL_KEY`. Portico skips local setup once OIDC is configured, so it shows no setup page and generates neither key.

`init-selfhost.sh` in the source repository is optional. Use it if you want it to prepare `.env` for OIDC or generate session and sealing keys you will manage. Local setup can generate and store both keys without the script.

## Back up the credential key

Download the credential key from the setup success page. That download is available once. Store it in a restricted secret store outside the Portico host and data volume. If you supply `PORTICO_CREDENTIAL_SEAL_KEY`, back up that value instead. Keep the `portico-keys` volume as well as `portico-data`: the keys volume holds the generated keys, and without the sealing key Portico cannot decrypt saved upstream credentials or proxy secrets.

## Connect a private upstream

Portico blocks private and loopback destinations by default. In `.env`, set `PORTICO_EGRESS_ALLOW_CIDRS` to a comma-separated list of trusted upstream addresses or networks, for example `10.20.30.12/32,10.20.31.0/28`. Prefer a single host address. `PORTICO_ALLOW_LOOPBACK_EGRESS=1` also permits loopback destinations **inside Portico's network namespace**; leave it off unless the upstream is there. These settings allow Portico to reach additional internal services, so keep the list narrow and reserve changes for trusted operators. Link-local addresses in `169.254.0.0/16`, including cloud metadata endpoints, are always blocked.

## Memory for video

The Compose file sets no memory limit. At rest, Portico takes about 90 MiB. A video clip takes about ten times its size while its request is on the way: one clip of 7 MiB took up to 210 MiB in total, and eight at once up to 800 MiB. If you limit the memory of the container and members send video, use at least 1 GiB. With 256 MiB, two such clips at once end the process.

## Load signed packages

Signed packages add optional plugins, such as the usage readers in [portico-plugins](https://github.com/caoergou/portico-plugins). An installation without these steps loads none. The commands are for a Linux host.

1. Put [compose.extensions.yaml](https://github.com/caoergou/portico/blob/main/deploy/selfhost/compose.extensions.yaml) next to `compose.yaml`. The release bundle contains it.
2. Create the host directory and copy the packages you signed into it, here from `local/bundles`. Portico runs as user and group `65532`. The group gets read access, other accounts get none, and new files inherit the group.

   ```sh
   sudo install -d -m 2750 -o "$(id -u)" -g 65532 /srv/portico-extensions /srv/portico-extensions/reports
   install -m 0640 local/bundles/*.portico.json /srv/portico-extensions/
   ```

3. Add three lines to `.env`. The key is the base64-encoded DER public key that belongs to the signing key. Keep the signing key itself off this host. If you already use a `compose.override.yaml`, name it in `COMPOSE_FILE` too, between the other two: Compose stops loading it by itself once `COMPOSE_FILE` is set.

   ```env
   COMPOSE_FILE=compose.yaml:compose.extensions.yaml
   PORTICO_EXTENSION_HOST_DIR=/srv/portico-extensions
   PORTICO_EXTENSION_PUBLIC_KEY=<base64 public key>
   ```

4. Start Portico with the same `docker compose up -d` command as before, then open **Plugins**. Compose mounts the directory read-only and refuses to start when the directory or the key is not set. `COMPOSE_FILE` keeps the packages in later commands, upgrades included, as long as you do not pass `-f`: a command with `-f` uses only the files it names. A value exported in the shell wins over `.env`, so run `docker compose` in a shell where `PORTICO_EXTENSION_PUBLIC_KEY` and `PORTICO_EXTENSION_HOST_DIR` are not set to something else. New and replaced files need no restart.

Usage reports go into `reports/` with mode `0640`. The tools in portico-plugins write mode `0600`, which Portico cannot read. Use `--group-readable` where a tool has it, or run `chmod 0640` on the report after each write. A collector with its own account must run with group `65532` and own `reports/`. It can then write reports and cannot change packages.

```sh
sudo install -d -m 2750 -o <collector> -g 65532 /srv/portico-extensions/reports
```

The log does not say why a package is missing. Use the message in the console.

| Message | What to check |
| --- | --- |
| The package directory or signing key is unavailable. | The key is base64-encoded DER, not PEM. The directory has group `65532` and mode `2750`. |
| Invalid packages skipped | The public key belongs to the key that signed the packages. The files have group `65532` and mode `0640`. |
| No matching plugins, and nothing else | The directory contains `*.portico.json` files. |
| Could not complete the request, after **Connect report** | The source name is the file name without `.usage.json`. The report has group `65532` and mode `0640`. |

## Upgrade and restore

Keep the previous image tag and your credential sealing key before changing `PORTICO_IMAGE` and recreating the container. Portico saves a SQLite snapshot before opening an existing database with a different program version or applying a data migration. Look under `/var/lib/portico/backups/pre-<old-version>-<UTC>.db` in the data volume. `unknown` means the database predates version tracking; use the previous image tag you recorded. If Portico cannot save the snapshot or finds newer data it cannot read, it refuses to start.

After a successful start, Portico keeps the five most recent snapshots by default. Failed starts reuse the original snapshot for that upgrade without deleting older snapshots. Set `PORTICO_BACKUP_RETENTION` (a positive integer) or `PORTICO_BACKUP_DIR` (a directory name within the data volume) in `.env`. Compose passes both settings to Portico; an unset or empty value uses the default. A directory you create yourself must be writable by Portico and have mode `0700`.

Automatic snapshots live on the same volume as the database. Copy backups off the host so they survive loss of the volume.

To restore a snapshot:

1. Run `docker compose stop portico` and make sure no other process is using the data volume. Before replacing any files, save a separate copy of the current database and any sidecar files.
2. From a shell with access to the stopped container's data volume, copy the chosen snapshot to `portico.db.restore` in the volume root, preserving owner and mode (`0600`). Remove `portico.db-wal`, `portico.db-shm` and `portico.db-journal` if present, then rename `portico.db.restore` over `portico.db`. If you configured a different database path, use that path and its matching sidecar names.
3. Set `PORTICO_IMAGE` back to the snapshot's program version in `.env` and run `docker compose up -d --pull never portico`. Keep the original sealing key available. Verify that an existing personal key works, historical usage is visible, and the upstream connection can still use its saved credential.
