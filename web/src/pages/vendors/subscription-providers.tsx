import * as React from "react"
import { PortalErrorView, PortalLoading, SearchBox } from "@/components/portal"
import { CopyID } from "@/components/copy-id"
import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { portalJSON, PortalError, usePortal } from "@/lib/portal"
import { useReadBusy, useRefresh } from "@/lib/use-refresh"
import { usePreview } from "../plugin-preview"
import { approvalStatus, subscriptionAccountLabel } from "./approval-status"
import type { Account } from "./contract"
import { SubscriptionUsage, type Usage, type ModelAvailability } from "./subscription-usage"

const path = "/admin/api/subscription-providers"
type Offer = { id: string; provider: string; name: string; plan: string; eligible: string[] }
type Report = {
  models?: ModelAvailability[]; subscription_ids?: string[]; shared_with?: string
  id: string; plugin: string; source: string; automatic: boolean; checked_at?: string; account_ids: string[]; missing: number; usage: Usage
}
type Store = {
  demo?: boolean; sample?: Usage
  catalog_error?: string; catalog_unreadable?: number; catalog_bad_signature?: number; catalog_rejected?: number
  revision: number; providers: Offer[]; reports: Report[]
}
type Props = { accounts: Account[]; ids?: string[]; focusAccount?: string; /** Counts the clicks on the refresh button of the page. */ turn?: number; onBusy?: (busy: boolean) => void }
type Action = "pause" | "preload" | "connect" | "disconnect"
type Change = { action: Action; plugin: string; link?: string; source?: string; acknowledge_risk?: boolean; accounts?: { id: string; revision: number }[] }
type Update = (change: Change) => void

// Resolve aliases against all reports, even in a single account view.
export function reportPage(target?: Pick<Report, "id" | "plugin">, context?: URLSearchParams) {
  const params = new URLSearchParams({ subscriptions: "usage" })
  context?.forEach((value, key) => params.set(key, value))
  if (target) {
    params.set("reports", target.plugin)
    params.set("reportID", target.id)
  }
  return "/vendors?" + params
}

function valid(data: Store) {
  return Number.isSafeInteger(data.revision) && data.revision >= 0 && Array.isArray(data.providers) &&
    data.providers.every(o => !!o.id && !!o.name && !!o.provider && Array.isArray(o.eligible)) &&
    Array.isArray(data.reports) && data.reports.every(r => !!r.usage?.state && Array.isArray(r.account_ids))
}

// Use the server's time at the read, even when the browser clock is wrong.
// A window can change before the report itself becomes stale.
export function reportRefreshDelay(reports: Pick<Report, "checked_at" | "usage">[]) {
  let wait = Infinity
  for (const { usage, checked_at } of reports) {
    if (!checked_at || usage.state !== "ok") continue
    const checked = Date.parse(checked_at)
    function consider(value?: string) {
      if (!value) return
      const delta = Date.parse(value) - checked
      if (delta > 0) wait = Math.min(wait, delta)
    }
    consider(usage.valid_until)
    for (const w of usage.windows ?? []) {
      consider(w.end)
      consider(w.next_restore)
      consider(w.exhaustion)
    }
    for (const grant of usage.resets ?? []) consider(grant.expires_at)
  }
  return Number.isFinite(wait) ? wait : undefined
}

// Hide old balances while the new snapshot loads. A paused or
// disconnected account keeps its own state until the server changes it.
export function refreshingUsage(usage: Usage): Usage {
  return usage.state === "ok" ? { state: "loading", resets: null, reset_count: null } : usage
}

export function useReports(enabled: boolean) {
  const result = usePortal<Store>(enabled ? path : null, 0, valid)
  const { data, error, reload } = result
  const [pending, setPending] = React.useState<Store>()
  // It stands in for one read. A later one, such as after a change, must not bring it back.
  if (pending && (data || error)) setPending(undefined)
  const refresh = React.useCallback(() => {
    // Preserve the connection form while a fresh read replaces the balances.
    if (data) setPending({ ...data, reports: data.reports.map(r => ({ ...r, usage: refreshingUsage(r.usage) })) })
    reload()
  }, [data, reload])
  React.useEffect(() => {
    if (!data) return
    const wait = reportRefreshDelay(data.reports)
    if (wait === undefined) return
    const timer = window.setTimeout(refresh, wait + 1)
    return () => window.clearTimeout(timer)
  }, [data, refresh])
  return { ...result, ...enabled && result.loading && pending ? { data: pending, refreshing: true } : undefined, refresh }
}

