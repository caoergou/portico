import {
  ActivityIcon,
  BookOpenIcon,
  Building2Icon,
  CpuIcon,
  HeartPulseIcon,
  HistoryIcon,
  InboxIcon,
  KeyRoundIcon,
  LayoutDashboardIcon,
  PlugIcon,
  PuzzleIcon,
  ScrollTextIcon,
  SettingsIcon,
  SquareTerminalIcon,
  UserRoundIcon,
  UsersIcon,
  LayersIcon,
  type LucideIcon,
} from "lucide-react"

// Portal pages and their canonical paths. Keep the order of each sidebar section causal:
// Operations: Overview -> Inbox -> System health -> Request records.
// Governance: Vendors -> Models -> Members -> Plugins -> Settings -> Change history.
// Personal: Models & quota -> Personal keys -> Client setup -> Command line -> My usage.
// The own account opens from the account menu below the sidebar.
export type PageId =
  | "connect"
  | "member-tools"
  | "member-connect"
  | "cli"
  | "usage"
  | "member-api"
  | "account"
  | "home"
  | "inbox"
  | "vendors"
  | "models"
  | "people"
  | "status"
  | "traces"
  | "plugins"
  | "settings"
  | "changes"

export type PageDef = { id: PageId; path: string; admin: boolean; nav: boolean; icon: LucideIcon }

export const PAGES: readonly PageDef[] = [
  { id: "connect", path: "/connect", admin: false, nav: true, icon: LayersIcon },
  { id: "member-tools", path: "/keys", admin: false, nav: true, icon: KeyRoundIcon },
  { id: "member-connect", path: "/connect/tools", admin: false, nav: true, icon: PlugIcon },
  { id: "cli", path: "/cli", admin: false, nav: true, icon: SquareTerminalIcon },
  { id: "usage", path: "/usage", admin: false, nav: true, icon: ActivityIcon },
  { id: "member-api", path: "/api-reference", admin: false, nav: false, icon: BookOpenIcon },
  { id: "account", path: "/account", admin: false, nav: false, icon: UserRoundIcon },
  { id: "home", path: "/overview", admin: true, nav: true, icon: LayoutDashboardIcon },
  { id: "inbox", path: "/inbox", admin: true, nav: true, icon: InboxIcon },
  { id: "vendors", path: "/vendors", admin: true, nav: true, icon: Building2Icon },
  { id: "models", path: "/models", admin: true, nav: true, icon: CpuIcon },
  { id: "people", path: "/people", admin: true, nav: true, icon: UsersIcon },
  { id: "status", path: "/status", admin: true, nav: true, icon: HeartPulseIcon },
  { id: "traces", path: "/traces", admin: true, nav: true, icon: ScrollTextIcon },
  { id: "plugins", path: "/plugins", admin: true, nav: true, icon: PuzzleIcon },
  { id: "settings", path: "/settings", admin: true, nav: true, icon: SettingsIcon },
  { id: "changes", path: "/changes", admin: true, nav: true, icon: HistoryIcon },
]

// The page a "tollarch login" link opens. It has no sidebar and is not a destination.
export const CLI_LOGIN_PATH = "/cli/login"
export const cliCodePattern = /^[2-9A-Z]{4}-[2-9A-Z]{4}$/

export function isCliLogin(pathname: string): boolean {
  return pathname.replace(/\/+$/, "") === CLI_LOGIN_PATH
}

const byId = new Map(PAGES.map((p) => [p.id, p]))
const byPath = new Map(PAGES.map((p) => [p.path, p]))

export type NavSectionKey = "ops" | "governance" | "personal"
export type NavSection = { key: NavSectionKey; pages: PageDef[] }

const OPS_IDS: readonly PageId[] = ["home", "inbox", "status", "traces"]
const GOVERNANCE_IDS: readonly PageId[] = ["vendors", "models", "people", "plugins", "settings", "changes"]

// The download list controls discovery. Bookmarks and CLI login still work without a download.
export function visibleInNav(page: PageDef, cliAvailable: boolean) {
  return page.nav && (page.id !== "cli" || cliAvailable)
}

// Members see their own pages. Administrators start with the work on the gateway, and their own pages come last.
export function navSections(admin: boolean, cliAvailable = true): NavSection[] {
  const personal: NavSection = { key: "personal", pages: PAGES.filter((p) => !p.admin && visibleInNav(p, cliAvailable)) }
  if (!admin) return [personal]
  const pick = (ids: readonly PageId[]) => ids.map((id) => byId.get(id)!).filter(Boolean)
  return [
    { key: "ops", pages: pick(OPS_IDS) },
    { key: "governance", pages: pick(GOVERNANCE_IDS) },
    personal,
  ]
}

