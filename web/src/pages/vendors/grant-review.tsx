import * as React from "react"
import { Heading } from "@/components/heading"
import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { confirmGrants, reviewGrants, type Grant } from "./grants"

export function GrantReview({ items, change, first }: { items: Grant[]; change: (items: Grant[]) => void; first?: boolean }) {
  const { t } = useI18n()
  const groupList = (groups?: string[]) => groups?.map(name => name === "selfhost" ? t("people.defaultGroup") : name).join(", ") || "—"
  const [manualBusy, setManualBusy] = React.useState(false)
  const [preloaded, setPreloaded] = React.useState(false)
  const request = React.useRef<AbortController | undefined>(undefined)
  React.useEffect(() => () => request.current?.abort(), [])
  const pending = items.filter(row => row.status === "pending")
  const ready = items.filter(row => row.status === "ready")
  const confirm = ready.length > 0
  const autoLoading = !preloaded && pending.length > 0 && !confirm && pending.every(p => !p.error)
  const busy = manualBusy || autoLoading

  React.useEffect(() => {
    if (!autoLoading) return
    const controller = new AbortController()
    request.current = controller
    void reviewGrants(items, controller.signal).then(next => {
      if (!controller.signal.aborted) {
        setPreloaded(true)
        change(next)
      }
    })
    return () => controller.abort()
  }, [autoLoading, items, change])

  const heading = React.useRef<HTMLHeadingElement>(null)
  const reviewing = pending.length > 0 || confirm
  // Focus the scope, never the button that changes access.
  React.useEffect(() => {
    if (first && reviewing && !busy) heading.current?.focus()
  }, [first, reviewing, busy])

  if (!reviewing) return null

  async function run() {
    if (busy) return
    const controller = new AbortController()
    request.current = controller
    setManualBusy(true)
    const next = await (confirm ? confirmGrants : reviewGrants)(items, controller.signal)
    if (!controller.signal.aborted) {
      change(next)
      setManualBusy(false)
    }
  }
  const grantLabel = first
    ? t(ready.length === 1 ? "vendors.grantOne" : "vendors.grantMany", ready.length)
    : t("vendors.confirmGroups", ready.length)
  return <div className="space-y-2 border-t py-3">
    {first && <Heading level={4} ref={heading} tabIndex={-1} data-testid="vendor-access-review">
      {t("vendors.reviewAccess")}
    </Heading>}
    <p className={first ? "text-sm" : "text-xs text-muted-foreground"}>{t("vendors.confirmHint")}</p>
    {ready.map(({ model, policy, add }) => <div className="space-y-1 text-xs" key={model}>
      <code>{model}</code>
      <p>{t("vendors.currentGroups", groupList(policy?.groups))}</p>
      <p>{t("vendors.inherited", groupList(policy?.inherited_groups))}</p>
      <p className="font-medium">{t("vendors.addGroups", groupList(add))}</p>
    </div>)}
    {pending.filter(item => !!item.error).map(item => <div key={item.model}>
      <code>{item.model}</code>
      <PortalErrorView error={item.error} />
    </div>)}
    <Button type="button" variant={first ? "default" : "outline"} disabled={busy} onClick={run}
      data-testid={confirm ? "vendor-confirm-groups" : "vendor-retry-groups"}>
      {busy ? t("shell.loading") : confirm ? grantLabel : t("vendors.reviewGroups", pending.length)}
    </Button>
  </div>
}
