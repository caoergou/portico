import * as React from "react"
import { Building2, Download } from "lucide-react"
import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { Confirm } from "./models/removal-warning"

const key = "tollarch.demo.reader.v1"
export const previewPlugin = { id: "demo.studio", kind: "provider", subtype: "subscription" } as const
type State = "available" | "enabled" | "disabled" | "linked" | "paused"

export function readPreview() {
  try {
    const value = sessionStorage.getItem(key)
    if (value === "enabled" || value === "disabled" || value === "linked" || value === "paused") return value
  } catch { /* Show an explanation if installation is attempted. */ }
  return "available"
}

// Deliberately separate from signed packages, real installations and report
// bindings. Only the simulated state, never an account or report, crosses pages.
export function usePreview(demo: boolean) {
  const [state, set] = React.useState<State>("available")
  const [failed, fail] = React.useState(false)
  React.useEffect(() => {
    if (!demo) return
    const restore = () => set(readPreview())
    restore()
    window.addEventListener("pageshow", restore)
    return () => window.removeEventListener("pageshow", restore)
  }, [demo])
  function change(next: State) {
    if (!demo) return false
    try {
      if (next === "available") sessionStorage.removeItem(key)
      else sessionStorage.setItem(key, next)
      set(next)
      fail(false)
      return true
    } catch { fail(true); return false }
  }
  return { state, change, failed, linked: state === "linked" || state === "paused", active: state === "enabled" || state === "linked" }
}

export function PreviewRow({ preview }: { preview: ReturnType<typeof usePreview> }) {
  const { t } = useI18n()
  const { state, active, linked, failed, change } = preview
  const [action, setAction] = React.useState<"install" | "disable" | "remove">()
  const [ack, setAck] = React.useState(false)
  const installed = state !== "available"
  const review = t(installed ? "plugins.enable" : "plugins.review")
  const cancel = () => { setAction(undefined); setAck(false) }
  return <div className="flex gap-3 py-4">
    <Building2 aria-hidden className="mt-1 size-5 shrink-0 text-muted-foreground" />
    <div className="min-w-0 flex-1 space-y-2">
      <div className="flex flex-wrap items-center gap-2">
        <Heading level={2}>{t("plugins.sampleName")}</Heading>
        <span className="text-muted-foreground" role="status">{t(!installed ? "plugins.available" : active ? "plugins.on" : "plugins.off")}</span>
      </div>
      <div className="flex flex-wrap items-center gap-2 text-muted-foreground">
        {t("plugins.provider")} · {t("plugins.subscription")}
        <span className="rounded-md bg-muted px-2 py-0.5 text-xs text-foreground">{t("vendors.plugRead")}</span>
      </div>
      {!action ? <div className="flex flex-wrap gap-2">
        {!active && <Button onClick={() => setAction("install")}><Download aria-hidden />{review}</Button>}
        {(active || linked) && <Button asChild variant={active ? "default" : "outline"}>
          <a href="/vendors?subscriptions=usage&reports=demo.studio" onClick={e => {
            if (!linked && !change("linked")) e.preventDefault()
          }}>{t(linked ? "plugins.manage" : "plugins.sampleUse")}</a>
        </Button>}
        {active && <Button variant="outline" onClick={() => setAction("disable")}>{t("plugins.disable")}</Button>}
        {installed && !linked && <Button variant="outline" onClick={() => setAction("remove")}>{t("vendors.plugRemove")}</Button>}
      </div> : action === "install" ? <div className="space-y-2 border-t pt-3">
        <Heading level={3}>{t("plugins.access")}</Heading>
        <p>{t("plugins.sampleAccess")}</p>
        <label className="flex min-h-11 items-center gap-2">
          <input type="checkbox" className="size-4 shrink-0 accent-primary" checked={ack} onChange={e => setAck(e.target.checked)} />
          {t("plugins.sampleAck")}
        </label>
        <div className="flex flex-wrap gap-2">
          <Button disabled={!ack} onClick={() => { change(linked ? "linked" : "enabled"); cancel() }}>{t(installed ? "plugins.enable" : "plugins.sampleInstall")}</Button>
          <Button variant="outline" onClick={cancel}>{t("plugins.back")}</Button>
        </div>
      </div> : <Confirm autoFocus busy={false} cancel={cancel} label={t(action === "remove" ? "vendors.plugRemove" : "plugins.disable")}
        run={() => { change(action === "remove" ? "available" : linked ? "paused" : "disabled"); cancel() }}>
        {t(action === "remove" ? "vendors.plugRemoveAsk" : "plugins.samplePause")}
      </Confirm>}
      {linked && <p className="text-muted-foreground">{t("plugins.linked", 1)}</p>}
      {failed && <p role="alert">{t("plugins.storage")}</p>}
    </div>
  </div>
}
