import { type RefObject, useEffect, useRef, useState } from "react"
import { ArrowRight, ChevronRight } from "lucide-react"
import { Heading } from "@/components/heading"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { PENDING_CHANGED } from "@/lib/pending"
import { portalFetch, responseError, usePortal } from "@/lib/portal"
import { useTime } from "@/lib/time-zone"
import { neighbors, PanelFooter, SidePanel, usePanelAddress, usePanelRows } from "@/components/side-panel"
import { StatusDot } from "@/components/status-dot"
import { withInboxReturn } from "@/lib/inbox-return"
import type { Account } from "./overview/overview-data"
import { type Item, modelNames, PriceDetails, PriceFact, priceState, Candidate } from "./provider-prices"
import type { Price } from "./models/data"
import { SavedPrice } from "./models/facts"

const path = "/admin/api/provider-changes"
type Reviews = { items: Item[]; unchecked: string[] }
const valid = (r: Reviews) => Array.isArray(r?.items) && Array.isArray(r.unchecked) &&
  r.items.every(i => typeof i?.id === "string" && !!i.effective && ["addition", "price", "retirement"].includes(i.kind))

export function useProviderChanges(model?: string, enabled = true) {
  return usePortal<Reviews>(enabled ? path + (model ? "?" + new URLSearchParams({ model }) : "") : null, 0, valid)
}

type Read = ReturnType<typeof useProviderChanges>

export function useReviewInbox(read: Read, refresh: () => void, notify?: (message: string | null) => void, scroller?: RefObject<HTMLElement | null>) {
  const { t } = useI18n()
  const focus = useRef<{ target: string; previous: string } | undefined>(undefined)
  const panel = usePanelAddress("providerChange", { scroller, ready: !!read.data })
  const items = (read.data?.items ?? []).toSorted((a, b) => Number(a.deferred) - Number(b.deferred))
  const ids = items.map(i => i.id)
  const rows = usePanelRows(ids, panel)
  useEffect(() => {
    if (panel.id || !focus.current || !read.data || read.data.items.some(i => i.id === focus.current?.previous)) return
    const target = rows.find(focus.current.target)
    if (target) {
      target.focus()
      focus.current = undefined
    }
  }, [panel.id, read.data, rows])
  const [busy, setBusy] = useState(false)
  const [stale, setStale] = useState(false)
  const [failure, setFailure] = useState<Error | null>(null)
  async function decide(id: string, decision: "accept" | "later") {
    notify?.(null)
    setBusy(true)
    setFailure(null)
    setStale(false)
    try {
      const res = await portalFetch(path, { method: "PUT", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ id, decision }) })
      if (res.status === 409) setStale(true)
      else if (!res.ok) throw responseError(res)
      else {
        const index = ids.indexOf(id)
        const target = ids[index + 1] ?? ids[index - 1]
        focus.current = target ? { target, previous: id } : undefined
        notify?.(t(decision === "accept" ? "change.closed" : "change.deferred"))
      }
      panel.close()
      read.reload()
      refresh()
      window.dispatchEvent(new Event(PENDING_CHANGED))
    } catch (e) {
      setFailure(e instanceof Error ? e : new Error())
    } finally {
      setBusy(false)
    }
  }
  return { read, items, ids, panel, rows, busy, stale, failure, decide }
}

type Inbox = ReturnType<typeof useReviewInbox>
const modelPath = (name: string) => "/models/" + encodeURIComponent(name)
const link = "relative text-primary hover:underline underline-offset-4"

const fixedName = (slot: string) => "/models?" + new URLSearchParams({ tab: "aliases", slot })

export function nextStep(i: Item, accounts?: Account[] | null) {
  if (i.kind === "retirement" && i.fixed?.length) return fixedName(i.fixed[0])
  const name = modelNames(i)[0]
  const matches = accounts?.filter(a => a.name === i.account)
  const account = matches?.length === 1 ? matches[0] : undefined
  const vendor = account ? "/vendors/" + encodeURIComponent(account.id) : "/vendors"
  if (i.kind === "addition") return account ? vendor + "?" + new URLSearchParams({ candidate: i.model }) : vendor
  if (!name) return vendor
  const route = account?.deployments?.find((d: { public_model: string; upstream_model?: string; base_model?: string }) =>
    d.public_model === name && (d.upstream_model === i.model || d.base_model === i.model))
  return modelPath(name) + (route ? "?" + new URLSearchParams({ channel: route.id }) : "")
}

function noticeState(i: Item, t: ReturnType<typeof useI18n>["t"]) {
  return i.kind === "price" ? priceState(i, t) : i.kind === "addition" ? t("change.addition") : t("change.retirement", i.date ?? "—")
}

