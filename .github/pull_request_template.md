## What changed for the user
<!-- One or two sentences, before and after, from the user's side. "Nothing: move-only" is a valid answer. -->

## Invariants touched
<!-- IDs from docs/invariants.md, for example INV-02, INV-11. Write "none" only when that is true. -->

## Card type
- [ ] move-only: no existing test assertion changed, black-box baseline shows zero difference
- [ ] behavior: every expected difference is listed above or in the counter-example table

## Verification (required)
<!-- Commands you actually ran on the final commit and what they printed. A pull request with this section empty is not reviewed. -->
| Command | Commit | Result |
| --- | --- | --- |
| `make check-fast` | | |
| Full gate in CI (required before the merge; link the run) | | |

## Counter-examples
| Action | Must see | Test name |
| --- | --- | --- |
| | | |

## Visual Evidence (Before & After)
<!-- Run OUT=shots BASE=origin/main PAGES=people,traces node scripts/console-shots.mjs with the affected routes, or omit PAGES for all. See docs/demo.md. -->
<!-- Mandatory whenever `web/` (excluding test-only files), `internal/gateway/portal.go`, or site visuals change
     (`scripts/gen_site.py`, `docs/index.html`, `docs/zh/index.html`, `docs/assets/`, `docs/media/`, and guide pages in more than their
     prose; see "What counts as a site visual" in .agents/rules/frontend.md).
     Push PNGs to `assets/ux-pr-screenshots` under `pr-<number-or-slug>/` (never onto `main`) and embed matching Before & After views below.
     For backend-only, test-only or strictly move-only PRs, and for new wording in guides, no screenshots are needed. Tell the reader why,
     for example `N/A — no frontend or site visual changes`. The check does not read that line; for a move-only PR it needs
     this heading and the checked box above. -->
| View / Viewport / Theme / Locale | Before (`main`) | After (this PR) |
| --- | --- | --- |
| | | |

## Design check
<!-- For every change of pages or components in `web/src` (F14, .agents/skills/console-design/SKILL.md). Otherwise: `N/A — no change of pages or components`. -->
- New or moved controls:
- Cold read:

## Docs synced
- [ ] `README.md` and `README.zh-CN.md`
- [ ] `docs/`, `AGENTS.md`, `docs/invariants.md`, `LESSONS.md`
- [ ] Not needed, because:

## Not run
<!-- Every check you did not run, and why. Write "none" when everything above was run. -->

## Checklist
- [ ] No code, test data or comments copied or adapted line by line from AGPL or GPL projects (INV-20)
- [ ] No keys, tokens, internal URLs or internal names
- [ ] Frontend (`web/`) and site visual changes include matching Before & After screenshots hosted on `assets/ux-pr-screenshots` (or marked `N/A` with a reason above when nothing visual changed)
- [ ] Plugin manifests only: links to the vendor's public endpoint and pricing docs with the date read; anything the format could not express is described above
