import { pageAt } from "./routes"
import { safeReturn } from "./session"

export const INBOX_PATH = "/inbox"
const FROM_PARAM = "from"

/** Attach `from=/inbox` to an internal path so the target page can show a return link. */
export function withInboxReturn(to: string): string {
  const safe = safeReturn(to)
  if (safe === "/" && to !== "/") return to
  const url = new URL(safe, "https://portal.invalid")
  url.searchParams.set(FROM_PARAM, INBOX_PATH)
  return url.pathname + url.search
}

/** Return the validated in-app Inbox return path from a query string, or null. */
export function inboxReturnFrom(search: string): string | null {
  const raw = new URLSearchParams(search.replace(/^\?/, "")).get(FROM_PARAM)
  if (!raw || raw.startsWith("//") || raw.includes("\\") || raw.includes("#")) return null
  const safe = safeReturn(raw)
  if (safe === "/" || safe !== raw) return null
  const [path, query = ""] = safe.split("?")
  return pageAt({ pathname: path, search: query ? `?${query}` : "" }) === "inbox" ? safe : null
}

/** The path for a step on the way: the link back stays while the reader has one. */
export const keepInboxReturn = (to: string, search = typeof window === "undefined" ? "" : window.location.search) => inboxReturnFrom(search) ? withInboxReturn(to) : to

/** An address to remember for later, when the reader no longer comes from the inbox. */
export function withoutInboxReturn(path: string): string {
  const [pathname, query = ""] = path.split("?")
  const kept = query.split("&").filter((part) => part && !part.startsWith(FROM_PARAM + "=")).join("&")
  return pathname + (kept ? "?" + kept : "")
}