export function SubscriptionProviders(props: Props) {
  const { t } = useI18n()
  const [open, setOpen] = React.useState(false)
  if (!props.ids) return <Providers {...props} />
  return <details open={open} className="min-w-0 border-t text-sm" onToggle={event => setOpen(event.currentTarget.open)}>
    <summary className="cursor-pointer py-3 font-medium">{t("vendors.plugUsage")}</summary>
    {open && <Providers {...props} />}
  </details>
}

function Providers({ accounts, ids, focusAccount, turn, onBusy }: Props) {
  const { t } = useI18n()
  const { data, error, loading, reload, refreshing, refresh } = useReports(true)
  useRefresh(turn, refresh)
  useReadBusy(onBusy, loading || !!refreshing)
  const [q, setQuery] = React.useState("")
  const [busy, setBusy] = React.useState(false)
  const [failure, setFailure] = React.useState<Error>()
  if (error) return <PortalErrorView error={error} retry={reload} />
  if (!data) return <PortalLoading />
  if (data.demo && data.sample && !ids && !focusAccount) return <SampleReport usage={data.sample} />
  const { revision, providers, reports } = data
  const term = q.toLowerCase().trim()
  const offers = new Map(providers.map(o => [o.id, o]))
  const params = new URLSearchParams(globalThis.location?.search)
  const focus = params.get("reports")
  const reportID = params.get("reportID")
  const names = [...new Set([...reports.map(r => r.plugin), ...offers.keys()])].filter(id => {
    const o = offers.get(id)
    return [id, o?.provider, o?.name, o?.plan].some(s => s?.toLowerCase().includes(term)) ||
      reports.some(row => row.plugin === id && (row.source.toLowerCase().includes(term) ||
        accounts.some(a => row.account_ids.includes(a.id) && (a.name.toLowerCase().includes(term) || a.id.toLowerCase().includes(term)))))
  })
  if (focus && names.includes(focus)) names.unshift(...names.splice(names.indexOf(focus), 1))
  async function update(change: Change) {
    setBusy(true)
    setFailure(undefined)
    try {
      await portalJSON(path, { method: "PUT", body: { revision, ...change } })
      reload()
    } catch (e) {
      setFailure(e instanceof Error ? e : new PortalError(0, ""))
    } finally { setBusy(false) }
  }
  const showSearch = !focusAccount && (reports.length > 1 || offers.size > 1 || !!q)
  const visible = reports.filter(r => focusAccount ? r.account_ids.includes(focusAccount) : !ids || r.account_ids.some(id => ids.includes(id)))
  return <fieldset className="min-w-0 space-y-3 pb-2 text-sm wrap-anywhere" disabled={busy || refreshing}
    onKeyDown={event => { if (event.key === "Enter" && event.target instanceof HTMLInputElement) event.preventDefault() }}>
    {!ids && showSearch && <SearchBox fill label={t("vendors.plugFind")} value={q} onChange={setQuery} />}
    {failure && <PortalErrorView error={failure} message={failure instanceof PortalError ? (
      failure.param === "report_unreadable" ? t("plugins.reportUnreadable") :
      failure.param === "report_invalid" ? t("plugins.reportInvalid") : undefined
    ) : undefined} retry={() => { setFailure(undefined); reload() }} />}
    {data.catalog_error && <p role="alert" className="text-warning">{t(
      data.catalog_error === "invalid_public_key" ? "plugins.badKey" :
      data.catalog_error === "directory_unreadable" ? "plugins.dirUnreadable" : "vendors.plugFailed"
    )}</p>}
    {!!data.catalog_unreadable && <p role="alert" className="text-warning">{t("plugins.unreadable", data.catalog_unreadable)}</p>}
    {!!data.catalog_bad_signature && <p role="alert" className="text-warning">{t("plugins.badSig", data.catalog_bad_signature)}</p>}
    {!!data.catalog_rejected && <p role="alert" className="text-warning">{t("plugins.invalidManifest", data.catalog_rejected)}</p>}
    {!ids && !names.length && <p className="text-muted-foreground">
      {t("plugins.emptyProviders")} <a className="text-primary underline" href="/plugins?kind=provider&subtype=subscription">{t("plugins.browse")}</a>
    </p>}
    {(ids || focusAccount) && !visible.length && <p className="text-muted-foreground">{t("vendors.plugEmpty")}</p>}
    {!!visible.length && !!ids && <Button type="button" variant="outline" onClick={reload}>{t("vendors.plugReload")}</Button>}
    {names.map(id => {
      const offer = offers.get(id)
      const rows = visible.filter(r => r.plugin === id && ([id, offer?.provider, offer?.name, offer?.plan, r.source].some(s => s?.toLowerCase().includes(term)) ||
        accounts.some(a => r.account_ids.includes(a.id) && (a.name.toLowerCase().includes(term) || a.id.toLowerCase().includes(term)))))
      if ((ids || focusAccount) && !rows.length) return null
      const index = id === focus && reportID ? rows.findIndex(r => r.id === reportID) : -1
      if (index > 0) rows.unshift(...rows.splice(index, 1))
      return <section key={id + "/" + revision} className="min-w-0 space-y-1 border-t pt-2">
        <Heading level={3}>{offer ? [offer.name, offer.plan].join(" · ") : id}</Heading>
        {rows.map(row => <div className="space-y-2" key={row.id}>
          <ReportAccounts accounts={accounts} report={row} />
          {row.shared_with ? <a className="inline-flex min-h-10 items-center text-primary underline"
            href={reportPage(reports.find(other => other.source === row.shared_with))}>{t("vendors.readSharedWith", row.shared_with)}</a>
            : <SubscriptionUsage usage={row.usage} models={row.models} subscriptions={row.subscription_ids} />}
          {row.usage.state === "paused" && <p className="text-sm text-muted-foreground">
            {t("vendors.plugWhyPaused")}{" "}
            <a className="inline-flex min-h-11 items-center text-primary underline"
              href={"/plugins?kind=provider&subtype=subscription&plugin=" + encodeURIComponent(row.plugin)}>{t("vendors.plugCheck")}</a>
          </p>}
          {!ids && !focusAccount && <details className="space-y-2"><summary className="cursor-pointer py-3 text-muted-foreground">{t("vendors.plugSettings")}</summary>
            <p className="text-muted-foreground">{t("vendors.reportExplain")}</p>
            <p className="text-muted-foreground">{t("vendors.plugReadMore")} · {row.source}{row.automatic && <> · {t("vendors.plugAuto")}</>}</p>
            <div className="flex flex-wrap gap-2">
            {row.automatic ? <Button type="button" variant="outline" onClick={() => update({ action: "pause", plugin: id, link: row.id })}>
              {t("vendors.plugPause")}</Button> : !!offer && <Ask action="preload" run={() => update({ action: "preload", plugin: id, link: row.id, acknowledge_risk: true })} />}
            <Ask action="disconnect" run={() => update({ action: "disconnect", plugin: id, link: row.id })} />
          </div></details>}
        </div>)}
        {!ids && !focusAccount && offer && <Connect offer={offer} linked={reports.some(r => r.plugin === id)} accounts={accounts} update={update} />}
      </section>
    })}
    {!ids && !focusAccount && !!names.length && <a className="inline-flex min-h-11 items-center text-primary underline" href="/plugins?kind=provider&subtype=subscription">{t("plugins.browse")}</a>}
  </fieldset>
}

