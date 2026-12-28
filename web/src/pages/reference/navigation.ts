import { useEffect } from "react"
import { leavePage } from "@/lib/use-page-leave"
import { clients, required, type SetupClient } from "./clients"
import type { Protocol } from "./examples"

// Edits belong to the current history entry. Only a tab change adds an entry,
// so Back restores the model and API format shown before leaving that tab.
export function useSetupChoice(model: string | undefined, protocol: Protocol | undefined, client?: SetupClient) {
  useEffect(() => {
    if (!window.history?.replaceState || !protocol) return
    const url = new URL(window.location.href)
    if (model) url.searchParams.set("model", model)
    else url.searchParams.delete("model")
    url.searchParams.set("protocol", protocol)
    if (client) url.searchParams.set("client", client)
    if (url.href !== window.location.href) window.history.replaceState(window.history.state, "", url)
  }, [model, protocol, client])
}

export function switchSetupTab(tab: string) {
  const query = new URLSearchParams(window.location.search)
  if (query.get("client") === "curl") query.delete("client")
  query.delete("open") // the panel of the tab that is left
  if (tab === "wizard") {
    query.delete("tab")
    const matching = clients.filter(id => required[id] === query.get("protocol"))
    if (matching.length && !matching.some(id => id === query.get("client"))) query.set("client", matching[0])
  } else {
    query.set("tab", tab)
  }
  const to = "/connect/tools" + (query.size ? "?" + query : "")
  leavePage(to, () => {
    window.history.pushState(null, "", to)
    window.dispatchEvent(new Event("popstate"))
  })
}
