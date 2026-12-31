# Tollarch Portal Design System (`DESIGN.md`)

This document covers the console on the development branch. [Product scope](PRODUCT.md) defines the audience. [Roadmap](docs/roadmap.md) identifies proposed behavior.

The Tollarch portal uses a calm, minimal visual system. Keep each task discoverable. Disclosures hold optional form fields or a short supplement to a row. Keep main content and errors visible. The React console and its account pages in `web/` share this design system.

---

## Start with the decision

Design for a technical administrator who runs the gateway alongside another job. Sometimes that person is also the only user. Give a colleague and a scheduled job separate access, then explain the bill when something changes. Keep the primary workflow useful with a single provider, a single person and no platform specialist. Coding clients and ordinary API consumers share this workflow.

| Moment | Show first | Reveal when needed |
| --- | --- | --- |
| First provider | Destination, model, who can use it and whether testing can cost money | Proxy, protocol, retries and routing overrides |
| First caller | Personal or service identity, responsible owner, usable model and effective limits | Key scope, expiry, group precedence and policy details |
| Unexpected spend | Period, currency, settled amount, holds, available balance and incomplete charges | Task evidence, individual request, attempts, rate source and usage dimensions |
| Provider change | Affected people and agents, change in price or access, confidence and safe next action | Compatibility checks, changed bindings and recovery options |
| Incident | A member sees the reason, next step and request ID. An authorized administrator can inspect the same call. | Only the additional evidence appropriate to that role |

These are review criteria for new work. Verify what the current API actually exposes. Explain missing evidence and link an unresolved gap. Keep control over identity, cost, credentials and outbound destinations visible before confirmation. Hide optional complexity without hiding risk.

### Two walkthroughs for a design review

1. **Give a scheduled job access.** Show the difference between an administrator's probe and a call from the new account. Explain why an account with no personal default can still be covered by a shared budget. State who can disable it.
2. **Explain a refusal.** With 100 available at the start of the day, 90 settled and 8 held, a request needing 3 cannot start. Both views should explain the remaining 2 within their visibility rules. A local refusal has no provider charge. A canceled request that reached the provider can still have an unknown charge.

