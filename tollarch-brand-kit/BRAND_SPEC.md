# Tollarch Brand, Visual System & Migration Workbench — Grounded App Spec

## 1. Purpose & User Request Alignment
Interactive single-file brand book, SVG/PNG asset generator, visual replacement checklist, SEO/GEO copy kit, and codebase migration workbench for renaming `caoergou/portico` to **`Tollarch`** (`caoergou/tollarch`, `tollarch.dev`).

All design palette tokens are 100% grounded in the repository's `DESIGN.md` and `docs/assets/landing.css`:
- Light palette: `--paper: #fcfcfa`, `--wash: #f5f4f0`, `--hover: #eeede8`, `--line: #e3e0d9`, `--line2: #c9c5bc`, `--control: #8a867d`, `--mute: #67635b`, `--text: #403e39`, `--ink: #252421`, `--accent: #534aa6`, `--accent-hover: #3f338f`, `--accent-soft: #efedf8`, `--ok: #1f6b42` (`#e9f5ee`), `--warn: #8a5a00` (`#fdf3dc`), `--bad: #b0302f` (`#fdeeee`).
- Dark palette: `--paper: #101013`, `--wash: #18181d`, `--hover: #1f1f25`, `--line: #2a2a32`, `--line2: #3c3c46`, `--control: #72727e`, `--mute: #9898a3`, `--text: #d0d0d7`, `--ink: #f4f4f6`, `--accent: #b6adff`, `--accent-hover: #cbc5ff`, `--accent-soft: #2a2646`, `--on-accent: #15122b`, `--ok: #7fcb9d` (`#16281f`), `--warn: #eec06d` (`#2c2415`), `--bad: #ff9a98` (`#321c1e`).

## 2. In-Memory State Model & Interactive Controls
- `activeTab`: `'logo' | 'social' | 'visuals' | 'brand' | 'migration'` (switches top-level workbench tabs).
- `theme`: `'light' | 'dark'` (global theme toggle updating CSS variables across the entire workbench and previews).
- `selectedLogo`: `'keystone' | 'gatebar' | 'monolith'` (active Tollarch logo concept; dynamically updates all live mockups: 16px browser tab, 24px console navbar, 64px README hero, 128px app icon, SVG code inspector, and 1280x640 OG card canvas).
- `showOldComparison`: `boolean` (toggles side-by-side comparison against existing `portico.svg` `<path d="M8 19v-6a5 5 0 0 1 10 0v6m-5 0v-5"/>` to inspect 16px/24px legibility improvement).
- `logoVariantFile`: `'adaptive' | 'light' | 'dark' | 'datauri'` (switches the live SVG source box between `web/public/tollarch.svg`, `web/public/tollarch-light.svg`, `web/public/tollarch-dark.svg`, and `scripts/gen_site.py` inline Data-URI; supports 1-click copy and `.svg` file download).
- `ogLang`: `'en' | 'zh'` and `ogTheme`: `'light' | 'dark'` (renders a live HTML5 `<canvas width="1280" height="640">` preview of `docs/media/og-card.png` using the active `selectedLogo` and `DESIGN.md` tokens, with a working "Download 1280×640 PNG" button).
- `visualChecklist`: 15 grounded visual/UI asset items across 4 groups (`SVG 与图标`, `社交卡片与首屏`, `控制台双语截图`, `动效视频与主题变量`), with interactive completion checkboxes, filter by category/status, and progress counter.
- `namespaceFilter` & `namespaceQuery`: filters the 18 grounded technical rename mappings across categories (`仓库与域名`, `CLI 与二进制`, `密钥与请求头`, `环境变量与存储`, `CI/CD 与部署门禁`).
- Copy-to-clipboard toast system (`navigator.clipboard.writeText` with `document.execCommand('copy')` fallback; zero `alert()`/`confirm()`/`prompt()`).

## 3. Grounded Codebase Data Inventory (Verified from Live Repo Audit)
- Domain RDAP verified available (`2026-12-29`): `tollarch.dev` (404 unregistered), `tollarch.app` (404 unregistered); GitHub `tollarch in:name` = 0 repositories; Google unquoted `tollarch llm gateway` = 0 fuzzy-rewrite collisions.
- Existing SVG spec (`web/public/portico.svg`): `26x26` viewBox, `<rect x=".5" y=".5" width="25" height="25" rx="7" fill="#111113"/>` (dark: `fill="#26262b" stroke="#74747d"`). All 3 new `Tollarch` SVG marks preserve exact `26x26` geometry and `rx="7"` squircle container so zero CSS layout changes are needed in `web/` or `docs/assets/landing.css`.
- Grounded identifiers to migrate:
  - Repo: `caoergou/portico` -> `caoergou/tollarch`; `caoergou/portico-plugins` -> `caoergou/tollarch-plugins`
  - Go module (`go.mod`, Go 1.26.0): `github.com/caoergou/portico` -> `github.com/caoergou/tollarch`
  - Binaries (`cmd/`): `cmd/portico` -> `cmd/tollarch` (`tollarch setup`), `cmd/portico-server` -> `cmd/tollarch-server` (`tollarch-server serve`, `tollarch-server setup-token`)
  - API Key prefix (`docs/api.md`): `ptc_...` -> `tla_...` (3-char prefix + underscore, preserving exact token length & redaction rules)
  - 9 HTTP headers (`docs/api.md`, `INV-05`): `X-Portico-Request-Id`, `X-Portico-Channel`, `X-Portico-Console-Origin`, `X-Portico-Fallback-From`, `X-Portico-Provider`, `X-Portico-Run-Id`, `X-Portico-Session-Id`, `X-Portico-Session-Pin`, `X-Portico-Token-Count-Source` -> `X-Tollarch-*`
  - Ledger & Prometheus fields (`docs/api.md`): `portico_request_id`, `portico_charge`, `portico_cost_pending`, `portico_channel_cooldowns_total`, `portico_soft_budget_alerts_total`, etc. -> `tollarch_*`
  - Env vars (`.env.example`, `docs/guide/install.md`): `PORTICO_DATABASE`, `PORTICO_DATA_DIR`, `PORTICO_KEYS_DIR`, `PORTICO_CREDENTIAL_SEAL_KEY`, `PORTICO_OIDC_*`, `PORTICO_METRICS_TOKEN`, `PORTICO_CATALOG_URL`, `PORTICO_SECRET_<PLUGIN>_<FIELD>` -> `TOLLARCH_*`
  - Storage & Docker: `/var/lib/tollarch/tollarch.db`, `/data/tollarch.db`, volumes `tollarch-data` & `tollarch-keys`, image `ghcr.io/caoergou/tollarch`
  - Deploy & Skills: `deploy/helm/tollarch`, `deploy/selfhost/tollarch.yaml`, `deploy/systemd/tollarch.service`, `examples/demo/skills/tollarch-connect`, `.agents/skills/tollarch-console-review`
  - Critical CI workflow guards: `.github/workflows/publish-image.yml` and `.github/workflows/pages.yml` both hardcode `if: github.repository == 'caoergou/portico'` — MUST be updated to `'caoergou/tollarch'` (or allow both during transition) before renaming the GitHub repository.
  - Frontend theme localStorage key (`DESIGN.md`): `portico-theme` -> `tollarch-theme`.
  - Media files: `docs/media/og-card.png`, `docs/media/console-{groups,overview,request}-{en,zh}.png` (6 screenshots), `docs/media/tollarch-cinetic-{intro.mp4,intro.webm,poster.png}` (3 kinetic intro files).
