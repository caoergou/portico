import * as React from "react"
import { PauseIcon, PlayIcon } from "lucide-react"
import { Heading } from "@/components/heading"
import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { useI18n } from "@/i18n"
import { portalJSON, PortalError, usePortal } from "@/lib/portal"
import { useRefresh } from "@/lib/use-refresh"
import { subscriptionAccountLabel } from "./approval-status"
import type { Account } from "./contract"
import { controlChange, controlsFor, validControls, type Control, type Controls } from "./subscription-controls"

const path = "/admin/api/subscription-controls"

export function useSubscriptionControls(enabled: boolean, ids: string[], turn: number) {
  const result = usePortal<Controls>(enabled ? path : null, 0, validControls)
  useRefresh(turn, result.reload)
  return { ...result, ...controlsFor(result.data, ids) }
}

type Props = { snapshot: Controls; accounts: Account[]; refresh: () => void }
type SwitchProps = Props & { row: Control }

function labels(ids: string[], accounts: Account[]) {
  return ids.map(id => {
    const entry = accounts.find(a => a.id === id)
    return entry ? subscriptionAccountLabel(entry, accounts) : id
  }).join(" · ")
}

export function PauseAction({ snapshot, accounts, refresh, row }: SwitchProps) {
  const { t } = useI18n()
  const [open, setOpen] = React.useState(false)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<Error>()
  const pending = React.useRef(false)
  const model = row.kind === "model"
  const action = t(model ? row.paused ? "vendors.resumeModel" : "vendors.pauseModel"
    : row.paused ? "vendors.resumeAccount" : "vendors.pauseAccount")
  const name = model ? row.id : labels([row.id], accounts)
  const change = controlChange(snapshot, row)
  const Icon = row.paused ? PlayIcon : PauseIcon
  async function save() {
    if (!change || pending.current || error) return
    pending.current = true
    setBusy(true)
    try {
      await portalJSON(path, { method: "PUT", body: change })
      setOpen(false)
      refresh()
    } catch (e) {
      setError(e instanceof Error ? e : new PortalError(0, ""))
    } finally {
      pending.current = false
      setBusy(false)
    }
  }
  function close() {
    if (pending.current) return
    setOpen(false)
    if (error) refresh()
  }
  return <Dialog open={open} onOpenChange={next => next ? setOpen(true) : close()}>
    <DialogTrigger asChild><Button variant="outline" aria-label={action + " · " + name}>
      <Icon aria-hidden />{model ? t(row.paused ? "vendors.subResume" : "vendors.subPause") : action}
    </Button></DialogTrigger>
    <DialogContent showCloseButton={!busy} closeLabel={t("vendors.cancel")} className="wrap-anywhere">
      <DialogHeader>
        <DialogTitle>{action} · {name}</DialogTitle>
        <DialogDescription>{t(row.paused ? "vendors.keepStops" : model ? "vendors.stopFuture" : "vendors.stopAllModels")}</DialogDescription>
      </DialogHeader>
      <div className="space-y-1 text-sm">
        <p className="text-xs text-muted-foreground">{t("vendors.accountDelta")}</p>
        <ul className="divide-y">
          {row.models.map(m => <li key={m.model} className="py-2">
            <div className="flex items-center justify-between gap-2">
              <span className="font-medium">{m.model}</span>
              <span className="shrink-0 tabular-nums">{m.available} → {m.after}</span>
            </div>
            {m.incompatible && <p className="text-warning">{t("vendors.accountIncompatible")}</p>}
            {(model || row.paused) && !!m.stopping?.length && <p>{t("vendors.stopNames", labels(m.stopping, accounts))}</p>}
            {(model || !row.paused) && !!m.restoring?.length && <p>{t("vendors.resumeNames", labels(m.restoring, accounts))}</p>}
            {!!m.held?.length && <p className="text-warning">{t("vendors.heldNames", labels(m.held, accounts))}</p>}
            {!!m.unavailable?.length && <p className="text-muted-foreground">{t("vendors.notReadyNames", labels(m.unavailable, accounts))}</p>}
            {!model && m.model_paused && <p className="text-warning">{t(row.paused ? "vendors.modelStillPaused" : "vendors.bothPaused")}</p>}
            {m.available > 0 && m.after === 0 && <p className="text-warning">{t("vendors.planStops")}</p>}
            {!!m.independent?.length && <p className="text-xs text-muted-foreground">{t("vendors.independentAPIs", labels(m.independent, accounts))}</p>}
            {!m.independent?.length && m.available > 0 && m.after === 0 &&
              <p className="text-xs text-muted-foreground">{t("vendors.noIndependentAPI")}</p>}
          </li>)}
        </ul>
        {!model && row.connections.length > 1 && <p>{t("vendors.affectedConnections", labels(row.connections, accounts))}</p>}
        {!row.paused && <p className="text-muted-foreground">{t("vendors.inFlight")}</p>}
        {!change && !row.models.some(m => m.incompatible) && <p role="status" className="text-warning">{t("vendors.checkBeforeResume")}</p>}
        {error && <div role="alert" className="space-y-1">
          <p>{t(error instanceof PortalError && error.status === 409 ? "vendors.stopChanged" : "vendors.stopUnconfirmed")}</p>
          <PortalErrorView error={error} retry={close} />
        </div>}
      </div>
      <DialogFooter>
        <Button variant="outline" disabled={busy} onClick={close}>{t(error ? "vendors.done" : "vendors.cancel")}</Button>
        {!error && <Button disabled={busy || !change} onClick={save}>{action}</Button>}
      </DialogFooter>
    </DialogContent>
  </Dialog>
}

export function ModelControls({ rows, ...props }: Props & { rows: Control[] }) {
  const { t } = useI18n()
  if (!rows.length) return null
  const list = rows.map(row => {
    const m = row.models[0]
    return <li key={row.id} className="flex items-center gap-2 py-1">
      <span className="min-w-0 flex-1 font-medium wrap-anywhere">{m.model}</span>
      {row.paused && <span className="text-xs text-warning">{t("vendors.subPaused")}</span>}
      <span className="tabular-nums">{m.available} / {m.total}</span>
      <PauseAction {...props} row={row} />
    </li>
  })
  return <section className="border-b pb-2">
    <Heading level={3}>{t("vendors.availableByModel")}</Heading>
    <ul>{list.slice(0, 3)}</ul>
    {list.length > 3 && <details><summary className="cursor-pointer py-3">{t("vendors.moreModels", list.length - 3)}</summary>
      <ul>{list.slice(3)}</ul>
    </details>}
  </section>
}