// A separately bookmarked tab keeps the title and sidebar link of its parent.
export function sidebarPage(page: PageDef): PageDef {
  return page.id === "member-api" ? byId.get("member-connect")! : page
}

export function defaultPage(admin: boolean): PageDef {
  return byId.get(admin ? "home" : "connect")!
}

export function canOpen(page: PageDef, admin: boolean): boolean {
  return admin || !page.admin
}

export function pageForPath(pathname: string): PageDef | null {
  const clean = pathname.replace(/\/+$/, "") || "/"
  const exact = byPath.get(clean)
  if (exact) return exact
  // 支持 /vendors/new、/vendors/:id、/models/:id 与 /people/:id 独立全页子路径。
  if (clean.startsWith("/vendors/")) return byId.get("vendors")!
  if (clean.startsWith("/models/")) return byId.get("models")!
  if (clean.startsWith("/people/")) return byId.get("people")!
  return null
}

// Retired addresses and the pages that replaced them. The portal contract checks each one.
const RETIRED_SETTINGS_TABS = new Map<string, string>([["plugins", "/plugins"], ["audit", "/changes"]])

/** The page of one member. */
export const memberPath = (user: string) => "/people/" + encodeURIComponent(user)

// Supplier bookmarks for a particular model now open its route editor.
export function canonicalPath(pathname: string, search: string) {
  const clean = pathname.replace(/\/+$/, "") || "/"
  const page = pageForPath(pathname)?.id
  const tab = page === "settings" ? RETIRED_SETTINGS_TABS.get(new URLSearchParams(search).get("tab") ?? "") : undefined
  if (tab) return tab
  // An old link to a member opened a panel over the list.
  const params = new URLSearchParams(search)
  if (clean === "/people" && params.has("pending")) return "/inbox"
  const member = clean === "/people" && params.get("member")
  if (member) return memberPath(member)
  return page === "vendors" && params.has("model")
    ? pathFor("models", search) : pathname + search
}

/** The page that an address opens in the end, also a retired one or one with a slash behind it. */
export const pageAt = ({ pathname, search }: { pathname: string; search: string }) =>
  pageForPath(canonicalPath(pathname, search).split("?")[0])?.id

export type ShellLocation = { page: PageId; search: string }

// Preserve bookmarked page aliases. The portal contract checks each destination.
const ALIASES = new Map<string, PageId>(Object.entries({
  catalog: "connect",
  channels: "vendors",
  review: "home",
  overview: "home",
  requests: "home",
  inbox: "inbox",
  access: "people",
  audit: "traces",
  proxies: "settings",
}) as [string, PageId][])

// Turns a classic hash ("#traces?user=bob", "#connect-mcp-docs") into a shell
// page and query. Returns null for an empty or unknown hash.
export function hashToLocation(hash: string): ShellLocation | null {
  const raw = hash.replace(/^#/, "")
  if (!raw) return null
  const q = raw.indexOf("?")
  const base = q < 0 ? raw : raw.slice(0, q)
  const query = q < 0 ? "" : raw.slice(q + 1)
  if (base.startsWith("connect-") && base.length > "connect-".length) {
    return { page: "connect", search: "?" + new URLSearchParams({ open: base.slice("connect-".length) }) }
  }
  if (base.startsWith("catalog")) return { page: "connect", search: "" }
  if (base === "channels" && new URLSearchParams(query).has("proxies")) return { page: "settings", search: "" }
  if ((base === "channels" || base === "vendors") && new URLSearchParams(query).has("model")) return { page: "models", search: "?" + query }
  if (base === "channels" && new URLSearchParams(query).has("connection")) return { page: "vendors", search: "?" + query }
  if (base === "people" && new URLSearchParams(query).has("pending")) return { page: "inbox", search: "" }
  const alias = ALIASES.get(base)
  if (alias) return { page: alias, search: "" }
  if (!byId.has(base as PageId)) return null
  return { page: base as PageId, search: query ? "?" + query : "" }
}

// Encode the page and its search parameters for the page component.
export function locationToHash(page: PageId, search: string): string {
  const params = new URLSearchParams(search)
  const open = params.get("open")
  if (page === "connect" && open) return "#connect-" + open
  const query = search.replace(/^\?/, "")
  return "#" + page + (query ? "?" + query : "")
}

export function pathFor(page: PageId, search = ""): string {
  return byId.get(page)!.path + search
}