export function ReportAccounts({ accounts, report }: { accounts: Pick<Account, "id" | "name">[]; report: Pick<Report, "source" | "account_ids" | "missing"> }) {
  const { t } = useI18n()
  const names = accounts.filter(a => report.account_ids.includes(a.id)).map(a => subscriptionAccountLabel(a, accounts))
  return <>
    {names.length > 1 ? <details>
      <summary className="cursor-pointer py-2 font-medium">{report.source} · {t("vendors.plugShared", names.length)}</summary>
      <p className="text-muted-foreground wrap-anywhere">{names.join(", ")}</p>
    </details> : <p className="font-medium wrap-anywhere">{names[0] ?? report.source}</p>}
    {report.missing > 0 && <p className="text-warning">{t("vendors.poolMissing", report.missing)}</p>}
  </>
}

const questions = {
  preload: ["vendors.plugPreload", "vendors.plugPreloadAsk"],
  disconnect: ["vendors.plugDisconnect", "vendors.plugDisconnectAsk"],
} as const
function Ask({ action, run }: { action: keyof typeof questions; run: () => void }) {
  const { t } = useI18n()
  const [asked, setAsked] = React.useState(false)
  const [label, question] = questions[action]
  return asked ? <div className="flex flex-wrap items-center gap-2">
    <p className="w-full">{t(question)}</p>
    <Button type="button" variant="outline" onClick={() => setAsked(false)}>{t("vendors.cancel")}</Button>
    <Button type="button" variant={action === "preload" ? "default" : "destructive"} onClick={() => { setAsked(false); run() }}>{t(label)}</Button>
  </div> : <Button type="button" variant="outline" onClick={() => setAsked(true)}>{t(label)}</Button>
}

