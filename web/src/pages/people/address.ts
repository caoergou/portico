import * as React from "react"

import { pageIndex, pageValue } from "@/lib/list-query"

// The list of members keeps what it shows in the address, so that Back, a reload
// and a shared link bring back the same list.
export type ListView = { q: string; group: string; show: string; page: number }

export function readView(search: string): ListView {
  const params = new URLSearchParams(search)
  return { q: params.get("q") ?? "", group: params.get("group") ?? "", show: params.get("show") ?? "all", page: pageIndex(params) }
}

export function listPath({ q, group, show, page }: Partial<ListView>) {
  const params = new URLSearchParams()
  if (q) params.set("q", q)
  if (group) params.set("group", group)
  if (show && show !== "all") params.set("show", show)
  if (page) params.set("page", pageValue(page))
  const query = params.toString()
  return "/people" + (query ? "?" + query : "")
}

/** Opens an address of the console. The shell and useAddress() follow it. */
export function openPath(path: string, replace = false) {
  if (!window.history?.pushState || path === window.location.pathname + window.location.search) return
  window.history[replace ? "replaceState" : "pushState"](null, "", path)
  window.dispatchEvent(new PopStateEvent("popstate"))
}

const subscribe = (listener: () => void) => {
  window.addEventListener("popstate", listener)
  return () => window.removeEventListener("popstate", listener)
}
const read = () => typeof window === "undefined" ? "/people" : (window.location.pathname ?? "/people") + (window.location.search ?? "")

export function useAddress() {
  const address = React.useSyncExternalStore(subscribe, read, read)
  const at = address.indexOf("?")
  return at < 0 ? { pathname: address, search: "" } : { pathname: address.slice(0, at), search: address.slice(at) }
}

/** The member whose page an address names, or null for the list. */
export function memberIn(pathname: string): string | null {
  const id = pathname.startsWith("/people/") ? pathname.slice("/people/".length).replace(/\/+$/, "") : ""
  if (!id) return null
  try { return decodeURIComponent(id) } catch { return id }
}

/** Where the list was left: its address, how far it was scrolled and which member was opened. */
export const leftList = { path: "/people", scroll: 0, member: "" }
