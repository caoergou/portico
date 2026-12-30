import * as React from "react"

// A control responds immediately, including when mounted without the shell.
// Once the address changes (also on Back), forget the previous local edit.
export function useAddressValue<T extends string>(current: T) {
  const [seen, setSeen] = React.useState(current)
  const [value, setValue] = React.useState(current)
  if (seen !== current) {
    setSeen(current)
    setValue(current)
  }
  return [value, setValue] as const
}

// Page numbers in shared links start at one. The first page needs no parameter.
export function pageIndex(params: URLSearchParams) {
  const raw = params.get("page") ?? ""
  const n = Number(raw)
  return /^\d+$/.test(raw) && n > 1 && Number.isSafeInteger((n - 1) * 50) ? n - 1 : 0
}
export const pageValue = (index: number) => index > 0 ? String(index + 1) : ""

// A whole key pasted into a search box stays in the page. An address is kept
// in the browser's history and sent with a reload. The start of a key is fine.
const holdsKey = (text: string | null) => /(tla_|ptc_|sk-)[\w-]{20,}/.test(text ?? "")

export function useListQuery(path: "/connect" | "/changes" | "/traces",
  address = typeof window === "undefined" ? "" : window.location.search.slice(1)) {
  const [search, setSearch] = useAddressValue(address)
  const params = new URLSearchParams(search)
  function write(patch: Record<string, string>, pushState?: object) {
    const next = new URLSearchParams(search)
    for (const [key, value] of Object.entries(patch)) {
      if (value) next.set(key, value)
      else next.delete(key)
    }
    const text = next.toString()
    if (text === search) return
    setSearch(text)
    if (holdsKey(next.get("q"))) next.delete("q")
    const shown = next.toString()
    const dest = path + (shown ? "?" + shown : "")
    if (pushState) window.history?.pushState?.(pushState, "", dest)
    else window.history?.replaceState?.(window.history.state ?? null, "", dest)
    window.dispatchEvent(new Event("popstate"))
  }
  return { search, params, page: pageIndex(params), write }
}