function Actions({ item: i, inbox, accounts }: { item: Item; inbox: Inbox; accounts?: Account[] | null }) {
  const { t } = useI18n()
  const time = useTime()
  // A model without a route has no price and no route to change.
  const step = i.kind === "addition" || !!modelNames(i).length || i.kind === "retirement" && !!i.fixed?.length
  return <div className="relative flex flex-wrap items-center gap-x-2 max-sm:gap-x-3">
    {step && <Button asChild variant="outline" className="h-auto min-h-9 max-w-full whitespace-normal wrap-anywhere">
      <a href={withInboxReturn(nextStep(i, accounts))}>
        {i.kind === "retirement" && i.fixed && i.fixed.length > 1 ? t("replacement.reviewTarget", i.fixed[0]) :
          t(i.kind === "price" && !i.applies ? "change.action.reprice" : `change.action.${i.kind}`)}
        <ArrowRight />
      </a>
    </Button>}
    <Button variant={step ? "ghost" : "outline"} className={step ? "px-1" : undefined} disabled={inbox.busy} onClick={() => inbox.decide(i.id, "accept")}>{t("change.done")}</Button>
    {i.deferred ? <span className="text-xs text-muted-foreground">{t("change.until", i.later ? time.full(i.later) : "—")}</span> :
      <Button variant="ghost" className="px-1" disabled={inbox.busy} onClick={() => inbox.decide(i.id, "later")}>{t("change.later")}</Button>}
  </div>
}

export function ProviderChanges({ inbox, watch, accounts }: { inbox: Inbox; watch: boolean; accounts?: Account[] | null }) {
  const { t } = useI18n()
  const items = inbox.items.filter(i => i.deferred === watch)
  if (!items.length) return null
  return <section className="space-y-3 border-t pt-4 wrap-anywhere" data-testid="provider-changes">
    <div className="flex items-baseline gap-2">
      <Heading level={3}>{t("change.title")}</Heading>
      <span className="text-xs font-semibold tabular-nums text-warning">{items.length}</span>
    </div>
    <ul className="divide-y border-y">
      {items.map(i => {
        const names = modelNames(i)
        const count = i.callers?.length ?? 0, groups = i.groups?.length ?? 0
        const state = noticeState(i, t)
        const selected = inbox.panel.id === i.id
        return <li key={i.id} data-state={selected ? "selected" : undefined}
          className={`relative flex flex-wrap items-start justify-between gap-x-4 gap-y-1 py-3 text-sm ${selected ? "bg-sidebar-accent" : ""}`}>
          <div data-row-main="" className="min-w-0 grow basis-104 space-y-1">
            <div className="flex flex-wrap items-center gap-x-2 max-sm:mb-1">
              {names.length ? <a href={withInboxReturn(modelPath(names[0]))} className={link + " z-10 hidden items-center font-semibold sm:inline-flex"}>{names[0]}</a> :
                <strong className="hidden font-semibold sm:inline">{i.model}</strong>}
              {names.length > 1 && <span className="hidden sm:inline">+{names.length - 1}</span>}
              <span className="text-xs text-muted-foreground max-sm:order-last max-sm:w-full">
                {i.account}{!!names.length && " · " + i.model}
              </span>
              <Button type="button" variant="ghost" {...inbox.rows.row(i.id)} aria-label={t("change.details", names[0] || i.model, state)}
                className="h-auto gap-1 p-0 max-sm:w-full max-sm:justify-between max-sm:whitespace-normal after:absolute after:inset-0 hover:bg-transparent">
                <span className="min-w-0 text-left sm:hidden">{names[0] || i.model}{names.length > 1 && " +" + (names.length - 1)}</span>
                <StatusDot tone={i.kind === "addition" ? "muted" : "warn"} label={<span data-row-title="">{state}</span>} />
                <ChevronRight className="size-3 text-muted-foreground" />
              </Button>
            </div>
            {i.kind === "price" ? <PriceFact item={i} /> : i.kind === "addition" ? <Candidate item={i} /> : i.successor && <p>{t("change.successor", i.successor)}</p>}
            {i.kind !== "addition" && !names.length && <p className="text-xs">{t("change.removed")}</p>}
            {i.kind !== "addition" && <p className="text-xs text-muted-foreground">
              {t(count === 1 ? "change.oneCaller" : "change.callers", count)} · {t(groups === 1 ? "change.oneGroup" : "change.groups", groups)}
            </p>}
          </div>
          <Actions item={i} inbox={inbox} accounts={accounts} />
        </li>
      })}
    </ul>
  </section>
}

