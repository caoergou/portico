import * as React from "react"

import { PortalErrorView } from "@/components/portal"
import { useI18n } from "@/i18n"
import { PENDING_CHANGED } from "../overview/overview-data"
import { keepInboxReturn } from "@/lib/inbox-return"
import { PortalError } from "@/lib/portal"

export type ModelTab = "catalog" | "aliases"
const NON_DEFAULT_TABS = new Set(["aliases"])

export function parseModelTab(search: string): ModelTab {
  const tab = new URLSearchParams(search).get("tab")
  return tab === "aliases" ? tab : "catalog"
}

export function modelPath(key: string) {
  return "/models/" + encodeURIComponent(key)
}

export function navigate(query: Record<string, string>, replace = false) {
  const params = new URLSearchParams()
  const currentTab = typeof window !== "undefined" ? new URLSearchParams(window.location.search).get("tab") : null
  const tab = "tab" in query ? query.tab : currentTab
  if (tab && NON_DEFAULT_TABS.has(tab)) params.set("tab", tab)
  const pathname = typeof window !== "undefined" ? window.location.pathname : "/models"
  // 从列表点开模型详情且无线路级参数时，使用干净全页路径 /models/:id。
  const modelKey = query.model
  const onlyModelDetail = !!modelKey && !query.order && !query.channel && !query.add && !query.groups
  for (const [key, value] of Object.entries(query)) {
    if (key === "tab" || !value) continue
    if (onlyModelDetail && key === "model") continue
    params.set(key, value)
  }
  let targetPath = "/models"
  if (onlyModelDetail) {
    targetPath = modelPath(modelKey)
  } else if (modelKey && pathname.startsWith("/models/")) {
    targetPath = modelPath(modelKey)
    params.delete("model")
  }
  const suffix = params.toString()
  window.history[replace ? "replaceState" : "pushState"](null, "", keepInboxReturn(targetPath + (suffix ? "?" + suffix : "")))
  window.dispatchEvent(new PopStateEvent("popstate"))
}

type Options = {
  /** Takes a refusal that the form explains itself: nothing is read again and nothing is shown here. */
  refused?: (error: unknown) => boolean
  reloadPolicy?: () => void
  partial?: boolean
  next?: Record<string, string>
}
type Result = { localReview?: boolean; url: string; error?: unknown; partial?: boolean }

export function useChanges(refresh: () => void) {
  const { t } = useI18n()
  const [busy, setBusy] = React.useState(false)
  const [result, setResult] = React.useState<Result>()
  const alive = React.useRef(false)
  React.useEffect(() => {
    alive.current = true
    const clear = () => setResult(undefined)
    window.addEventListener("popstate", clear)
    return () => {
      alive.current = false
      window.removeEventListener("popstate", clear)
    }
  }, [])
  async function save(task: () => Promise<unknown>, { partial, next, reloadPolicy, refused }: Options = {}) {
    if (busy) return
    const url = window.location.href
    setBusy(true)
    setResult(undefined)
    try {
      await task()
      window.dispatchEvent(new Event(PENDING_CHANGED))
      if (!alive.current) return
      refresh()
      if (window.location.href !== url) return
      if (next) navigate(next, true)
      setResult({ url: window.location.href })
    } catch (error) {
      if (!alive.current || refused?.(error)) return
      if (partial) window.dispatchEvent(new Event(PENDING_CHANGED))
      if (partial || (error instanceof PortalError && error.status === 409)) {
        if (reloadPolicy && window.location.href === url) reloadPolicy()
        else refresh()
      }
      if (window.location.href === url) setResult({ url, error, partial, localReview: !!reloadPolicy })
    } finally {
      if (alive.current) setBusy(false)
    }
  }
  function review() {
    setResult(undefined)
    refresh()
  }
  const receipt = typeof window !== "undefined" && result?.url === window.location.href ? result : undefined
  const message = busy ? t("models.saving") : receipt && !receipt.error ? t("models.saved") : null
  const feedback = receipt?.error ? (
    <div className="border-b px-4">
      <PortalErrorView error={receipt.error} retry={receipt.localReview ? undefined : review} />
      {receipt.partial && <p className="pb-3 text-warning">{t("models.partial")}</p>}
    </div>
  ) : message ? <p role="status" className="border-b px-4 py-2">{message}</p> : null
  return { busy, save, feedback }
}

export type Changes = ReturnType<typeof useChanges>
