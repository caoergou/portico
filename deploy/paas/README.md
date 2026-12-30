# Deploy Tollarch on PaaS (Fly.io)

This directory contains minimal deployment templates for running Tollarch on managed container PaaS platforms with a single persistent volume and platform-managed secrets.

## Single-Instance SQLite Constraint

Tollarch stores its operational state and usage ledger in an embedded SQLite WAL database under `/var/lib/tollarch`:

- **Single replica only:** Run exactly **1 instance** (`min_machines_running = 1`, `auto_stop_machines = 'off'`, `fly deploy --ha=false`) attached to one persistent volume.
- **Not for diskless serverless:** Do not deploy SQLite-backed Tollarch on ephemeral or diskless serverless platforms (such as stateless Cloud Run or App Runner without a persistent POSIX volume).
- **Multiple replicas:** Running several gateway replicas requires PostgreSQL storage mode; see [Multiple replicas on PostgreSQL](../../docs/guide/multi-replica.md).

## Single-Volume + Platform Secrets Model

Instead of mounting a separate `/keys` volume, PaaS deployments mount a single persistent volume at `/var/lib/tollarch` and supply cryptographic secrets through the platform's secret store:

| Variable | Purpose | How to generate |
| --- | --- | --- |
| `TOLLARCH_CREDENTIAL_SEAL_KEY` | Encrypts saved upstream API keys and outbound proxy credentials (AES-256-GCM) | `openssl rand -base64 32` |
| `TOLLARCH_SESSION_SECRET` | Signs browser session cookies | `openssl rand -hex 32` |
| `TOLLARCH_PUBLIC_URL` | External HTTPS origin (e.g. `https://<app-name>.fly.dev`) | Your Fly app URL or custom domain |

Back up `TOLLARCH_CREDENTIAL_SEAL_KEY` in an external secret manager. Without it, Tollarch cannot decrypt previously saved upstream credentials after a restore or volume migration.

## Deploy on Fly.io

1. Copy `fly.toml` to a working directory and update `app`, `primary_region`, and the pinned `ghcr.io/caoergou/tollarch:<version>` image tag.

2. Create the Fly app and a single persistent volume in the same region:

   ```sh
   fly apps create <app-name>
   fly volumes create tollarch_data --app <app-name> --region <region> --size 1
   ```

3. Set the required platform secrets (replace placeholders with freshly generated values):

   ```sh
   fly secrets set --app <app-name> \
     TOLLARCH_PUBLIC_URL="https://<app-name>.fly.dev" \
     TOLLARCH_CREDENTIAL_SEAL_KEY="$(openssl rand -base64 32)" \
     TOLLARCH_SESSION_SECRET="$(openssl rand -hex 32)"
   ```

   To use OIDC instead of local administrator setup, also set `TOLLARCH_OIDC_ISSUER`, `TOLLARCH_OIDC_CLIENT_ID`, `TOLLARCH_OIDC_CLIENT_SECRET`, and `TOLLARCH_ADMIN_SUB` before the first deploy.

4. Deploy as a single machine (`--ha=false` prevents Fly from creating a second standby machine):

   ```sh
   fly deploy --ha=false
   ```

5. Complete first-run initialization (local admin mode):
   - Fetch the one-time setup token from the running machine:

     ```sh
     fly ssh console --app <app-name> -C "tollarch-server setup-token"
     ```

   - Open `https://<app-name>.fly.dev/setup` in your browser and finish creating the administrator account.

## Other Container PaaS (Railway, Render, Zeabur)

Use the same single-volume pattern on any container PaaS that supports persistent volumes:

- **Image:** `ghcr.io/caoergou/tollarch:<version>` (multi-arch `linux/amd64` and `linux/arm64`)
- **Replicas:** `1` (recreate/single-instance strategy; disable scale-to-zero)
- **Volume:** Mount one persistent volume at `/var/lib/tollarch` and set `TOLLARCH_DATA_DIR=/var/lib/tollarch/data`, `TOLLARCH_KEYS_DIR=/var/lib/tollarch/keys`
- **Secrets:** Set `TOLLARCH_CREDENTIAL_SEAL_KEY`, `TOLLARCH_SESSION_SECRET`, and `TOLLARCH_PUBLIC_URL` in the platform's secret manager
- **Port & Health Check:** HTTP on port `8080`, readiness probe `GET /readyz`

