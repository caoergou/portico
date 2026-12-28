# Deploy Portico on PaaS (Fly.io)

This directory contains minimal deployment templates for running Portico on managed container PaaS platforms with a single persistent volume and platform-managed secrets.

## Single-Instance SQLite Constraint

Portico stores its operational state and usage ledger in an embedded SQLite WAL database under `/var/lib/portico`:

- **Single replica only:** Run exactly **1 instance** (`min_machines_running = 1`, `auto_stop_machines = 'off'`, `fly deploy --ha=false`) attached to one persistent volume.
- **Not for diskless serverless:** Do not deploy SQLite-backed Portico on ephemeral or diskless serverless platforms (such as stateless Cloud Run or App Runner without a persistent POSIX volume).
- **Multiple replicas:** Running several gateway replicas requires PostgreSQL storage mode; see [Multiple replicas on PostgreSQL](../../docs/guide/multi-replica.md).

## Single-Volume + Platform Secrets Model

Instead of mounting a separate `/keys` volume, PaaS deployments mount a single persistent volume at `/var/lib/portico` and supply cryptographic secrets through the platform's secret store:

| Variable | Purpose | How to generate |
| --- | --- | --- |
| `PORTICO_CREDENTIAL_SEAL_KEY` | Encrypts saved upstream API keys and outbound proxy credentials (AES-256-GCM) | `openssl rand -base64 32` |
| `PORTICO_SESSION_SECRET` | Signs browser session cookies | `openssl rand -hex 32` |
| `PORTICO_PUBLIC_URL` | External HTTPS origin (e.g. `https://<app-name>.fly.dev`) | Your Fly app URL or custom domain |

Back up `PORTICO_CREDENTIAL_SEAL_KEY` in an external secret manager. Without it, Portico cannot decrypt previously saved upstream credentials after a restore or volume migration.

## Deploy on Fly.io

1. Copy `fly.toml` to a working directory and update `app`, `primary_region`, and the pinned `ghcr.io/caoergou/portico:<version>` image tag.

2. Create the Fly app and a single persistent volume in the same region:

   ```sh
   fly apps create <app-name>
   fly volumes create portico_data --app <app-name> --region <region> --size 1
   ```

3. Set the required platform secrets (replace placeholders with freshly generated values):

   ```sh
   fly secrets set --app <app-name> \
     PORTICO_PUBLIC_URL="https://<app-name>.fly.dev" \
     PORTICO_CREDENTIAL_SEAL_KEY="$(openssl rand -base64 32)" \
     PORTICO_SESSION_SECRET="$(openssl rand -hex 32)"
   ```

   To use OIDC instead of local administrator setup, also set `PORTICO_OIDC_ISSUER`, `PORTICO_OIDC_CLIENT_ID`, `PORTICO_OIDC_CLIENT_SECRET`, and `PORTICO_ADMIN_SUB` before the first deploy.

4. Deploy as a single machine (`--ha=false` prevents Fly from creating a second standby machine):

   ```sh
   fly deploy --ha=false
   ```

5. Complete first-run initialization (local admin mode):
   - Fetch the one-time setup token from the running machine:

     ```sh
     fly ssh console --app <app-name> -C "portico-server setup-token"
     ```

   - Open `https://<app-name>.fly.dev/setup` in your browser and finish creating the administrator account.

## Other Container PaaS (Railway, Render, Zeabur)

Use the same single-volume pattern on any container PaaS that supports persistent volumes:

- **Image:** `ghcr.io/caoergou/portico:<version>` (multi-arch `linux/amd64` and `linux/arm64`)
- **Replicas:** `1` (recreate/single-instance strategy; disable scale-to-zero)
- **Volume:** Mount one persistent volume at `/var/lib/portico` and set `PORTICO_DATA_DIR=/var/lib/portico/data`, `PORTICO_KEYS_DIR=/var/lib/portico/keys`
- **Secrets:** Set `PORTICO_CREDENTIAL_SEAL_KEY`, `PORTICO_SESSION_SECRET`, and `PORTICO_PUBLIC_URL` in the platform's secret manager
- **Port & Health Check:** HTTP on port `8080`, readiness probe `GET /readyz`

## Reverse Proxy & Trusted Proxies

On Fly.io and other managed PaaS platforms that terminate TLS at an edge proxy, set `PORTICO_TRUSTED_PROXIES` to your platform's proxy CIDR(s) if you want Portico to honor `X-Forwarded-For` for per-client sign-in and setup rate limiting (otherwise rate limits fall back to the proxy's peer IP).

## Shared demo on Render

[`render.yaml`](render.yaml) runs a disposable demo with manual deployments from main. The persistent volume and secrets above apply only to a real gateway. On a dedicated demo host, set `PORTICO_DEMO_PUBLIC_URL` to the HTTPS address shown after creation, including any suffix Render adds, and check that `PORTICO_DEMO_CLIENT_ADDRESS_HEADER` names a header the proxy overwrites (default `CF-Connecting-IP`).

After the first deployment, check that `/readyz` returns 200 and the console shows the shared demo notice. Verify at the origin that a visitor-supplied `CF-Connecting-IP` never arrives unchanged, even via a direct route. Clear the header setting if the proxy cannot guarantee this. Check whether the entry point accepts IPv6. Limits count each IPv6 /64 as one address. Enable restart on failure for the [seven-day rotation](../../docs/demo.md#public-demo).

Visitors share changes and can call only simulated providers. Never enter real keys or personal information. Data resets on restart, after 24 hours or on waking from 15 minutes of inactivity.

创建服务后，把平台显示的 HTTPS 地址（含可能添加的后缀）填入 `PORTICO_DEMO_PUBLIC_URL`。访客能看到彼此的修改，只能调用模拟供应商。请勿输入真实密钥或个人信息。运行满 24 小时、重启或空闲 15 分钟休眠后再唤醒，数据都会重置。
