import { safeReturn } from "./session"
import { portalJSON } from "./portal"
import { addDays, dayBounds, utcToday } from "./time"

// Only transfer selections, never arbitrary redirects, account links or filters
// from the administrator's view that a member cannot use.
export async function demoTarget(raw: string, admin: boolean, zone: string) {
  const path = safeReturn(raw)
  const [page, search] = path.split("?")
  if (path !== raw || (page !== "/usage" && page !== "/traces")) {
    if (!admin) return "/"
    const today = utcToday(new Date())
    return "/overview?" + new URLSearchParams({ from: addDays(today, -29), to: today })
  }
  const src = new URLSearchParams(search)
  const dest = new URLSearchParams()
  const id = src.get(page === "/usage" ? "record" : "id")
  if (id) dest.set(admin ? "id" : "record", id)
  if (src.get("view") === "sessions") dest.set("view", "sessions")
  const { ranges, rangeDayBounds } = await import("@/pages/usage/data")
  const now = new Date()
  const range = src.get("range")
  if (admin && page === "/usage") {
    const preset = ranges.find(r => r === range) ?? "week"
    dest.set("range", preset === "week" ? "7d" : preset === "days30" ? "custom" : preset)
    for (const [k, v] of Object.entries(dayBounds(rangeDayBounds(preset, now, zone), zone))) dest.set(k, v)
  } else if (!admin && page === "/traces") {
    const preset = ranges.find(r => {
      const bounds = dayBounds(rangeDayBounds(r, now, zone), zone)
      return src.get("from") === bounds.from && src.get("to") === bounds.to
    })
    dest.set("range", preset ?? (range === "month" || range === "today" ? range : "week"))
  } else return path
  return (admin ? "/traces?" : "/usage?") + dest
}

export async function chooseRole(admin: boolean, next: string, zone: string) {
  let target = await demoTarget(next, admin, zone)
  await portalJSON("/auth/login?user=" + (admin ? "alice" : "bob"), { method: "POST", body: {} })
  const q = new URLSearchParams(target.split("?")[1])
  const id = q.get("record")
  if (!admin && id) {
    const data = await portalJSON<{ recent: { request_id: string }[] }>("/portal/api/usage?" + new URLSearchParams({ request_id: id }))
    if (!data.recent.some(row => row.request_id === id)) target = "/"
  }
  // A task lives in history.state, and its page can change with the role.
  // Resolve it against the new role's list before reopening its drawer.
  const view = history.state?.sessionView
  if (q.get("view") === "sessions" && view?.selection) {
    const { sessionPath, size } = await import("@/pages/sessions/data")
    const { ranges, rangeDayBounds } = await import("@/pages/usage/data")
    const range = ranges.find(r => r === q.get("range")) ?? "week"
    const filter = admin ? view.filter : { ...view.filter, ...rangeDayBounds(range, new Date(), zone) }
    for (let page = 0; ; page++) {
      const path = sessionPath(admin ? "admin" : "portal", filter, page, zone)
      if (!path) break
      const data = await portalJSON<{ sessions: { id: string }[]; total: number }>(path)
      if (data.sessions.some(row => row.id === view.selection.id)) {
        history.replaceState({ sessionList: true }, "", target)
        history.pushState({ demoTask: true, sessionView: { ...view, page, filter } }, "", target)
        location.reload()
        return
      }
      if (!data.sessions.length || (page + 1) * size >= data.total) break
    }
    target = "/"
  }
  location.replace(target)
}
