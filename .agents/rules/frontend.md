# Frontend rules

Status: v1, 2026-12-02.

Read before changing `web/`, portal delivery or any text a user sees. The file map and loading rules are in `web/AGENTS.md`. Product facts are in `PRODUCT.md` and visual rules are in `DESIGN.md`. If either file is missing, stop and report. Do not write or infer one.

## Hard rules

| # | Rule | How to check |
| --- | --- | --- |
| F1 | **Display the backend's verdict** (INV-14). Availability, supported protocols, status, price state and permissions come from API fields. If the field you need does not exist, stop and ask for it; do not derive it from other fields. | The page reads the field; no `if` recomputes it |
| F2 | **Escape by default.** Render interpolated values, including confirmation text and translation parameters, as React text nodes. Never use `innerHTML` or `dangerouslySetInnerHTML`. | Feed `<img src=x onerror=1>` as the value and verify it appears as text |
| F3 | **URLs are allowlisted.** A value placed in `href` or `src` is `http:`, `https:`, a same-origin path, or a validated PNG data URL for icons. | Feed `javascript:alert(1)`; no link is rendered |
| F4 | **One key set across registered locales.** Add every key and its placeholders to every dictionary in `web/src/i18n/` in the same commit. Chinese copy uses full-width punctuation. The locale registry provides English fallback. | Run the registry-driven parity guard and view the page in each shipped locale |
| F5 | **Design tokens only.** No literal color. No new font size, radius, weight or breakpoint; breakpoints are 900 and 640; the only exception is a wide table that becomes stacked rows at the container width `@4xl` (DESIGN.md, Wide tables). A missing token is added to the token source first, in its own commit. | `grep` your diff for `#`, `rgb(`, `px` |
| F6 | **No inline HTML handlers or inline styles.** No `onclick=` strings or `style=` attributes. Wire events through React props, use `data-*` attributes for delegated actions, and style with classes. | Inspect the page source and rendered markup. The count of inline HTML handlers and styles may only fall |
| F7 | **Icons come from the registered sets.** Use `lucide-react` with the stroke in `web/src/index.css`. Use licensed brand marks from `web/public/{provider-icons,model-icons,client-icons}`. Regenerate catalog sprites and the vendor index with `scripts/generate_catalog_marks.py`. Never edit generated artwork by hand. No Unicode character as an icon, no remote image. | Keep the license with the artwork and verify public URLs and catalog symbols in the gateway tests |
| F8 | **Four states for every async block.** Show a loading skeleton, an empty state that names the next step, an error with retry and request ID, and success. Reuse `PortalLoading`, `PortalEmpty` and `PortalErrorView` in `web/src/components/portal.tsx`. | Screenshot each state |
| F9 | **An error is a next step.** Say what the gateway observed, then what to do when the gateway knows it, and show the request ID. Never state a cause or give advice that was not observed. Members never see upstream text. An administrator sees the stored reply of the provider in the request record (INV-08), and the message of a failed provider test word for word with secrets removed and a link to that record, as text, open. | Read the message without context |
| F10 | **One main task per page**, one accent button. Secondary actions go in a menu. | One accent button in the screenshot |
| F11 | **No internal concept on screen** (INV-19): no revision number, deployment ID, channel type number or multiplier. The request record shows the technical facts of a call (status, protocols, address, model ID, request IDs) open, never folded, and never an internal ID as a name; so does a failed provider test (HTTP status, API format, duration). | Search new strings in both dictionaries |
| F12 | **Keyboard and motion.** Focus is visible, Escape closes an overlay and returns focus, controls have accessible names, touch targets are at least 44px below 640px. Motion lasts at most 200ms and marks a state change. | Walk the main path with the keyboard only |
| F13 | **Before & After screenshots in every UI or site PR.** Any behavior/visual change touching `web/` (excluding test-only `*.test.ts*`), `internal/gateway/portal.go`, or the [site visuals](#what-counts-as-a-site-visual) must capture matching **Before** (`origin/main` baseline) and **After** (PR `HEAD`) screenshots at identical viewports, themes, locales and fixture states, archive them on `assets/ux-pr-screenshots`, and embed both in the PR's `## Visual Evidence (Before & After)` section. | `sh scripts/check_pr_visual_evidence.sh` passes and a reviewer can compare Before vs. After directly in the PR |
| F14 | **Every control earns its place on the whole page.** Follow the [console design check](../skills/console-design/SKILL.md) before and after the change: which decision it serves, whether its siblings are missing, what a phone shows, and a cold read by somebody who has seen only the pictures. | `## Design check` in the pull request names the controls and the reader; `scripts/check_pr_visual_evidence.sh` refuses a change of pages or components without it |

## Three layers and the configuration budget

| Layer | Holds | Limit |
| --- | --- | --- |
| Default | Required fields and the few options most users set | At most 3 required and 7 visible fields per create form |
| Advanced (folded) | Common optional settings | Closed on first view |
| Expert mode (a switch in settings, off by default) | Typed rewrite rules and long-tail settings | When off, its fields are not rendered at all |

- Before adding a setting, name the decision, the role making it and the risk of a default. Keep optional tuning folded. Surface provider destination, charges, scope expansion and destructive effects before confirmation.
- Defaults must work: a form saved with only its required fields produces a working object. Each form has a case that proves it.
- Start with provider, key and model. Infer safe protocol and routing defaults. Show the actual origin and proxy before sending a credential. Never infer authorization to add a recipient or make a paid call.

## Product review

Use the [decision walkthroughs](../../DESIGN.md#start-with-the-decision) for the workflow that changed. Compare a first-time user and a returning administrator. For general access flows include a person and an unattended agent. Record any added choices and which repeated action they remove. Keep the same request ID in both roles, with server-projected fields for each role.

## The impeccable flow

Design check (F14, first half) → designer runs `shape` and fixes the plan → executor implements → `detect` on the running page → `shot` → cold read (F14, second half) → designer or maintainer signs off.

| Role | May run | Must not run |
| --- | --- | --- |
| Executor | `impeccable context`; `impeccable detect <URL of the running page>`; `impeccable shot` | `init`, `login`, `health on`, or any command that signs in, uploads, installs hooks, or writes `PRODUCT.md` or `DESIGN.md` |
| Designer | The above, plus `shape` | — |

- Run `detect` against a running page. The portal is rendered by script, so scanning static files finds nothing.
- If the launcher fails, do not retry and do not download anything. Report it and work from `PRODUCT.md` and `DESIGN.md`.
- Act on findings inside your card. List the others in your report.
- Use the local fixture gateway and a test account. Never drive a browser that is signed in to real accounts.

## What counts as a site visual

The guide pages are generated from Markdown, and new wording is reviewed as text. Screenshots are for everything else.

| Your pull request changes | Before & After screenshots |
| --- | --- |
| `scripts/gen_site.py`, `docs/index.html`, `docs/zh/index.html` or anything in `docs/assets/`, even if only words in it | Required |
| Any file in `docs/media/`, also on its own | Required |
| A generated guide page (`docs/site-docs/`, `docs/zh/site-docs/`) in more than its prose, or a page that is new, renamed or deleted | Required |
| Generated guide pages in their prose only, in one language or both | Not required |
| Markdown without a generated page, such as a README | Not required |

One required row makes screenshots required for the whole pull request.

**Prose** is what plain Markdown makes in the article, in its folded steps and in the outline beside it. Adding, rewording, moving and removing it needs no screenshots:

- paragraphs, line breaks, rules, bold, emphasis and quotes;
- headings from `#` to `####`;
- links with an address and nothing else, and empty link targets (`<a id="…"></a>`);
- code, inline or in a block, without a class or with one language class (`language-` and a name of letters, digits, `_`, `+` and `-`);
- lists, and tables without column alignment.

**Everything else is visual**: a picture, a link with a title or without an address, code with another class or language name (one with a dot, for example), a folded step that is new, removed or opened, raw HTML with another tag or attribute or in another notation than the generator writes (`<br>` instead of `<br />`), an HTML comment, the overview boxes at the top of a guide, the navigation, the script and the head of the page. Outside the prose the source of the page is compared character by character. A page that cannot be parsed counts as visual too.

Two changes are not found, so the reviewer looks for them in the diff of the Markdown:

- An element that stays the same and only moves within the prose, such as a picture that now stands after another paragraph.
- Where a link leads. The address of a link in the prose is not compared.

This check is a reminder, like the rest of F13, which counts the links to pictures and does not look at the pictures. It is there to find what changes in a page outside its prose after somebody edits the Markdown, the generator, a style or a media file. It is not a defense against a generated page that somebody edited by hand to pass it. A page that differs from the output of `make site` fails `make check-site`, which builds the site and compares it with `docs/`. The reviewer reads the result of the `make check-site` step in the `static` job for the head of the pull request. If the step has neither passed nor failed, the reviewer runs `make check-site` in a clean checkout.

`scripts/compare_guide_pages.py` compares the two versions of each page, from where the branch left `main`. It needs both commits, as in CI (`BASE_SHA` and `HEAD_SHA`). With file names alone every guide page counts as visual.

When nothing visual changed, write `N/A` and the reason under `## Visual Evidence (Before & After)`. That is a convention for the reader. The check does not read it.

## Screenshot matrix & Before/After PR visual evidence

| Axis | Values |
| --- | --- |
| Comparison | **Before** (`origin/main` baseline) and **After** (current PR commit) under identical fixture data |
| Width | 1360 (or 1440×900 desktop frame) and 375 |
| Theme | light and dark |
| Language | English and Chinese |
| State | loading, empty, error, success, for every page the card changes |

- That is 8 shots per state per changed page for the full matrix, plus matching **Before** and **After** comparison frames for every visually changed view. At 375 the page does not scroll sideways. The browser console shows no error.
- New foreground and background pairs meet contrast 4.5 for text and 3 for large text and control borders, in both themes.
- Screenshots are evidence for one commit. Retake **After** screenshots after any later UI commit.
- **Storage & PR embedding**: Commit PNG screenshots to the dedicated `assets/ux-pr-screenshots` branch under `pr-<number-or-slug>/before-<view>.png` and `pr-<number-or-slug>/after-<view>.png` (never commit binary screenshot blobs onto `main`), and embed both images in the PR body under `## Visual Evidence (Before & After)` using `?raw=true` URLs (or permanent GitHub attachment URLs). PRs without a visual change (backend-only, test-only, or new wording in guides) state `N/A` and the reason in that section for the reader, for example `N/A — no frontend or site visual changes`. The check does not read it.
