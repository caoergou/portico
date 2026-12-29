Getting started · 1 / 3 · [简体中文](install.zh-CN.md)

# Install

> This guide describes the source tree. See the [roadmap](../roadmap.md) for the first public release checks.

Use Docker on one host. The steps are the same for one person, who is then the administrator. The default configuration listens on loopback. **Choose how members sign in before the first start.** Local accounts are the default. For corporate SSO, configure [OIDC](#optional-oidc-sign-in) before first boot. Instances initialized with local accounts cannot switch to OIDC in place.

## Start a new instance

The first public release target is **v0.1.0**. Nothing is released yet, so do not pull an image from the registry. Until one is published, step 1 builds it on your machine. A new instance needs new volumes. Keep existing databases and key volumes separate. If you have older data, read [backup and compatibility](upgrade-and-backup.md) before making changes.

1. Build the image. The first build takes a few minutes. Skip this step if you built `portico` for the local demo.

   ```sh
   docker build -t portico https://github.com/caoergou/portico.git
   ```

2. If the local demo is still running, stop it: it occupies port 8080. Then check that the two volume names of this guide are free on this host.

   ```sh
   docker volume ls -q --filter 'name=^portico-(data|keys)$'
   ```

   No output means that both are free. If a name appears, it belongs to an earlier installation. Stop here and read [backup and compatibility](upgrade-and-backup.md) first: this guide is for a new instance.

3. **For OIDC, do not run the command below.** Continue with [Optional OIDC sign-in](#optional-oidc-sign-in), which has its own start command. For local accounts, start Portico.

   ```sh
   docker run -d --name portico -p 127.0.0.1:8080:8080 -v portico-data:/var/lib/portico -v portico-keys:/keys portico
   ```

   `portico-data` holds the database and `portico-keys` the generated keys. Keep both volumes. Without them, removing the container deletes your data.

   If Docker says that the port is already allocated, run `docker rm portico`. Then repeat the command with another number instead of the first `8080`, and use that number in the address in step 5.

4. Read the one-time setup code. The command waits up to 10 seconds for the server to write it. Portico never prints the code into logs.

   ```sh
   docker exec portico portico-server setup-token
   ```

   If no code appears, check `docker logs portico` for startup errors and try again. If setup is complete, sign in. The code expires after one hour. If it has expired before setup, run `docker restart portico` and repeat this step.

5. Open [http://localhost:8080/setup](http://localhost:8080/setup) on the host. Enter the setup code, confirm the public URL, and create the first administrator account with a password of at least 10 characters. Until this is done, model calls such as `/v1/models` answer `503 setup_required`.
6. On the completion screen, download the one-time backup of the credential sealing key and store it in a restricted secret store outside the host and data volume. Without it, saved provider keys and proxy credentials cannot be decrypted after a volume loss.

### Change settings later

To change a setting, you create the container again with the same options plus the change. The volumes keep your data. Keep the options in two files, so that none gets lost. This also adds the protections that Compose has.

1. In a directory of its own, save your settings as `portico.env`. If you started with OIDC, you have this file: add the line below to it. Write values **without quotes**, because Docker would pass the quotes to Portico. The file can hold secrets, so run `chmod 600 portico.env`.

   ```env
   PORTICO_CATALOG_URL=https://models.dev/api.json
   ```

   This setting updates the model catalog and its prices regularly.

2. Next to it, save the complete command as `portico-run.sh`. If you started Portico with another port or more options, write yours here.

   ```sh
   docker run -d --name portico \
     --read-only --cap-drop ALL --security-opt no-new-privileges \
     --restart unless-stopped --stop-timeout 20 \
     --env-file portico.env \
     -p 127.0.0.1:8080:8080 \
     -v portico-data:/var/lib/portico -v portico-keys:/keys \
     portico
   ```

   The container gets a read-only root file system, no Linux capabilities and automatic restarts.

3. Replace the container. Repeat this step after every change to one of the two files.

   ```sh
   docker stop portico
   docker rm portico
   sh portico-run.sh
   ```

   Check `docker ps --filter name=portico` for `healthy`. If startup fails, read `docker logs portico`, correct the file and repeat this step.

**The sections below are written for Compose.** Where they say `.env`, use `portico.env`. Where they say `docker compose up -d`, repeat step 3. `PORTICO_PORT` works only in Compose.

To upgrade or roll back, follow [Upgrade a single container](upgrade-and-backup.md#upgrade-a-single-container).

### Use Compose when the host runs for other people

**Already running Portico with `docker run`?** [Move the existing instance to Compose](#move-an-existing-instance-to-compose). The steps below create a separate, empty instance.

Compose v2 runs the same image with a read-only root file system, no Linux capabilities, automatic restarts and regular updates of the model catalog and its prices.

1. Build the image as in step 1 of [Start a new instance](#start-a-new-instance). Copy [compose.yaml](https://github.com/caoergou/portico/blob/main/deploy/selfhost/compose.yaml) into a new, empty directory.
2. In that directory create a new `.env` with these settings. Choose a project name unused on this host to isolate the volumes. If the shell already sets either variable, unset it or use the intended value. For OIDC, add the settings from [Optional OIDC sign-in](#optional-oidc-sign-in) now. The source Compose file defaults to the local `portico` image and disables automatic pulls. The explicit image setting below matches this build.

   ```env
   COMPOSE_PROJECT_NAME=portico-pilot
   PORTICO_IMAGE=portico
   ```

3. Run `docker compose config --images` and check for `portico`. Then start it. The command returns when Portico is ready. If it fails, `docker compose logs portico` says why.

   ```sh
   docker compose up -d --wait --pull never
   ```

4. With local accounts, read the setup code, then do steps 5 and 6 of [Start a new instance](#start-a-new-instance). With OIDC, open the public address instead.

   ```sh
   docker compose exec portico portico-server setup-token
   ```

### Move an existing instance to Compose

Use these steps for the `portico` container from this guide with two named volumes and a loopback port. Keep the original start command and settings. Stop here if the container uses `--rm`, custom networking or a different command. Plan downtime and keep traffic off the instance until you have checked it.

**Prepare a new directory.** Copy [compose.yaml](https://github.com/caoergou/portico/blob/main/deploy/selfhost/compose.yaml) into it. Use a fresh Bash session there. Check that the project name `portico-move` and local image tag `portico:move` are unused. Shell variables override `.env`, so clear them first. List the mounts, variable names and port, then tag the exact image in use, even after a rollback to `portico:previous`.

```sh
unset "${!PORTICO_@}" "${!COMPOSE_@}" DATABASE_URL
docker inspect --format '{{range .Mounts}}{{println .Type .Name .Destination}}{{end}}' portico
docker inspect --format '{{range .Config.Env}}{{println (index (split . "=") 0)}}{{end}}' portico
docker port portico
docker tag "$(docker inspect --format '{{.Image}}' portico)" portico:move
```

**Create a private `.env`** (mode `600`). Start with these values for the original quick start. Keep the old catalog setting if you changed it. Set `PORTICO_PORT` to the old host port if it differs from 8080.

```env
COMPOSE_PROJECT_NAME=portico-move
PORTICO_IMAGE=portico:move
PORTICO_CATALOG_URL=off
```

Copy every setting from the original `portico.env` and every `-e` option, including the public URL and any keys. Keep the effective value once per variable. Single-quote secrets in `.env`. Compare the names with the list above. If you cannot recover a value, stop. Raw `docker inspect` and `docker compose config` output can contain secrets.

**Save `compose.override.yaml`** beside `compose.yaml`. Match the names printed for `/var/lib/portico` and `/keys`. Change **only the two values after `name:`**. The service refers to the keys above them. Renaming a key can give you an empty volume.

```yaml
volumes:
  portico-data:
    name: portico-data
    external: true
  portico-keys:
    name: portico-keys
    external: true
```

Compose passes only listed variables. For each extra one, add a line under `services.portico.environment` in the override, for example `PORTICO_OPERATOR_SOCKET: ${PORTICO_OPERATOR_SOCKET:?required}`. Do the same for `PORTICO_DATABASE_URL` or `PORTICO_CREDENTIAL_SEAL_KEYS` if used. Repeat every file mount under `services.portico.volumes`, with the original absolute host path, destination and access mode. See the [configuration file example](#use-a-configuration-file-for-oidc).

**Check before switching.** Create the replacement without starting it. This Python 3 check compares the image, mounts, ports and all original environment values without displaying them. If either command fails or you do not see `OK`, leave the original running, correct the files and repeat this check.

```sh
docker compose create --pull never &&
python3 - <<'PY'
import json, subprocess

def docker(*args):
    return subprocess.check_output(["docker", *args]).decode().strip()

def mounts(c):
    return {m["Destination"]: (m["Type"], m.get("Name"), m["Source"], m["RW"])
            for m in c["Mounts"]}

def env(c):
    return dict(v.split("=", 1) for v in c["Config"]["Env"])

new_id = docker("compose", "ps", "--all", "-q", "portico")
old, new = json.loads(docker("inspect", "portico", new_id))
if old["Image"] != new["Image"] or mounts(old) != mounts(new):
    raise SystemExit("Check image and mounts")
if old["HostConfig"]["PortBindings"] != new["HostConfig"]["PortBindings"]:
    raise SystemExit("Check ports")
before, after = env(old), env(new)
for key, value in before.items():
    if after.get(key) != value:
        raise SystemExit("Check " + key)
defaults = {"PORTICO_CATALOG_URL": "off", "PORTICO_ALLOW_LOOPBACK_EGRESS": "0",
            "PORTICO_DATA_DIR": "/var/lib/portico", "PORTICO_KEYS_DIR": "/keys"}
for key in after.keys() - before.keys():
    if after[key] and after[key] != defaults.get(key):
        raise SystemExit("Unexpected " + key)
print("OK")
PY
```

**Switch once.** Run `docker stop -t 30 portico` to release the port. While stopped, [back up the database and keys](upgrade-and-backup.md#what-to-back-up) off the host. Keep the old container stopped. Start only the container you checked.

```sh
docker compose start portico
docker compose ps --all
```

Wait for `healthy`, sign in with the existing administrator account and check the members and settings. If setup appears, **do not complete it**. To go back, run `docker compose down && docker start portico`. Once satisfied, remove the stopped original with `docker rm portico`. Keep both volumes and the override file.

## Use Portico on your own

Use the administrator account you just created. You can skip creating groups, service accounts, shared limits and OIDC. The tests and requests below may cost money.

1. In **Providers**, [add one provider](connect-provider.md#enter-a-key-manually-and-grant-access), choose one model, check its prices and select **Save and test**. If a price says **Unpriced**, select it to enter one. Otherwise the cost stays unknown. This checks the provider. You still need to send a request of your own.
2. In **Models & limits**, open the model and select **Send** under **Try model**. After the reply, open **My usage**. In **Recent requests**, select the row by time and model to check the request ID and cost.
3. **Client setup** → choose an installed client → **Change**. Check the model and operating system. For a local address, choose a client other than Cursor. Cursor requires public HTTPS.
    - **Create key & copy ready config** → paste it in the file shown.
    - **Create key & copy command** → run it locally to save the key, then copy the settings into the file shown.
    - Already have a key? Replace `YOUR_PORTICO_API_KEY` with it on your computer before using a template.
    - **Command line** (when available) → **Copy** → run in a terminal. New to `portico`? Select **Install it first**. [Installation guide](member-setup.md#command-line)
4. **Verify setup** → select the key if asked → follow the prompt to send a short message. Check **My usage** by time and model. One message can create several billable requests.

Later, you can invite a colleague on the same instance. No reinstall or migration is needed. For remote access, set up HTTPS as described below first. Only administrators can use the models you added, so share them first: in **Members** → **Groups & limits**, open the **Models** cell of **Default group**, select the models and save. Close the panel, switch to the **Members** tab and select **Invite**. Enter your colleague’s email, confirm **Default group** and select **Create invite link**.

## Public URL, HTTPS reverse proxy, and trusted proxies

Before inviting remote members, place an HTTPS reverse proxy in front of Portico:

- Keep Portico bound to `127.0.0.1:8080` and terminate TLS at the reverse proxy.
- Preserve the public `Host` header and disable response buffering so Server-Sent Events (SSE) stream without delay.
- Set the public HTTPS origin explicitly in `.env` (or in `portico.yaml` as `public_url`)—Portico uses this configured origin rather than reading `X-Forwarded-Proto`:

  ```env
  PORTICO_PUBLIC_URL=https://ai.example.com
  ```

- Configure trusted proxy IPs or CIDRs (`trusted_proxies` in `portico.yaml` or comma-separated `PORTICO_TRUSTED_PROXIES` in `.env`, for example `127.0.0.1/32,10.0.0.0/8`) and have your reverse proxy forward `X-Forwarded-For` or `X-Real-IP`. This lets sign-in, setup, and connect-code rate limits count each client separately instead of sharing the proxy's address, and it makes a key's IP allowlist and last-used IP refer to the caller. Without it, both see the proxy. The source address in request records follows the same rule. Forwarded headers from unlisted peers are ignored.
- If you scrape `/metrics` through a reverse proxy or from any non-loopback address, set `PORTICO_METRICS_TOKEN` in `.env` and send `Authorization: Bearer <token>`.

Apply `.env` changes with `docker compose up -d`. Optional settings such as `PORTICO_PORT` (default `8080`) and `PORTICO_EGRESS_ALLOW_CIDRS` (for private-network providers) are documented in the [self-hosting reference](https://github.com/caoergou/portico/blob/main/deploy/selfhost/README.md). Signed plugin packages need an extra Compose file and a directory that Portico can read: see [Load signed packages](https://github.com/caoergou/portico/blob/main/deploy/selfhost/README.md#load-signed-packages).

**“This address doesn’t match Portico’s public URL.”** You may see this before signing in or when Portico rejects a change with [`403 origin_mismatch`](../api.md#portal-sign-in-methods). Compare the scheme, host and port in your browser with the address shown. Open that address only if you recognize it. If in doubt, check with your administrator.

If the address is out of date, the administrator can correct `PORTICO_PUBLIC_URL` in `.env` and run `docker compose up -d --pull never`. With a config file, correct `public_url` in `portico.yaml` and restart Portico. For OIDC, also update the registered callback URL. Make sure the proxy preserves `Host` and `Origin`. Sign in at the public URL and retry the blocked action.

## Optional outbound connection limits

If you run a build and Compose file that support these settings, you can tune how many idle HTTP connections Portico keeps between bursts of requests. Each outbound pool keeps up to `PORTICO_EGRESS_MAX_IDLE_CONNS` connections (default `512`), with up to `PORTICO_EGRESS_MAX_IDLE_CONNS_PER_HOST` per host (default `128`). Active requests are unaffected.

For frequent bursts of 200 simultaneous HTTP/1.1 requests to one provider, try `PORTICO_EGRESS_MAX_IDLE_CONNS_PER_HOST=256` in `.env`. Higher limits can reduce handshakes but use more memory and file descriptors across separate proxy pools. Portico reads positive integers at startup, uses each setting’s default for missing or invalid values, and caps the per-host limit at the pool total. Run `docker compose up -d` to apply changes.

## Sign-in methods: local accounts and optional OIDC

### Local accounts (default)

Local email-and-password accounts are ready as soon as `/setup` finishes. Passwords are stored with Argon2id (minimum 10 characters). From **Members**, administrators can generate single-use invite links (valid for 7 days) and one-hour password-reset links.

### Optional OIDC sign-in

> Choose OIDC **before** completing first-run `/setup`. An installation already initialized with local accounts cannot switch to OIDC in place.

To sign in through your organization's OpenID Connect identity provider, first do steps 1 and 2 of [Start a new instance](#start-a-new-instance). For Compose, do steps 1 and 2 of [Use Compose](#use-compose-when-the-host-runs-for-other-people). Then:

1. Register `<public_url>/auth/callback` (for example `https://ai.example.com/auth/callback`) as the redirect URI with your identity provider.
2. Generate a session secret (at least 32 bytes, for example `openssl rand -hex 32`) and a credential sealing key (for example `openssl rand -base64 32`). When OIDC is configured before first start, Portico skips `/setup` and does not auto-generate these keys, so supply both explicitly.
3. Write the settings to a file before you start Portico. With `docker run`, name it `portico.env` and leave the values **without quotes**, because Docker would pass the quotes to Portico. With Compose, add them to `.env` and put the secret values in single quotes. The file holds secrets, so run `chmod 600` on it.

   ```env
   PORTICO_PUBLIC_URL=https://ai.example.com
   PORTICO_OIDC_ISSUER=https://idp.example.com
   PORTICO_OIDC_CLIENT_ID=portico
   PORTICO_OIDC_CLIENT_SECRET=your-client-secret
   PORTICO_SESSION_SECRET=replace-with-at-least-32-random-bytes
   PORTICO_CREDENTIAL_SEAL_KEY=replace-with-32-byte-base64-key
   PORTICO_ADMIN_SUB=exact-admin-sub-claim
   ```

4. Start Portico for the first time. In the directory of `portico.env`, run:

   ```sh
   docker run -d --name portico --env-file portico.env -p 127.0.0.1:8080:8080 -v portico-data:/var/lib/portico -v portico-keys:/keys portico
   ```

   With Compose, run `docker compose up -d --wait --pull never` instead.

5. Once `docker ps --filter name=portico` shows `healthy`, check `docker logs portico` or `docker compose logs portico` for `OIDC sign-in enabled`. If it shows `setup required` instead, Portico did not get the settings. Do not open the setup page. Correct the file, run `docker rm -f portico` and repeat step 4. With Compose, only repeat step 4.
6. Make sure that the public address reaches Portico, because the identity provider sends the browser back to it. For a remote address this means that the [HTTPS reverse proxy](#public-url-https-reverse-proxy-and-trusted-proxies) is in place. Then open that address and sign in through your identity provider. There is no setup code and no setup page.
7. Store a copy of `PORTICO_CREDENTIAL_SEAL_KEY` in a restricted secret store outside the host and data volume. Without it, saved provider keys and proxy credentials cannot be decrypted.

#### Use a configuration file for OIDC

Instead of the settings in step 3, you can use a `portico.yaml`, for example to assign groups:

```yaml
profile: selfhost
public_url: https://ai.example.com
database: /var/lib/portico/portico.db
optional_plugin_dirs:
  - path: /etc/portico/selfhost/plugins
    when_any_env: [PORTICO_UPSTREAM_MODEL]
oidc:
  issuer: https://idp.example.com
  client_id: portico
  client_secret: !env PORTICO_OIDC_CLIENT_SECRET
  session_secret: !env PORTICO_SESSION_SECRET
  user_claim: sub
  admin_subject: exact-admin-sub-claim
  default_groups: [members]
groups:
  members:
    allow: ["model:*"]
```

The file in step 3 then holds only the three secrets and the path of the configuration inside the container:

```env
PORTICO_CONFIG=/etc/portico/portico.yaml
PORTICO_OIDC_CLIENT_SECRET=your-client-secret
PORTICO_SESSION_SECRET=replace-with-at-least-32-random-bytes
PORTICO_CREDENTIAL_SEAL_KEY=replace-with-32-byte-base64-key
```

In step 4, also mount `portico.yaml`. Portico runs as user `65532` and must be able to read it.

```sh
docker run -d --name portico --env-file portico.env -v "$PWD/portico.yaml:/etc/portico/portico.yaml:ro" -p 127.0.0.1:8080:8080 -v portico-data:/var/lib/portico -v portico-keys:/keys portico
```

With Compose, add the mount to a `compose.override.yaml` next to `compose.yaml`:

```yaml
services:
  portico:
    volumes:
      - ./portico.yaml:/etc/portico/portico.yaml:ro
```

#### Assign groups from the identity provider

To sync groups at each sign-in, add these settings under `oidc` in `portico.yaml`:

```yaml
scopes: [openid, profile, email, groups]
groups_claim: groups
group_map:
  employee: staff
admin_groups: [platform_admin]
```

- Configure the provider to return `groups` as an array of strings in the ID token. If it does not require a separate scope, you can omit `scopes` to keep `openid profile email`.
- Define `staff` under the top-level `groups` section. Portico matches names exactly, including case and whitespace. An `admin_groups` match or a mapping to a group with `admin: true` grants browser administration.
- An empty array clears the saved claim. A missing or malformed claim leaves the last valid one in place. Groups assigned manually or through `default_groups` stay in place.
- **Members** shows where each membership comes from. Memberships from sign-in can only be changed in the identity provider. They count toward the group's member list, limit per member and shared group limit like any other.
- Portico applies the current mappings to the last saved claim. Changes to `group_map` or `admin_groups` take effect when the new configuration is loaded, without another sign-in.
- Keep `user_claim: sub` unless you need a different identifier and your provider guarantees that it is unique and stable. With a different `user_claim`, use `admin_groups` for administration; `admin_subject` only applies to `sub`.

Local accounts and OIDC accounts that share an email address remain distinct identities.

---

Next: [Connect your first provider →](connect-provider.md)

Reference: [Self-hosting reference](https://github.com/caoergou/portico/blob/main/deploy/selfhost/README.md) · [API reference](../api.md)

## Manage keys from the command line

When the web console is out of reach, an operator with shell access to the container can create, list and revoke a member's personal keys. The command talks to the running server through a Unix socket that only the server's user can open (`operator.sock` next to the SQLite database; set `PORTICO_OPERATOR_SOCKET` to move it or `off` to disable it).

In a local POSIX shell, set `member_id` to the member’s Portico user ID, for example `member_id='alice@example.com'`. Check the member and copy only the action you need.

**List this member’s keys**

```sh
kubectl -n portico exec deploy/portico -- portico-server keys list -user "${member_id:?}"
```

**Create a key that expires in two hours.** Run this in a private terminal. The command prints the secret key.

```sh
kubectl -n portico exec deploy/portico -- portico-server keys create -user "${member_id:?}" -expires 2h -models deepseek-v4.1-flash -budget 1
```

`create` prints only the key on standard output and its details on standard error. Keys expire after 24 hours unless `-expires` says otherwise (at most 720h). Every create and revoke is written to the audit log with the actor `operator-cli`.

**Revoke one key.** Check the key ID returned by `keys list` above. Set `key_id` to that ID in the same shell. Keep the secret key out of this command.

```sh
kubectl -n portico exec deploy/portico -- portico-server keys revoke -user "${member_id:?}" -id "${key_id:?}"
```

## Look up requests from the command line

`portico-server requests` lists recorded requests through the same socket. Use it to find out why requests were slow or failed.

**One member’s requests over the last two hours.** Set `member_id` to the member’s Portico user ID in your local POSIX shell.

```sh
kubectl -n portico exec deploy/portico -- portico-server requests -user "${member_id:?}" -since 2h
```

**Up to 200 failed requests for a key named `laptop`**

```sh
kubectl -n portico exec deploy/portico -- portico-server requests -key laptop -status error -limit 200
```

**One request in JSON.** Set `request_id` to the full value of the `X-Portico-Request-Id` response header.

```sh
kubectl -n portico exec deploy/portico -- portico-server requests -id "${request_id:?}" -json
```

- It shows the last 24 hours and 50 requests unless `-since`, `-until` or `-limit` (at most 500) say otherwise.
- **UPLOAD MS** is the time the client took to send the request. **REPLY MS** starts after it. A long upload with a short reply points to the network between the client and Portico.
- **FIRST MS** is the time until the provider's first byte.
- `-json` prints every field, including the session that `-session` accepts.
- The command only reads. It never shows what members sent or received.