export function ReviewDetails({ item: i }: { item: Item }) {
  const { t, locale } = useI18n()
  const time = useTime()
  const names = modelNames(i)
  return <div className="space-y-5 text-sm">
    {i.kind === "price" && <PriceDetails item={i} />}
    {i.kind === "addition" && <div className="space-y-1"><Candidate item={i} /></div>}
    {i.kind !== "addition" && !names.length && <p>{t("change.removed")}</p>}
    {names.length > 1 && <ul>{names.slice(1).map(name => <li key={name}>
      <a className={link} href={withInboxReturn(modelPath(name))}>{name}</a>{" "}<SavedPrice price={i.effective[name]} />
    </li>)}</ul>}
    {i.kind !== "addition" && <>
      <section className="space-y-2">
        <Heading level={3}>{t("change.used")}</Heading>
        {names.length > 1 && <p className="text-xs text-muted-foreground">{t("change.callersShared", new Intl.ListFormat(locale).format(names))}</p>}
        {i.callers?.length ? <ul className="divide-y border-y">{i.callers.map((c, index) =>
          <li className="flex justify-between gap-3 py-1.5" key={index}>
            <span>{c.id ? `${c.name} (${c.id})` : c.name || t("models.unknown")} {c.service && <span className="text-muted-foreground">{t("change.service")}</span>}</span>
            <span>{c.requests}</span>
          </li>)}</ul> : t("change.noRecords")}
      </section>
      <div className="grid gap-3 sm:grid-cols-2">
        <div><Heading level={3}>{t("change.allowed")}</Heading>{i.groups?.join(", ") || "—"}</div>
        <div>
          <Heading level={3}>{t("models.slots")}</Heading>
          {i.kind === "retirement" && i.fixed?.length ? <ul>{i.fixed.map(name =>
            <li key={name}><a className={link + " inline-flex min-h-11 items-center font-mono sm:min-h-6"} href={withInboxReturn(fixedName(name))}>{name}</a></li>)}</ul>
            : i.fixed?.join(", ") || "—"}
        </div>
      </div>
    </>}
    <dl className="grid grid-cols-3 gap-x-4 gap-y-1 border-t pt-3 text-xs text-muted-foreground">
      <dt>{t("change.source")}</dt><dd className="col-span-2">{i.source === "list" || i.source === "directory" ? t(i.kind === "price" ? "change.list" : "change.providerList") : i.source === "catalog" ? t("change.catalog") : i.source || t("models.unknown")}</dd>
      {i.previous && <><dt>{t("change.previousDate")}</dt><dd className="col-span-2">{i.previous}</dd></>}
      <dt>{t("change.seen")}</dt><dd className="col-span-2">{time.full(i.observed)}</dd>
      <dt>{t("change.read")}</dt><dd className="col-span-2">{i.checked ? time.full(i.checked) : t("models.unknown")}</dd>
    </dl>
  </div>
}

export function ReviewStatus({ read }: { read: Read }) {
  const { t } = useI18n()
  if (read.loading) return <PortalLoading />
  if (read.error) return <PortalErrorView error={read.error} retry={read.reload} />
  const unchecked = read.data?.unchecked.join(", ")
  return unchecked ? <p role="status" className="text-sm text-warning">{t("change.unchecked", unchecked)}</p> : null
}

export function ReviewPanel({ inbox, accounts }: { inbox: Inbox; accounts?: Account[] | null }) {
  const { t } = useI18n()
  const { read, failure, stale, ids, panel, rows } = inbox
  const item = inbox.items.find(i => i.id === panel.id)
  return <>
    {stale && <p role="alert" className="text-warning">{t("change.stale")}</p>}
    {failure && <PortalErrorView error={failure} retry={read.reload} />}
    {!panel.id && <ReviewStatus read={read} />}
    <SidePanel panel={panel} kind="record" title={item ? <>
      {modelNames(item)[0] || item.model}
      <span className="block text-sm font-normal text-muted-foreground">{item.account} · {noticeState(item, t)}</span>
    </> : t("change.title")}
      description={t("change.title")} returnFocus={rows.find} navigation={neighbors(ids, panel.id, t("change.prev"), t("change.next"))}>
      {failure && <PortalErrorView error={failure} />}
      <ReviewStatus read={read} />
      {item && <PanelFooter><Actions item={item} inbox={inbox} accounts={accounts} /></PanelFooter>}
      {item ? <ReviewDetails item={item} /> : read.data && <p>{t("change.gone")}</p>}
    </SidePanel>
  </>
}

/** `prices` are those of the routes in this row: a price can be the one of another model. */
export function ProviderNotice({ read, account, upstream, model, prices }: { read: Read; account: string; upstream: string; model: string; prices?: (Price | null | undefined)[] }) {
  const { t } = useI18n()
  return read.data?.items.filter(i => i.kind !== "addition" && i.account === account &&
    (i.model === upstream || i.kind === "price" && prices?.some(p => p?.source === "base_model" && p.base_model === i.model))).map(i =>
    <p key={i.id} data-testid="provider-notice" className="text-xs text-warning">
      {i.behind?.includes(model) ? t("change.notHere", noticeState(i, t)) : noticeState(i, t)} ·{" "}
      <a className={link} href={"/inbox?" + new URLSearchParams({ providerChange: i.id })}>{t("change.open")}</a>
    </p>)
}
