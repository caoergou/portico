import * as React from "react"
import { BoxIcon, UsersIcon } from "lucide-react"
import { Heading } from "@/components/heading"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { SidePanel, usePanelAddress } from "@/components/side-panel"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { useTime } from "@/lib/time-zone"
import type { Account, Subscription } from "./contract"
import { ContractNotice } from "./subscription-agreement"
import { pendingOperation } from "./subscription-save"
import { Audience, ReceiptCheck, Remedy, Review, review, type Preview } from "./subscription-review"
import { approvalStatus, distributionField, subscriptionStates } from "./approval-status"

export function SubscriptionDecision({ account, decision: sub, refresh, blocked }: {
  account: Account; decision: Subscription; refresh: () => void; blocked: boolean
}) {
  const { t } = useI18n()
  const time = useTime()
  const panel = usePanelAddress(distributionField(account.id))
  const opener = React.useRef<HTMLButtonElement>(null)
  const revoke = React.useRef<HTMLButtonElement>(null)
  const [data, setData] = React.useState<Preview>()
  const [error, setError] = React.useState<Error>()
  const [retry, setRetry] = React.useState(0)
  const active = sub.state === "approved"
  const status = approvalStatus(sub)
  const withdraw = panel.id === "withdraw"
  const permitted = !sub.restricted && sub.state !== "unknown"
  React.useEffect(() => {
    if (!permitted) return
    const controller = new AbortController()
    review(account, sub, controller.signal).then(value => {
      if (!controller.signal.aborted) { setData(value); setError(undefined) }
    }, e => {
      if (!controller.signal.aborted) { setError(e); setData(undefined) }
    })
    return () => controller.abort()
  }, [account, sub, permitted, retry])
  const reload = () => { setRetry(n => n + 1); refresh() }
  const action = t(active ? "vendors.subEdit" : "vendors.subStart")
  const title = t(withdraw ? "vendors.subRevoke" : "vendors.subCheckAccess")
  const loading = error ? <PortalErrorView error={error} retry={reload} /> : <PortalLoading />
  return <section className="space-y-3 rounded-lg border p-4 text-sm" aria-label={t("vendors.subAccess")}>
    <div className="flex flex-wrap items-center gap-2">
      <UsersIcon aria-hidden className="size-4 text-muted-foreground" />
      <Heading level={3}>{t("vendors.subAccess")}</Heading>
      {sub.subscription_id && <a className="text-xs text-primary underline underline-offset-4" href={"/traces?" + new URLSearchParams({ subscription: sub.subscription_id, range: "all" })}>
        {t("vendors.subRequests")} · {sub.subscription_id.slice(4, 12)}
      </a>}
      {!sub.restricted && <span className="rounded-md bg-muted px-2 py-1 text-xs">{t(subscriptionStates[status])}</span>}
      {(active || permitted && data) && <div className="ms-auto flex flex-wrap items-center gap-2">
        {active && <Button ref={revoke} variant="ghost" disabled={blocked} onClick={() => panel.select("withdraw")}>{t("vendors.subRevoke")}</Button>}
        {permitted && !!data?.models.length && <Button ref={opener} disabled={blocked} onClick={() => panel.select("review")}>{action}</Button>}
      </div>}
    </div>
    {!panel.id && pendingOperation(account.id) && <ReceiptCheck id={account.id} refresh={reload} />}
    {sub.restricted ? <p className="text-warning">{t("vendors.subDenied")} {sub.terms_url &&
      <a href={sub.terms_url} className="underline" target="_blank" rel="noopener noreferrer">{t("vendors.subTerms")}</a>}</p> :
      !permitted ? <Button variant="outline" onClick={reload}>{t("vendors.refresh")}</Button> : !data ? loading : <>
        {status === "invalidated" && <p className="text-warning">{t("vendors.subExpired")}</p>}
        <ContractNotice preview={data} compact />
        {!data.models.length ? <Remedy hasModels={false} /> : active && !data.blocked && !data.changed_agreement ?
          data.current.length ? <Audience rows={data.current} title={t("vendors.subCurrent")} /> :
            <><p className="font-medium text-warning">{t("vendors.subZero")}</p><Remedy hasModels /></> :
          <div className="flex flex-wrap items-center gap-2">
            <BoxIcon className="size-4 text-muted-foreground" aria-hidden />
            <span className="text-muted-foreground">{t("vendors.subIntro", data.models.length)}</span>
            {data.models.slice(0, 3).map(name => <span key={name} className="rounded-md bg-muted px-2 py-1 text-xs wrap-anywhere">{name}</span>)}
            {data.models.length > 3 && <span>+{data.models.length - 3}</span>}
          </div>}
        {active && sub.approved_by && sub.approved_at && <p className="text-xs text-muted-foreground">
          {t("vendors.subRecord", sub.approved_by, time.full(Date.parse(sub.approved_at)))}
        </p>}
      </>}
    {(permitted || (withdraw && active)) && <SidePanel panel={panel} kind="task" title={title} description={withdraw && account.name !== account.id ? account.name + " · " + account.id : account.name} returnFocus={() => withdraw ? revoke.current : opener.current}>
      {pendingOperation(account.id) ? <ReceiptCheck id={account.id} refresh={() => { panel.close(); reload() }} /> :
        !withdraw && !data ? loading : withdraw && !active ? <p>{t(subscriptionStates[status])}</p> :
        <Review key={data?.preview} account={account} sub={sub} initial={data} withdraw={withdraw} blocked={blocked}
          refresh={refresh} close={panel.close} />}
    </SidePanel>}
  </section>
}