Check each affected journey at narrow and wide widths with keyboard navigation. Compare the ordinary path before and after. For every new required choice, record why a safe default cannot be inferred. For every new control, follow the [console design check](.agents/skills/console-design/SKILL.md): its siblings, the whole page at both widths, and a reader who sees only the pictures. Use the existing components below and the [field limits](docs/invariants.md#inv-19-simple-by-default).

## 1. Visual System Tokens (Single Source of Truth)

The token source is `web/src/index.css`, which maps these tokens onto the shadcn/ui variables (`--background`, `--primary`, `--border` and so on) for light (`:root`) and dark (`.dark`).

The table below names the design palette. In shadcn/ui, the primary action uses `--primary` and `--primary-foreground`. The CSS variable `--accent` supplies the hover wash. Match the light and dark values in the same change. Keep a single `:root` and a single `.dark` in `web/src/index.css`. Page stylesheets must never redeclare these blocks, define custom properties or use literal colors or `clamp()`. `scripts/member-design.cjs` checks both themes through the portal test suite.

### 1.1 Color Scale

| Token | Semantic Alias | Role | Light | Dark |
| --- | --- | --- | --- | --- |
| `--n-0` | `--paper` | Page background | `#fcfcfa` | `#101013` |
| `--n-50` | `--wash` | Code blocks, subtle fill | `#f5f4f0` | `#18181d` |
| `--n-100` | `--hover` | Hover wash | `#eeede8` | `#1f1f25` |
| `--n-200` | — | Active wash | `#e6e4de` | `#27272e` |
| `--n-300` | `--line` | 1px hairline divider | `#e3e0d9` | `#2a2a32` |
| `--n-400` | `--line2` | Outlined button & link underline | `#c9c5bc` | `#3c3c46` |
| `--n-500` | `--controlLine` | Input & select borders, a switch that is off (`--control`) (`>= 3:1` contrast) | `#8a867d` | `#72727e` |
| `--n-600` | `--mute` | Secondary copy, timestamps, labels (`>= 4.5:1`) | `#67635b` | `#9898a3` |
| `--n-700` | `--text` | Body copy, table cells | `#403e39` | `#d0d0d7` |
| `--n-800` | `--codeInk` | Code text | `#2e2c29` | `#e4e4e9` |
| `--n-900` | `--ink` | Headings, primary figures, active nav | `#252421` | `#f4f4f6` |
| `--accent` | `--acc` | Single solid CTA per screen & focus ring | `#534aa6` | `#b6adff` |
| `--accent-hover` | `--accH` | Primary CTA hover | `#3f338f` | `#cbc5ff` |
| `--on-accent` | `--onAcc` | Text on `--accent` | `#ffffff` | `#15122b` |
| `--accent-soft` | `--accSoft` | Selected highlight surface | `#efedf8` | `#2a2646` |
| `--ok` / `--ok-soft` | — | Ready / normal status dot | `#1f6b42` / `#e9f5ee` | `#7fcb9d` / `#16281f` |
| `--warn` / `--warn-soft` | — | Cooldown / near-limit / attention dot | `#8a5a00` / `#fdf3dc` | `#eec06d` / `#2c2415` |
| `--bad` / `--bad-soft` | — | Failed / paused / action-needed dot | `#b0302f` / `#fdeeee` | `#ff9a98` / `#321c1e` |

- Use **one solid accent button per screen**. Choose the default `Button` for the primary action. Give secondary actions an outline or use underlined links.
- The **theme switch** follows `prefers-color-scheme` until the user chooses a theme. Store only the non-secret preference in `tollarch-theme` in local storage. Apply `.dark` on the document root before first paint.

#### Account icon badge colors

Use these eight color pairs as the account badge palette. Reference theme utilities in components and keep color definitions in `web/src/index.css`. Verify at least `4.5:1` contrast against the actual background in both light and dark themes, including system and explicit dark mode.

| Color | Light foreground / background | Dark foreground / background |
| --- | --- | --- |
| `slate` | `#364152` / `#e8ebf0` | `#d4dae4` / `#272c35` |
| `indigo` | `#3d358f` / `#e9e7fb` | `#c8c0ff` / `#2b284a` |
| `blue` | `#17558e` / `#e5f0fb` | `#a8d0ff` / `#172e47` |
| `teal` | `#145e59` / `#dff3f0` | `#9cddd6` / `#123b38` |
| `emerald` | `#1c6240` / `#e1f3e8` | `#a2dfba` / `#183629` |
| `amber` | `#765000` / `#fbefd5` | `#ffd58a` / `#3b2b12` |
| `coral` | `#8c342d` / `#fbe7e3` | `#ffb8af` / `#432321` |
| `plum` | `#753564` / `#f4e7f2` | `#efbce6` / `#3c2538` |

### 1.2 Typography

- **Families:** One system sans-serif stack (`--font-sans`) and one monospace stack (`font-mono` for keys, model IDs, request IDs, and code blocks).
- **Sizes:** `12px`, `13px`, `14px`, `16px`, `22px` and `28px`. Page titles use `22px`; overview figures use `28px`; section headings use `16px` at weight `600`; headings of a part inside a section use `14px` at weight `600`; a label above a group of choices uses `12px` in the muted color. Every heading is drawn by `Heading` (`web/src/components/heading.tsx`), which holds this scale; the first line of a record in a side panel has the size of a page title.
- **Weights:** `400` and `600` only.
- **Numbers & currency:** Tabular numbers (`tabular-nums` / `font-variant-numeric: tabular-nums`). Amounts are displayed in the system-wide display currency with two decimal places: USD with its sign (`$412.60`, `$0.04`), other currencies followed by their code (`2,947.14 CNY`). An amount whose currency has no exchange rate is shown in its own currency beside the others and is never added to them. Prices per million tokens use the display currency too: two decimals from 1 up, three significant digits below 1 (`12.80 / 38.39 CNY`, `0.432`, `0.0375`), with the code written once per pair. The cost of one request follows the same rule, in the list and in its record, so that small requests can be ranked. Only the price editor shows the exact value. The **Billing** tab of Request records shows amounts at stored precision, so that they equal the CSV. Never show microdollars, internal card IDs, or algorithm names in UI text. Chinese text puts a space between numbers and CJK characters (`12 月 5 日`, `3 人`).
- **Dates & times:** The switch in the sidebar footer selects the browser's zone or UTC for the whole console; it stands in the row of the theme and language buttons and shows the offset in use, while its name also says what a click does. `web/src/lib/time.ts` holds every format and `Time` (`web/src/components/time.tsx`) draws a moment; a page never formats a date itself, and a guard test checks this. A browser in UTC has one clock, so the footer shows `UTC` without a switch.
  - Use a relative time where recency matters (last used, last seen) and an absolute time in logs and audit.
  - State the zone once per list, in the column header or the day heading, or beside a single time (`2026-12-23 02:41:07 UTC+8`). The clock has 24 hours in every language.
  - A long request list is grouped under day headings (`Today · December 23`, `今天 · 12 月 23 日`) and its rows show only the clock. A shortened time shows both zones and its age on hover, focus and tap.
  - A column of relative times names the zone in its header, because `Yesterday 18:41` is a clock time. Without a header, as on a phone, the zone stands beside that time.
  - A day in a filter is a day of the selected zone and is sent as exact times. It can have 23 or 25 hours.
  - Daily totals are stored by UTC day and limits reset in the billing zone of the instance. The switch does not move them; they name their own zone (`Counted by UTC day`, `Spent this month (UTC+8)`, `按 UTC 日期统计`).
- **Durations:** `formatDuration` in `web/src/lib/time.ts` writes each value in the unit of its own size: `349 ms`, `15.3 s`, `2 min 5 s`. A column has no shared unit, because a short value beside a long one would read as zero. The details of one request use whole milliseconds (`exactDuration`), and the time that is left counts down as `59:01` (`countdown`). A page and its texts hold no unit of their own; a test checks both languages.
- **IP addresses:** `IPPlace` (`web/src/components/ip-place.tsx`) shows the gateway's answer about an address on the line below it: country, area and operator marked as approximate, `内网地址` / `Internal address`, or `没有位置信息` / `No location data`. A record and the page that confirms `tollarch login` also say how far to trust it. In the request list the address stays alone, and hover, focus or tap shows the rest.
- **Who sent a request:** A service account is shown by `ServiceAccountName`, or `callerText` in a line of text (`web/src/components/service-account.tsx`): its name with the muted note `服务账号` / `Service account`, or `已删除的服务账号` / `Deleted service account` with its ID as the note. Every answer of the gateway says which; a page never works it out from a list of names.
- **i18n:** Portal copy lives in `web/src/i18n/`. The locale registry provides English fallback, and the registry-driven parity guard requires every locale to have the same keys and placeholders. Chinese copy uses full-width punctuation, and Intl-formatted dates and lists follow the locale. Section headings are concise standard product nouns (`概览`, `待处理`, `成员花费`, `个人密钥`, `客户端配置`, `本月用量`, `请求记录`).

### 1.3 Grouping, Surfaces, Spacing & Breakpoints

- **Separators:** A `1px` hairline separates rows of one list or table. White space separates sections. Draw no line above or below an empty section. The page header and the tab bar keep their bottom hairline.
- **Disclosures:** A disclosure (`<details>` or an accordion) holds optional form fields or a short supplement to a row as defined in §2.1. Never put main content, errors, technical facts, examples, metrics or navigation in one. The one exception is the personal section in the sidebar of an administrator (§2). Main content is shown or left out, never folded.
- **Healthy state:** When nothing needs attention, say so once in one summary line (`所有供应商正常` / `All providers healthy`, followed by `没有异常` / `No problems` for the period). The gateway decides that (INV-14). No green line stands above something red or amber, and a verdict that is missing reads as not known. A section appears only when it has rows; do not add an empty state that repeats the summary.
- **Section headings and links:** Section headings are `16px` at weight `600`. A link to another page is accent text, underlined on hover, with no arrow or chevron and no button frame.
- **Frames:** The live strip and overview stat blocks can use a `1px` frame with a `10px` radius and no shadow. Do not nest framed sections.
- **Overlays only:** Static content uses no `box-shadow`. Drawers, popovers, modals, and chart callouts use `--shadow-overlay` plus a `1px` border (`--overlay-border`) in light mode, and `1px solid var(--n-400)` (`--overlay-border`) with no shadow (`--shadow-overlay: none`) in dark mode.
- **Clickable rows** mark the main content inside the list item or table cell with `data-row-main` and the name with `data-row-title`. Hovering anywhere on the row shows a pointer, the accent background and an underlined name. Keyboard focus underlines the name too. Use a real link for a page and a button for an action. Keep other controls independent and text selectable. Rows without a destination keep the default cursor.
- **Page width:** Every page uses the same `1120px` outer width (`max-w-280`), set only in `PortalPage`. The header keeps the same left and right edges on every page and tab. Only form content inside a page may be narrower: forms use a left-aligned column of at most `720px` (`max-w-180`), and first-run member setup at most `680px` (`max-w-170`).
- **Controls:** All inputs, selects, segmented switches and buttons share one `36px` control height (`44px` below `640px`). The height comes from the component, never from a page. The small sizes are only for actions inside a table row or list item, and for suggested values beside a field. A browser select is a `NativeSelect` and looks like the shared dropdown. A filter chip and the `Clear filters` button after the chips are `32px` high (`44px` below `640px`).
- **Copy:** A short name or ID has a small ghost icon right behind it (`CopyName`, `CopyID`), never a button with text and never a button at another place of the page. A button with text copies a whole block, such as a command or a configuration.
- **System tabs:** `macOS`, `Linux` and `Windows` stand directly above the line they change, on its left edge (`OsToggle`). Above a command box they touch it: `attached` on the tabs and `tabbed` on `CommandLine`. The detected system is selected; an unknown one is Linux. They are never in the page header.
- **Refresh:** Every page of the sidebar whose data can grow old while it is open passes `refresh` to `PortalPage`, which draws the button (`web/src/components/refresh-button.tsx`): one per page, an icon in the header before the actions, for everything the page shows. No section has its own, and a page that needs none has none. How often a page reads by itself is a menu behind the icon, off by default, and only My usage offers it.
- **Period:** `PeriodMenu` (`web/src/components/period-menu.tsx`) is the only control for a period: a button that says what is shown, with `今天` / `Today`, `近 7 天` / `Last 7 days` and so on under the same names everywhere, and a calendar where any days can be picked. It stands at the end of the search row, or in the header of a page without a list. A period that cannot be changed is a word beside its number, never a disabled control.
- **Filters of a list:** A filter covers every value of its kind, or the list has no such filter: never a button for one capability, one status or one provider. Use `ListFilters` (`web/src/components/filters.tsx`): one chip per filter, all visible, below the row with the search and the period. Where the page has the whole list, `CountFilter` shows its states with their numbers before the chips; a list that the gateway pages cannot count them and has a chip instead. A panel in which models or accounts are ticked has one select, because a sheet does not open over a panel. A way to another view of the same entries, such as `Subscriptions` on Providers, stands at the end of the row with the search (`more`), never among the chips. A guard test keeps other forms of these three controls out. An empty chip has a dashed line and a plus; an active one shows its name and value and has a second button that removes it. The last item is `Clear filters`, only while a chip is active. Below `640px` one button in that row opens a sheet with a name above every field, and only the active chips stay above the list. The first result of a list stands on the first screen of a phone: figures and a chart above it are low there (`StatStrip aboveList`), and what another page says too is left out.
- **A record in a list:** Follow §2.1. Keep actions that cut off access in the `…` menu and confirm them once in a dialog.
- **Result before saving:** A panel that changes a limit shows what will apply after saving, as the gateway computes it, and cannot be saved before that is known. When someone else saved first, it says so and saves nothing.
- **Wide tables:** A table with too many columns to fit beside the sidebar changes to stacked rows by the width of its container (`@container`, `@4xl`), not by another window breakpoint. This is the only use of a container query, and `@4xl` its only width.
- **One left edge:** On a page, headings, tables, lists and toolbars start on the same x and end on the same x. The first and last cells of a table have no outer padding. A borderless button at the edge moves out by its own padding, so that its icon or text stands on the edge. Column headers are `12px` in the muted color.
- **Sidebar:** The desktop sidebar is `200px` wide. Below `640px`, the hamburger opens a drawer. Focus moves to the current page in the drawer and Escape returns it to the toggle. Sections are separated by space and their label, without a line. While items wait beyond an edge, the list fades there (`scroll-cue`), as in the command palette; the focused and the current item scroll clear of the fade. The footer contains the account, role, personal access, time zone, theme and language.
- **Brand:** The Metered Arch has a solid left pillar and a lilac slice above the white foot of its right pillar. Use the 26px light and dark marks on the console and the adaptive SVG or 64px PNG favicon in tabs.
- **Breakpoints:** Only `900px` and `640px`, except for the one container width under **Wide tables**. Below `640px`, interactive controls and touch targets enforce `min-height: 44px` (the time and the IP address in a stacked list row are the one exception: their touch area ends at the lines above and below, because a tap there opens the record, which has the full time and the location too; a switch keeps its shape and extends an invisible touch area to `44px` instead; one that is locked is an outline in its on or off color, never faded), model prices move beneath model names rather than hiding, and horizontal overflow is zero.
- **Focus, selection & motion:** `:focus-visible` uses `2px solid var(--ring)` with `outline-offset: 2px` (components using their own focus ring keep `outline-none` / `outline-hidden` so rings never double). `PortalTabs` uses manual activation: `ArrowLeft`, `ArrowRight`, `Home`, and `End` move focus only (relative to the currently focused tab, ignoring modified keys), and `Enter` or `Space` activates the focused tab. Text selection, caret, and scrollbars are themed from the palette in both modes. Motion marks state changes only: state transitions `100–120ms`, panel enter `160–200ms ease-out`, panel exit `120–160ms ease-in`. Animations are disabled under `prefers-reduced-motion: reduce`; non-animated status labels and `aria-busy` remain active.

---

## 2. Navigation & Information Architecture

Members see their personal pages, without a section label. Administrators see three sections in this order: **Operations** (`运营与监控`: Overview, Inbox, System health, Request records), **Configuration & governance** (`配置与治理`: Providers, Models, Members, Plugins, Settings, Change history) and **Personal** (`个人工作台`: the pages of a member). There is no switch between two modes. **Personal** folds: it starts folded on a phone and in a window up to `768px` high, where the whole menu does not fit, keeps the choice of the reader, and is open whenever a page in it opens. The current link uses accent text on a tinted background. The sidebar `Inbox` badge and the `Overview` status banner both show the count of `actionable` items returned by `GET /admin/api/pending` (access requests, guardrail alert, failing routes, and enabled models that are unpriced or missing an exchange rate, deduplicated per model). Shared group limit alerts are shown in their own section on `/inbox`, above **For your information**, and are not counted in the badge or banner because their verdicts need the request records of their period that `/admin/api/pending` does not read. Watch-only items (`tool_change`, `service_account_owner`, and members near monthly budget) are shown in **For your information** and are not counted in the badge or banner. When any actionable kind is in `unknown` or `/admin/api/pending` cannot be read, the badge is hidden and `Overview` and `/inbox` state that pending items could not be checked instead of showing a complete total or "All clear". No two icons look alike: **Client setup** has a plug and **Command line** the only terminal. Interface icons use a `24px` grid, a `1.5px` stroke and render at `16px`.

`web/src/lib/routes.ts` defines the 17 shell pages, role checks, bookmark aliases and retired addresses. Members start at `/connect`, or at `/connect/tools` while they have neither a key nor a request, and administrators start at `/overview`. API reference is available by URL and stays outside the sidebar, and **Account** opens from the menu with the member's name below it. The command palette (`Ctrl K`, `⌘ K`) has the same sections in the same order for an administrator. Before a search it shows every page of the first two sections, their actions and three personal entries; a member sees four actions and four pages. A page is also found by other words for it in English and Chinese (`PAGE_WORDS` in `web/src/components/command-data.ts`), and the best match comes first. File-managed models still appear under Models. Administrators review packages on the separate Plugins page.

| Role | Page | Route | Purpose |
| --- | --- | --- | --- |
| Member | **Models & limits** (`模型与额度`) | `/connect` | Single-column setup, available models with prices, status and what each can do in words, monthly spend, remaining limits and recent activity |
| Member | **Client setup** (`客户端接入`) | `/connect/tools` | Choose a client → set up → verify. Give each step one primary action. Put the model, system, and available setup methods behind **Change**. State whether the copy includes a key or needs one. Start step 2 with the install command while no computer is signed in. A new key stays in the settings, in memory only, until the reader hides it or leaves, and no button puts a template without the key in its place. For a manual check, wait for the first read and match the selected key. |
| Member | **Command line** (`命令行工具`) | `/cli` | Show this destination in the menu and search only when the download list contains a build. Keep old links useful with a manual alternative or a local demo link. What `tollarch` does in one sentence and three facts, then one line that installs it and signs in. Beside it a terminal shows an example of the selected command, as text. After it: one line to set up a client, the everyday commands, update and remove. The manual download is in a side panel. Once a computer is signed in, the page says on how many and the commands come first. Every command exists in `tollarch help`, and every example is the real output for made-up data |
| Member | **My usage** (`我的用量`) | `/usage` | Own recent requests with time, model and cost. Failed rows show a plain-language reason, next step and request ID |
| Member | **Personal keys** (`个人密钥`) | `/keys` | Issue, copy and revoke personal keys and manage tools |
| Member | **API reference** (`API 参考`) | `/api-reference` | Protocol examples for available models |
| Member | **Account** (`账号`) | `/account` | Who is signed in, then **Sign-ins and devices** as on the page of a member, with the browser in use marked |
| Admin | **Overview** (`概览`) | `/overview` | One box with a line on the providers (an alert as on System health, else the provider that needs a look first, with what failed there) and, below it, the actionable pending count from `GET /admin/api/pending`, a compact guardrail notice linking to `/inbox` when a policy alert exists, weekly and monthly spend and daily trends. The request route chart is shown, unfolded, only when two or more providers answered requests in the range; with one provider a sentence names it. Requests that still run have a number of their own. Requests that reached no provider are counted by the gateway's cause |
| Admin | **Inbox** (`待办`) | `/inbox` | Three sections: **Needs action** (the full `GuardrailAlert`, access requests, failing routes, and enabled models that are unpriced or missing an exchange rate, matching the sidebar badge and Overview banner item-by-item), **Shared group limit alerts** (enabled group pools whose set daily, weekly or monthly limit is near or reached; not counted in the badge because `/admin/api/pending` does not read request records), and **For your information** (tool version changes, service accounts needing an owner, and members near monthly budget; not counted in the badge). Links out to fix a provider or to set a price, exchange rate, or limit carry `?from=/inbox` for a reload-safe way back |
| Admin | **System health** (`运行状态`) | `/status` | The current alerts first: each names the provider and its state, then says who answers instead ("Member requests for {model} can go to {provider}. Service accounts need approval to use subscriptions.") or, in red, which requests fail, and has one main action. Without an alert one line says how the providers are. Then every provider as the gateway judges it, also a disabled one, with its figures of the last 24 hours, and the last 60 minutes, which read themselves again every 30 seconds while visible. A session is titled with the person and the client. A compact guardrail notice links to `/inbox` when a policy alert exists. Alerts, active sessions, status changes and recent failures each appear only when they have rows; a failed request shows the gateway's cause |
| Admin | **Models** (`模型`) | `/models` | Compare models by providers, price and status, and test one in place. The page of a model starts with its figures for 24 hours, 7 or 30 days, the chart, why requests failed, who uses it and the latest requests. The providers follow in the order they are used, with one set of actions each, then access. Each price names its source, and a missing price says what follows from it and how to set one; the list has a mark and a filter for it |
| Admin | **Request records** (`请求记录`) | `/traces` | Find a request by ID or by filters, inspect task sessions (`/traces?view=sessions`), or reconcile a period by billing group (`/traces?view=billing`). **Billing** shows settled totals per billing group and Unallocated in each stored billing currency (never adding different currencies together), names the requests that the total leaves out in one line below it, only for states that have any, shows the native amount and the stored exchange rate of a converted request, and downloads the FOCUS CSV for the selection on screen. A row of the group table filters, with a filter icon, a check while selected and no underline; a row of the request table opens the request panel. A task is chosen in its row, not typed. In Individual requests, a row has the facts of the request, with the IP address below the client. A trial in the console and an administrator's test stand in place of the client, in the text color with a small icon, never as a badge or a column; the member column names who ran it. Administrators' tests are left out by default, and one line above the list gives their number and shows them; the chart, the totals and the CSV have the same selection. The record of a test says this below its headline, with who ran it, and links to the model, or to the provider account when an old test did not record its model. A figure elsewhere that counts tests links to records with them. A note below the model appears only for a result other than success, several attempts or a redaction; an unknown cost is said once, in place of the amount. While the cost filter asks for unknown costs, the reasons stand above the list, each with its count and next step; a reason is a switch that narrows the list. The request ID is in the record. The record leads with what was observed (HTTP status, or who ended the request and when), then the protocols and address of the call, the steps in order when there is something to order, the provider's original reply to a failed call, usage, and other information. What the guardrail did sits under the headline: redacted, only recorded, nothing found, or not checked. Nothing is folded and no value appears twice. A request the client canceled has a neutral color |
| Admin | **Providers** (`供应商`) | `/vendors` | Check accounts and add one with three fields, collapsed optional settings and a single primary action to save and test. The list shows provider, status with what failed in the last 24 hours, and success rate with request count and spend for the last 30 days. The detail shows one row per model and one table with requests, success, total time, first token and output speed per model |
| Admin | **Members** (`成员与预算`) | `/people` | See who is close to a limit, who has none and who called last: each row shows what the person spent this month, and usage against the limit closest to being reached, with its source. The name opens the page of the member, and every row can change the limit. Invite members, set limits for everyone and for groups. The group list has one column for the limit per member and one for the shared group limit; models are a count with the largest families beside or below it on one line, and the count opens the list. Without room for columns a group takes a line for each fact and leaves out a limit that is not set. The gateway decides which models a group may use and which amounts its members get (INV-14) |
| Admin | **One member** | `/people/<id>` | What limits this member: usage against the closest limit, then a table with the personal limit, the group's limit per member and the default for everyone per period, and the one in effect; the shared group limits; then groups, the member's billing group (where the spend is recorded, with no effect on models or limits; service accounts have the same control under Service accounts → Manage), models, individual permissions and keys; then **Sign-ins and devices** (`登录与设备`): the last sign-in and the last request, open browsers and signed-in computers in groups of their own, each with the action that ends it and a question that says what stops working, then ended sign-ins. The page starts with who this is, their state and how they joined. The gateway decides which models a member may use and what gives them (INV-14). No entry of its own in the sidebar |
| Admin | **Plugins** (`插件`) | `/plugins` | Browse by type, inspect permissions and configure the lifecycle of signed packages. File-managed plugins remain read-only. |
| Admin | **Settings** (`系统设置`) | `/settings` | A section for each domain with its note on the left and its rows on the right: the installation (public URL and sign-in methods, read-only, each naming its setting), provider visibility, currency and exchange rates, the model catalog, and exports. Safety guardrails (the state in effect with one example, which says that it stays until you save, then a switch for each kind of key and a switch for each type of personal data covering its formats beside what is not checked, and one save that names each change and marks what is no longer protected), and the outbound proxies that a provider can choose. The built-in system and direct modes are not listed as proxies. A tab with unsaved changes says so and keeps them; leaving the page asks once and names the sections |
| Admin | **Change history** (`操作审计`) | `/changes` | Who changed providers, models, members, limits, guardrails and proxies, and what changed. Last entry of the governance group |

Start from the provider account table. Count accounts, group them by provider and link the access status on each subscription account to its decision. Show a common allowance once with its full account count, including when the table is filtered. A pool name filters the table. Editing its membership is a separate action. Keep the account selected across access and usage views. Bind a pending decision to its account through navigation and refresh.

In **Providers → Subscriptions**, keep **Accounts** and **Usage and resets** separate. **Models** owns caller access. A subscription review shows the effects of those permissions with counts for people, service accounts and models. Expand for identities and fixed names. Keep the actual destination, extra-charge risk and action visible. A second caller picker would create two places to maintain the same access. Use one consumption bar. Mark even use with a contrasting tick at the fraction of the fixed period elapsed when the reading was taken. Label the tick and the actual percentage. Omit the tick for rolling windows and unknown periods. Show usable resets alongside the unexpired total. **Account pools** only groups accounts. Members never need to identify a subscription, pool or payment arrangement to use an approved model.

Preserve bookmarks. `#catalog` opens `/connect`. `#home`, `#review`, `#requests` and `#overview` open `/overview`. `#access` opens `/people`, `#audit` opens `/traces`, and `#proxies` opens `/settings`. Both `#plugins` and `/settings?tab=plugins` open `/plugins`. Other retired addresses include `/settings?tab=audit` opens `/changes`; `/people?member=<id>` opens `/people/<id>`; `/people?pending` opens `/inbox`. Keep query handling and other aliases covered by `scripts/fixtures/portal-contract.json`.

Sign-in (`/signin`), first setup (`/setup`), invitations (`/invite/accept`) and password resets (`/invite/reset`) share the account layout and theme and language controls. The page that confirms `tollarch login` (`/cli/login`) uses the same layout: it names the account, code, computer, system, start and expiry, sends nothing until **Allow** or **Deny** is pressed, and cannot be framed. After **Allow** it names the next steps and waits for the first request from that computer. These pages have no sidebar.

Label the billing method next to each usage source. Give subscriptions and metered APIs distinct icons and words. For a caller's request mix, show one donut with the included count in the center. Use the same order for the slices and the selectable legend. Label each entry with its method, name, request count and percentage. On phones, expand usage and cost together. Show a single source directly. Above five sources, keep the four busiest and put the rest in one expandable entry. Count a mixed request once. Local refusals stay in the request log and outside the denominator. Keep the metered equivalent separate from actual charges and omit incomplete comparisons.

Review the same call from both sides. An administrator starts at the member in **Overview**, keeps the date range, chooses a usage source and opens a request. Two subscriptions with the same display name must be distinguishable, including when each call costs zero. Renaming or withdrawing the account must preserve the original request details and exports. A member sees the public model, their own usage, applicable price and what they can do next. Run both walkthroughs with the same request ID.

### 2.1 Pages, panels, dialogs and disclosures

| What opens | Surface | Examples |
| --- | --- | --- |
| An item managed across several sections | Page with an address and a way back | Provider, model, member |
| A record read alongside others | Right panel over the list, with previous and next | Request, task session, failure, audit entry, member's model details |
| A short task on the current page | Right panel with Save at the bottom, always in reach | Provider or proxy settings, group limits and models, invitation, new group |
| One question or up to three fields | Centered dialog | Confirmation, rename, new key, pause a session |
| A little more about one row | Expand in place for a short readout or one control | Price details, changed fields |

A page name is a real link, underlined on hover. A record row has a button covering the row with `aria-haspopup="dialog"`. Keep the selected row highlighted and any separate controls independently usable. Only a disclosure has a down chevron that turns, with native expansion semantics or `aria-expanded`. Never expand a row merely to reach a panel.

Use `SidePanel` with `usePanelAddress` from `web/src/components/side-panel.tsx`. A task is at most 512px wide, a record 768px. Both fill a phone. The fixed header has the title, previous and next for a sequence, and Close. Keep the open record in the address so a link or reload restores it. Moving between records replaces that history entry. A task starts in its first field. A record starts at its top, so that a phone does not open its keyboard. Back, Escape and Close return to the list with its filters, page, scroll position and focus on the last row viewed. Ask before discarding edits. A step inside a panel has a way back in that panel. Never stack panels.

#### Inventory and migration exceptions

Request details in My usage, entries of Change history, recent failures on System health and proxies in Settings use the shared panel. Pausing or resuming a session is one question in a centered dialog. The following inventory tracks the remaining surfaces during the page-by-page migration. An exception applies only to the named interaction.

| Area | Current behavior and reason for any exception |
| --- | --- |
| Models & limits | A model is a record with an address (`details`). An address that the list does not have says so. Requesting access opens in the row of the model: a choice of reasons and one button, not a step before a panel. |
| Keys & tools | New personal keys use a dialog. A tool or skill opens by address (`open`) on Client setup and Personal keys. Name the next action and distinguish server access from a personal token still needed for a tool. A typed reason or token is not lost without a question. |
| Inbox | Decision history (`?history=1`) is one list without an active record, so the panel has no previous or next button. A changed tool description asks for approval in a dialog. Approving access takes one click and can be taken back in the notice that follows; declining asks in a dialog with the note that the member reads. |
| Command line | Other ways to install (`?download=manual`) opens a task panel. The choice of processor stays local to the panel. |
| System health | A recent failure is a record; its request ID is its address (`request`). The open failure and its neighbors stay as they were while the list refreshes. The list holds the latest failures of 24 hours, so an address that it does not have says so and links to the request record. While it says so, the list keeps refreshing and the failure takes its place once the list has it. |
| Request records and task sessions | Records have addresses. Existing sheets keep the timeline and its nested steps together. |
| Providers and Models | Managed items have pages. Provider and model forms keep their task sheets for multi-step setup. Rename uses a dialog. Provider settings and group access still expand within the model while editing the same model revision. |
| Members | A member has a page. Invite, new group and new service account use task panels (`?panel=invite`, `create-group`, `new-service`). Manage opens one record panel at `?services=<id>` with usage, keys and groups. Issuing a service key here or on Personal keys uses a dialog that asks before discarding an uncopied key. Confirmations use dialogs. Change limit uses `?limit=<user>` on the list and `?panel=limit` on the member page. Manage groups (`?panel=groups`) saves each selection immediately. These last two tasks keep the member sheet for the visible summary and fixed form controls. Group limits and model selection keep their revision and draft checks in their own sheets. |
| Settings | A proxy is a task with an address (`proxy`): its settings, the checks and the providers that use it stand in one panel, and adding one uses the same panel. Deleting asks in a dialog. |
| Change history | A change is a record with an address (`change`). Previous and next stay within the page of the filtered list. The gateway has no read for one change, so an address that is not on that page says so. |

---

## 3. Standard Component Patterns

Status dots are read-only. Use a labelled switch for a setting that applies immediately. Announce its state and saving progress, and restore the previous state with an error if saving fails. The **Guardrails** section on Settings is the explicit exception: its switches are edited together as a draft and submitted with one **Save** that names what is no longer protected. Use a labelled checkbox for a choice that waits for Save. Explain the effects of actions that can block access and ask for confirmation first.

- **Calm in-place feedback (no global Toast):** Tollarch does not use a global Toast system. Keep busy states inline with stable button width (`aria-busy`, preserving label width or swapping in place) and rely on non-animated status labels and `aria-busy` under `prefers-reduced-motion: reduce`. Report inline success directly next to the mutated resource (for example, auto-resetting copy icons with an `sr-only` status message, or a brief status note in the row). Report recoverable errors inline next to the control or form, preserving the user's draft and showing the request ID and retry action.
- **409 conflict recovery:** When a write returns HTTP `409` (stale revision), stop further writes immediately, explain that the record was changed since it was opened (a 409 does not say by whom), preserve non-sensitive draft values so the user can compare before retrying, and never silently overwrite the newer state.

1. A **status indicator** uses a `6px` dot plus 2–3 words, with no pill background box. In a dense list, success alone may be a bare dot, with its word as hidden text; every other result keeps its words. Admin status words are `正常` / `注意` / `待处理` / `停用` (`Normal` / `Attention` / `Needs attention` / `Disabled`). A model, each of its providers and a provider account are `正常` / `部分失败` / `经常失败` / `异常` / `未测试` / `已停用` (`Working` / `Some failures` / `Failing often` / `Failing` / `Not tested` / `Disabled`), or `未知` / `Unknown` without a verdict from the gateway; an account can also be `冷却中` / `密钥失效` (`Cooldown` / `Credential error`). A route, an alert and a provider in the same state have the same word and color on every page: they come from `StateDot`, and `routeState` turns the state of a route into the state of a provider. Whether members are affected is said beside it in words, and only that is red. A number of failed requests beside a status names its period and opens exactly those requests (`web/src/pages/status/verdict.tsx`). Member status words are `可用` / `暂停` / `不可用` (`Available` / `Paused` / `Unavailable`) — never admin wording. Status always comes from backend fields (INV-14).
2. For **capability icon columns**, use one monochrome line-icon family from `lucide-react` (`16px` glyph, `1.5px` stroke, `24px` viewBox) in fixed column order (`tool_call`, `reasoning`, `image`, `audio`, `pdf`, `structured_output`, optional `web_search`). Draw supported capabilities at `70%` ink opacity with no background, pill or border. Leave an empty fixed-width slot for absent capabilities and a faint dotted outline for unknown ones. The member model list has no icons: each row says in words what the model reads and does and leaves out what is unknown, and the open details name each unknown capability. Every icon has `aria-label` and `title` in en/zh. Brand marks (`16px`) precede model and provider names on the same baseline.
3. The **provider picker** sits above the model table. Its top row shows the 6 most common presets as plain text toggles (`1.5px` ink outline when selected, no tinted fill), a provider search input, and a `More` disclosure grouping all API presets (`Model labs` / `Cloud platforms` / `Aggregators & compatible`) with `Custom compatible API` last. Key input supports pasting a `curl` command client-side to auto-fill URL, key, and model. Model selection is one continuous hairline list grouped by model family, with the release date and the right-aligned input / output price; the price opens its editor. A month-only date stays month-only, and a missing date or price says so. The recommended models are marked in the list and have one filter. The models of a group are chosen in the same kind of list (`web/src/pages/models/model-list.tsx`): the brand mark, the name, the ID with the context size or the type, and the price, with a box for each family that ticks only the models listed now. The family header counts the allowed models of the whole family, whatever the search or filter shows. A type the gateway does not send reads as unknown. A filter keeps its rows until it is chosen again, so a tick never removes one. All ticks are saved in one write; when the group was changed by someone else, the list shows the present state with the ticks on top. Each box is named by its row. The fixed bar below the list is the only place that names the picked models and holds the submit action. `Save and test` chains create → per-endpoint probe → enable on success, keeping disabled with inline error + request ID on failure.
4. For **asynchronous content**, provide a loading skeleton, an empty state with a next step and one action, a redacted error with request ID and retry, and a ready state. Reuse the components in `web/src/components/portal.tsx`.
5. Keep **forms** within the configuration budget. The default layer exposes at most three required fields and seven visible fields. For vendor accounts the required fields are provider, API key and models. Keep optional settings (`base_url`, `credential_env`, `proxy`, `weight`, `rate_card`, manual model ID) collapsed inside `<details>` with the standard rotating chevron.
6. The **usage meter** is a `6px` progress bar with a border-colored track and a primary fill that turns to the warning color from 80% and the destructive color from 100%. Used amount, limit, percentage and source stand beside it as text, and from 80% the state is also in words. Its accessible name has the amount, limit and period. Without a limit there is no bar. Compact cards may use the `2px` hairline. On Models & limits, lead with the amount left and reset time. Below 80%, keep the percentage in the accessible name only. A positive share below 1% reads “less than 1%”.
7. For **safe rendering**, display user and provider values as text through React. Never inject raw HTML. Allow only HTTP, HTTPS or same-origin paths for links and local artwork or validated PNG data URLs for icons. Reveal a new personal key once. Keep it in memory only and clear it on hide, navigation or `pagehide`. Use placeholders in configuration examples.
8. **Lists and charts:** Show a number only when it leads to an action, and show each figure once. On Overview, a number of requests that is a link opens a list with exactly as many entries: the gateway counts and lists with the same rule, and the link carries the period and every filter. A number that is zero, unknown or without such a list is plain text there. Use **Model timing** below on the provider and model pages. A provider that serves a model in several API formats is one row with one set of actions. API formats are not a setting; name one only when it fails or differs while another works. Several providers of a model are `首选` and `备用` (`First choice`, `Backup`), numbered from two backups on; ordering controls appear only then. List filters show counts and paginate after 50 rows. A list for picking several items is the exception: it scrolls as one list without pages, so a tick never moves a row and a pick is never on another page. Keep numeric columns right-aligned and actions in a row menu. Charts retain axes when empty, distinguish unknown values with hatching, and include a tabular alternative.
9. **Account icon picker:** The disclosure summary and panel header show the same live preview and active label. Three keyboard-accessible tabs separate Shapes, Brands and Upload. Shapes combines one of eight color swatches with one of eight geometric tiles and updates both immediately; Brands searches bundled supplier artwork; Upload converts a local image to a square PNG. A secondary reset action restores the supplier icon. Shape tiles inherit the active badge color tokens, and touch targets are at least `44px` below `640px`.
10. **Test and request failures:** Show a failed provider test in its row, unfolded: the HTTP status or the gateway's cause, the provider's message word for word with secrets removed, the time and duration, and a link to the request record. State only what was observed. When no cause was recorded, say so. Do not add advice, a guess or an explanation of the design. A change of settings can be tested without saving; the result says that nothing was saved.
11. **Prices:** A price stands with its source: `自定义` / `Custom`, `供应商报价 · 12 月 24 日` / `From the provider · December 24`, `公共目录 · 12 月 24 日` / `Public catalog · December 24` (the date of the catalog, a UTC day), `按 X 计价` / `Priced as X`. A factor of the account follows the source and never replaces it: `已按合同折扣系数 0.8 计算` / `contract multiplier 0.8 applied`. A missing price is `未计价` / `Unpriced` in the warning color, followed by the consequence that the gateway reports; a consequence that the console does not know is left out. A price that Tollarch could use but nobody has accepted is an offer with its unit, its source and its own outline button, directly below the warning and never a value in the price line. Before a price is removed, name the one that applies then. A price that depends on the hour is the peak price; the line under the title names the peak hours and the discount, as the gateway reports them.

---

### Model activity

The administrator opens one recorded model name. Start with seven days and
keep the chosen period in the address. Link measurements, failure causes,
members and recent requests to records with the same exact model and time
bounds. Show the median settled cost for this model alone. In the provider
view, count the calls to that account once per request and label records as
the complete requests. While the first choice has problems, show the providers
with problems first, the worst on top, and keep the routing order visible.

The gateway sorts every request into one count, by the rule for the health of
the providers. The success rate is about the requests that a provider answered
or failed. Requests that the client canceled, that never reached a provider,
that the provider refused for what they contain, or that still run have a number
each and count on neither side. A request that a crash interrupted failed with
an unknown outcome. Each of these numbers opens exactly its requests, and the
line and the chart above that list count by the same rule. How often a backup took over is text without a link, because one
request can switch twice.

The model list and the page count the same requests over 30 days. A bar of the
chart is a day of the selected zone; the first one starts with the period and
can be shorter. On a phone the bars scroll from the latest one on, and the dates
below them scroll along. The share of cached input names the number of requests that
reported it and is left out below five. A name that is no longer in the list
says so only when requests are recorded under it.

### Model timing

Show median total time (`总耗时`) over successful calls with a recorded duration, excluding administrator tests. The model list shows just this time with first token and output speed on hover, focus or tap. The provider table stacks on narrow screens.

| Gateway observation | First token and output speed |
| --- | --- |
| No requests | `—` |
| No successful requests | `没有成功的请求` / `No successful requests` |
| Successful requests, all non-streaming | `无流式请求` / `No streaming requests` |
| Streaming with no output usage report | `供应商未报告用量` / `Usage not reported` |
| Unknown stream mode or unusable timing | `未记录速度` / `Speed unavailable` |
| 1–19 paired streaming samples | `样本 7/20` / `7 of 20 samples` |
| At least 20 paired streaming samples | Show streaming medians only |

Below 20 paired samples, output speed alone can use the median of at least 20 non-streaming averages (reported output divided by total time). Always label it `约 138 Token/秒 · 含等待` / `About 138 tokens/s · includes waiting`. Never rank this estimate against streaming speeds.

## 4. Glossary

Use one term for one thing in interface copy and in documents. When a word in the last column appears in copy, replace it.

| English | Chinese | Avoid |
| --- | --- | --- |
| provider | 供应商 | 渠道, 上游, 连接 |
| provider of a model (one account and one provider model, in all its API formats) | 供应商 | — |
| route (never on the Models page) | 线路 | 部署 |
| model | 模型 | — |
| fixed model name | 固定模型名 | 槽位, 模型槽位, slot |
| limit | 额度 (the amount granted), 上限 (the cap) | 预算池 |
| limit per member (what a group gives each of its members) | 每人上限 | 组默认上限, 成员默认上限, group default, member default |
| default for everyone | 全员默认上限 | — |
| shared group limit | 组共用额度 ("全组成员和服务账号合计", "all members and service accounts together" only to explain it) | 全组合计, 预算池, 部门预算池, 共享池, whole group, budget pool, shared pool |
| billing group (the one group that a caller's spend is booked to) | 计费分组 | 部门, department |
| switch to a backup | 切换到备用 | 切备 |
| all providers healthy | 所有供应商正常 | 正常承接 |
| no problems | 没有异常 | 调度告警 |
| cache hit / cache creation (of a price) | 缓存命中 / 缓存创建 | — |
| public catalog (as the source of a price) | 公共目录 | — |
| unpriced | 未计价 | 待核对, 费用待核对, 未定价, 价格未知, price unknown |
| not settled yet | 待确认 | 待核对 |
| cost unknown (either of the two above) | 费用未知 | 待核对 |
| not billed (nothing can have been charged) | 未计费 | — |
| first choice | 首选 | 同协议就绪线路中优先级最高 |
| administrator | 管理员 | 支持团队, 团队负责人, support team, team owner |
| key | 密钥 | 秘钥; 凭证 for a member's key |
| setup code | 接入码 | — |
| origin (why a request was made: by a client, as a trial or as an administrator test) | 来源 | — |
| trial in the console | 控制台试用 | — |
| administrator test | 管理员测试 | — |
| request record | 请求记录 | 请求审计, request audit |
| change history (configuration changes) | 操作审计 | — |
| guardrails | 安全护栏 | — |
| request ID | 请求 ID | 请求编号 |
