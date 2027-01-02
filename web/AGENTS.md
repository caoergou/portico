# web/ Rules

Tollarch uses React, TypeScript, Vite, Tailwind v4 and shadcn/ui on Radix. Run `make web` before building the gateway. Vite copies `public/` and writes the production bundle to `internal/gateway/webui/dist`. Go embeds this directory in the binary. A Go-only checkout keeps `dist/.gitkeep` and serves build instructions until the bundle is built.

Read `.agents/rules/frontend.md`, `PRODUCT.md` and `DESIGN.md` first. The rules below add to them.

## Layout

| Path | Contents |
| --- | --- |
| `src/main.tsx` | Entry point for the shell, setup and account links. Capture and remove invitation and reset fragments here before React renders |
| `src/App.tsx` | Sidebar, sign-in check, account menu and page switch |
| `src/components/ui` | shadcn/ui components, generated with `npx shadcn@latest add <name>`. Local edits are listed in the commit that makes them |
| `src/pages` | Register each shell page with its own `React.lazy` import in `src/pages/index.ts`. Sign-in, setup and account links load separately |
| `src/lib/routes.ts` | Page paths, bookmark aliases and navigation per role |
| `src/lib/session.ts`, `src/lib/portal.ts` | Session, safe sign-in return paths and same-origin API requests |
| `src/i18n/` | Page dictionaries assembled in `en.ts` and `zh-CN.ts`, registered in `index.ts` |
| `src/index.css` | The design token source (see `DESIGN.md`) |
| `public/` | Brand, client, model and provider icons and licenses. Regenerate catalog sprites and the vendor index with `scripts/generate_catalog_marks.py` |

## Hard rules

1. **Controls come from `src/components/ui`.** Pages never build their own button, segmented switch, popover, dialog, drawer, menu or table. A missing control is added with the shadcn CLI in its own commit.
2. **Tokens only.** No literal color (`#hex`, `rgb()`, `oklch()`) and no arbitrary Tailwind value (`p-[13px]`, `w-[calc()]`) in `src/pages`. Use the theme utilities (`bg-background`, `text-muted-foreground`, `border`) and the spacing scale. A missing token goes into `src/index.css` first, in its own commit.
3. **One key set.** Every locale in `LOCALES` must have exactly the English keys and placeholders. Chinese copy uses full-width punctuation.
4. **No internal concept on screen (INV-19).** Copy never says 渠道, 连接, 部署 or 上游, nor channel, connection, deployment or upstream.
5. **The frontend displays what the backend decided (INV-14).** Read verdicts from API fields; React escapes text by default, and `dangerouslySetInnerHTML` is not used.
6. **Keep the portal in one document.** Do not embed pages in frames or accept navigation or sign-out via window messages. If a future change introduces messaging, require an exact same-origin target, check `event.origin` against `window.location.origin` and verify the expected sender window.
7. **Dependencies.** Versions are exact in `package.json` and locked in `package-lock.json`. A new dependency needs its reason in the pull request and the maintainer's approval.
8. **Before & After screenshots are mandatory (F13).** Every PR that changes `web/` pages, components, styles, icons or user-facing i18n strings (anything beyond test-only `*.test.ts*` or strictly `move-only` code motion) must capture matching **Before** (`origin/main`) and **After** (PR `HEAD`) screenshots at identical viewports and states, push the PNGs to the `assets/ux-pr-screenshots` branch (`pr-<number-or-slug>/before-*.png` and `after-*.png`), and embed them in the PR description under `## Visual Evidence (Before & After)`.

9. **Check the design of the whole page, not only the control.** Before you add or move anything that a person sees, and again when it is built, follow [the console design check](../.agents/skills/console-design/SKILL.md). An issue that names a control is not a reason for that control. Fill in `## Design check` in the pull request, with a cold read by somebody who has seen only the pictures.

Keep the theme bootstrap first in `web/index.html` so the gateway can apply its CSP nonce. Keep stylesheets in the head and load page code through the Vite module graph. Keep page components out of the initial shell and the calendar out of member and status pages. `src/test/guards.test.ts` checks the bundle, page styling, copy and unsafe HTML. `src/i18n/i18n.test.ts` checks registered dictionaries.

For task, budget and setup changes, follow the [role walkthroughs](../DESIGN.md#start-with-the-decision). A person, a service account and an administrator test are separate callers. Use the service account owner and effective limits from the API.

Preserve the single-column member setup flow with one personal key, client quick starts, a copyable setup prompt, an inline test and model information. Keep the client setup wizard and API reference tabs aligned to the outer `PortalPage` width so long copyable commands do not truncate on desktop and switching tabs does not jump width. Vendor account creation asks for provider, API key and models. Infer protocol and default group, and fold optional routing, proxy and header fields. Never expose internal types, multipliers, quota points or top-up balances.

Use `portalFetch` or `portalJSON` for authenticated portal requests. Sign-in keys stay in memory and may travel only to this origin’s `/portal/api/` and `/admin/api/` endpoints. Use the server’s administration verdict for navigation. A personal key issued to an administrator still has member access only.

Keep bookmark aliases, language preferences, retired message names and both valid and invalid sign-in returns in `scripts/fixtures/portal-contract.json`. Both `src/test/contract.test.ts` and `scripts/test_portal_contract.cjs` exercise the contract. The Node suites use `scripts/portal-react.cjs` and the web workspace’s pinned dependencies to load real React modules. Use a browser for layout, keyboard behavior and native form validation.

## Checks

```
OUT=shots node scripts/console-shots.mjs # optional, from the root; BASE=HEAD PAGES=people,traces for a comparison
make web-check                        # npm ci, build, eslint, tsc, vitest
sh scripts/check_pr_visual_evidence.sh # verifies Before & After screenshots on PRs that change the UI or site visuals
make check-fast                       # the gate for most changes, which includes web-check
```

`npm --prefix web run dev` serves the console on Vite's port and proxies the API to a gateway on `127.0.0.1:8080`.