function Connect({ offer, linked, accounts, update }: { offer: Offer; linked: boolean; accounts: Account[]; update: Update }) {
  const { t } = useI18n()
  const [name, setName] = React.useState("")
  const [refs, setRefs] = React.useState<Map<string, number>>(new Map())
  const matching = accounts.filter(a => offer.eligible.includes(a.id))
  const verified = matching.filter(a => refs.has(a.id) && a.subscription && approvalStatus(a.subscription) === "approved" &&
    a.subscription.attribution?.allowance_refs?.length)
  const source = name.trim()
  const plugin = offer.id
  return <details className="space-y-2">
    <summary className="cursor-pointer py-2 text-primary">{t(linked ? "vendors.plugAnother" : "vendors.plugAdd")}</summary>
      <label className="block space-y-1">{t("vendors.plugSource")}
        <Input value={name} maxLength={64} autoComplete="off" onChange={e => setName(e.target.value)} />
      </label>
      <p className="text-xs text-muted-foreground">{t("vendors.plugSourceHint")}</p>
      {!!matching.length && <p>{t("vendors.plugRelated")}</p>}
      {matching.map(a => <label key={a.id} className="flex min-h-11 items-center gap-2">
        <input type="checkbox" className="size-4 shrink-0 accent-primary" checked={refs.has(a.id)} onChange={e => {
          const next = new Map(refs)
          if (e.target.checked) next.set(a.id, a.revision)
          else next.delete(a.id)
          setRefs(next)
        }} /><span className="min-w-0 wrap-anywhere">{subscriptionAccountLabel(a, accounts)}</span>
      </label>)}
      {!!verified.length && <details className="text-xs">
        <summary className="cursor-pointer py-2 text-muted-foreground">{t("vendors.readRefs")}</summary>
        {verified.map(a => <div key={a.id} className="flex min-w-0 flex-col items-start">
          <span className="font-medium">{subscriptionAccountLabel(a, accounts)}</span>
          {a.subscription?.attribution?.allowance_refs?.map(id => <CopyID key={id} id={id} copyLabel={t("vendors.readCopy")} />)}
        </div>)}
      </details>}
      <Button type="button" disabled={!/^[a-z][a-z0-9-]{0,63}$/.test(source)}
        onClick={() => update({ action: "connect", plugin, source, accounts: [...refs].map(([id, revision]) => ({ id, revision })) })}>
        {t("vendors.plugAdd")}
      </Button>
  </details>
}

function SampleReport({ usage }: { usage: Usage }) {
  const { t } = useI18n()
  const { state, active, linked, failed, change } = usePreview(true)
  return <section className="space-y-3 pb-2 text-sm">
    <Heading level={2}>{t("plugins.sampleName")}</Heading>
    <p className="text-muted-foreground">{t("plugins.sampleData")}</p>
    {state === "available" ? <p>{t("plugins.sampleMissing")}</p> : !active ? <p>{t("plugins.off")}</p> :
      linked ? <SubscriptionUsage usage={usage} sample /> : <p>{t("plugins.sampleInfo")}</p>}
    <div className="flex flex-wrap gap-2">
      {active && !linked && <Button onClick={() => change("linked")}>{t("plugins.sampleUse")}</Button>}
      {linked && <Button variant="outline" onClick={() => change(active ? "enabled" : "disabled")}>{t("plugins.sampleDrop")}</Button>}
      <Button asChild variant={active || linked ? "outline" : "default"}>
        <a href="/plugins?kind=provider&subtype=subscription">{t(state === "available" ? "plugins.browse" : "plugins.sampleManage")}</a>
      </Button>
    </div>
    {failed && <p role="alert">{t("plugins.storage")}</p>}
  </section>
}