## Reverse Proxy & Trusted Proxies

On Fly.io and other managed PaaS platforms that terminate TLS at an edge proxy, set `TOLLARCH_TRUSTED_PROXIES` to your platform's proxy CIDR(s) if you want Tollarch to honor `X-Forwarded-For` for per-client sign-in and setup rate limiting (otherwise rate limits fall back to the proxy's peer IP).

## Shared demo on Render

[`render.yaml`](render.yaml) is for the disposable public demo of `caoergou/tollarch`. Forks need their own branch and deployment policy. Keep automatic deployment off if you deploy manually. The persistent volume and secrets above apply only to a real gateway. On a dedicated demo host, set `TOLLARCH_DEMO_PUBLIC_URL` to the HTTPS address shown after creation, including any suffix Render adds, and check that `TOLLARCH_DEMO_CLIENT_ADDRESS_HEADER` names a header the proxy overwrites (default `CF-Connecting-IP`).

After the first deployment, check that `/readyz` returns 200 and the console shows the shared demo notice. Verify at the origin that a visitor-supplied `CF-Connecting-IP` never arrives unchanged, even via a direct route. Clear the header setting if the proxy cannot guarantee this. Check whether the entry point accepts IPv6. Limits count each IPv6 /64 as one address. Enable restart on failure for the [seven-day rotation](../../docs/demo.md#public-demo).

### Daily update

1. Create `demo-verified` once at a main commit with a successful **push** run of `ci` and a successful `check-main`. Reserve this branch for the [scheduled workflow](../../.github/workflows/demo.yml). Do not push other work to it. The workflow needs `contents: write` and `actions: read`. Never grant it a force push or branch protection bypass.
2. Connect Render to `caoergou/tollarch`, branch `demo-verified`, Auto-Deploy **On Commit**. Check the settings on an existing service too. Leave `TOLLARCH_DEMO_COMMIT` unset so the notice follows `RENDER_GIT_COMMIT`.
3. At 07:23 UTC each day, GitHub schedules one check. It advances the branch only to that run's main SHA, after verifying CI and reading main again. Missing checks or a changed main leave the demo alone until the next schedule. An unchanged branch needs no build. The workflow checks the eight-character revision on [the demo](https://portico-demo-1jbz.onrender.com/) and `/readyz`.
4. Check **Update public demo** in Actions and the deploy log in Render if the versions differ. Confirm the first automatic branch update actually starts a Render build. A failed build leaves the existing release running. For a missed build, verify the branch SHA against push CI, then use **Manual Deploy → Deploy latest commit** on that branch. Re-running a scheduled job cannot request another build. To pause updates, disable the workflow and set Auto-Deploy to **Off**.

Visitors share changes and can call only simulated providers. Never enter real keys or personal information. Data resets on restart, after 24 hours or on waking from 15 minutes of inactivity.

创建服务后，把平台显示的 HTTPS 地址（含可能添加的后缀）填入 `TOLLARCH_DEMO_PUBLIC_URL`。访客能看到彼此的修改，只能调用模拟供应商。请勿输入真实密钥或个人信息。运行满 24 小时、重启或空闲 15 分钟休眠后再唤醒，数据都会重置。

### 每日更新

本模板仅供 `caoergou/tollarch` 的公开演示使用。首次启用时，选取 main 上已通过推送检查 `ci` 和 `check-main` 的提交，创建 `demo-verified`，只允许每日任务快进此分支。将 Render 关联到上述仓库和分支，自动部署选择 **On Commit**，清空 `TOLLARCH_DEMO_COMMIT`，由平台提供版本号。派生仓库请自行配置分支和部署策略。

GitHub 每天于 UTC 07:23 调度一次，检查本次 main 提交的 CI，并在快进前再次核对 main。版本未变时不会触发构建。任务会检查页面中的八位提交号和 `/readyz`。首次快进后核对 Render 的部署记录。构建失败时继续使用原版本。若漏掉构建，请核实该分支对应的推送检查已通过，再在 Render 上选择 **Manual Deploy → Deploy latest commit**。若要暂停，停用 **Update public demo** 工作流，并将 Render 的自动部署设为 **Off**。
