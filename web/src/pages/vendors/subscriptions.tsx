import * as React from "react"
import { ChartNoAxesColumnIcon, ChevronRightIcon, Settings2Icon, UsersIcon } from "lucide-react"
import { PortalEmpty, PortalErrorView, SearchBox } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useI18n } from "@/i18n"
import type { Account } from "./contract"
import { approvalStatus, subscriptionAccountLabel, subscriptionStates, withoutDistribution } from "./approval-status"
import { addSubscriptionPath } from "./subscription-onboarding"
import { ModelControls, PauseAction, useSubscriptionControls } from "./subscription-pause"
import { SubscriptionDecision } from "./subscription-decision"
import { SubscriptionProviders } from "./subscription-providers"

type Props = { accounts: Account[]; usage: boolean; refresh: () => void; turn: number; onReportsBusy?: (busy: boolean) => void }
export function Subscriptions({ accounts, usage, refresh, turn, onReportsBusy }: Props) {
  const { t } = useI18n()
  const params = new URLSearchParams(globalThis.location?.search)
  const [query, setQuery] = React.useState(() => params.get("find") ?? "")
  const selected = params.get("account")
  const focused = accounts.find(a => selected && a.id === selected)
  function navigate(tab: string, id?: string | null) {
    withoutDistribution(params)
    params.delete("pool")
    params.set("subscriptions", tab)
    if (id) params.set("account", id)
    else params.delete("account")
    if (query) params.set("find", query)
    else params.delete("find")
    window.history.pushState(null, "", "/vendors?" + params)
    window.dispatchEvent(new PopStateEvent("popstate"))
  }
  const term = query.toLowerCase().trim()
  const plans = accounts.filter(account => account.subscription && (!selected || selected === account.id))
  const matches = selected ? plans : plans.filter(a => [a.name, a.id, a.provider, a.subscription?.plan.plan, ...a.deployments.map(d => d.public_model)]
    .some(value => value?.toLowerCase().includes(term)))
  const state = useSubscriptionControls(!usage && plans.length > 0, matches.map(a => a.id), turn)
  const controls = state.data && { snapshot: state.data, accounts, refresh: () => { state.reload(); refresh() } }
  const approved = new Set(accounts.filter(a => a.subscription?.state === "approved").map(a => a.id))
  const models = state.models.filter(row => row.paused || row.connections.some(id => approved.has(id) || state.accounts.get(id)?.paused))
  const add = <Button asChild><a href={addSubscriptionPath}>{t("vendors.startSubscription")}</a></Button>
  return <div className="max-w-4xl space-y-4 text-sm">
    <div className="flex flex-wrap items-center justify-between gap-2">
    <ToggleGroup type="single" value={usage ? "usage" : "access"} aria-label={t("vendors.subHome")} onValueChange={next => {
      if (!next) return
      navigate(next, selected)
    }}>
      <ToggleGroupItem value="access"><UsersIcon aria-hidden />{t("vendors.subTab")}</ToggleGroupItem>
      <ToggleGroupItem value="usage"><ChartNoAxesColumnIcon aria-hidden />{t("vendors.subUsage")}</ToggleGroupItem>
    </ToggleGroup>
    {!usage && !selected && plans.length > 0 && add}
    </div>
    {selected && (usage || !focused) && <div className="flex flex-wrap items-center gap-2">
      <span className="font-medium wrap-anywhere">{focused ? subscriptionAccountLabel(focused, accounts) : t("vendors.missing")}</span>
      <Button variant="ghost" onClick={() => navigate(usage ? "usage" : "access")}>{t("vendors.subContext")}</Button>
    </div>}
    {selected && !focused ? null : usage ? <SubscriptionProviders accounts={accounts} focusAccount={focused?.id} turn={turn} onBusy={onReportsBusy} /> : !plans.length ? <PortalEmpty title={t("vendors.noSubs")} description={t("vendors.createPlan")}>
      {add}
    </PortalEmpty> : <>
      {plans.length > 1 && <SearchBox value={query} onChange={setQuery} label={t("vendors.subSearch")} fill />}
      {state.error && <PortalErrorView error={state.error} retry={state.reload} />}
      {controls && <ModelControls {...controls} rows={models} />}
      {!matches.length && <PortalEmpty title={t("vendors.noMatch")} />}
      <ul className="divide-y">
        {matches.map(a => {
          const sub = a.subscription!
          const label = subscriptionAccountLabel(a, accounts)
          const row = state.accounts.get(a.id)
          const expanded = plans.length === 1
          const settings = "/vendors/" + encodeURIComponent(a.id) + "?subscriptions=access&account=" + encodeURIComponent(a.id)
          return <li key={a.id} className="py-2">
            <div className="flex min-w-0 items-center gap-2">
              {expanded ? <>
                <p className="min-w-0 flex-1 text-base font-semibold wrap-anywhere">{label}</p>
                {selected && <Button variant="ghost" onClick={() => navigate("access")}>{t("vendors.subContext")}</Button>}
              </> :
                <Button type="button" variant="ghost" onClick={() => navigate("access", a.id)}
                  className="h-auto min-h-11 min-w-0 flex-1 justify-start gap-2 px-1 py-3 text-start whitespace-normal">
                  <ChevronRightIcon aria-hidden className="text-muted-foreground" />
                  <span className="min-w-0 flex-1 wrap-anywhere">{label}</span>
                  <span className="max-w-1/2 text-end text-xs font-normal">{row?.paused ? t("vendors.subPaused") : t(subscriptionStates[approvalStatus(sub)])}</span>
                </Button>}
              <Button asChild variant="ghost" size="icon"><a href={settings} aria-label={t("vendors.subAccount") + " · " + label}
                title={t("vendors.subAccount")}><Settings2Icon aria-hidden /></a></Button>
            </div>
            {expanded && controls && row && (row.paused || approved.has(a.id)) && <div className="mb-2 flex flex-wrap items-center gap-2">
              {row.paused && <span className="text-xs text-warning">{t("vendors.subPaused")}</span>}
              <PauseAction {...controls} row={row} />
            </div>}
            {expanded && <SubscriptionDecision key={[a.id, a.revision, sub.revision].join("/")} account={a} decision={sub}
              refresh={refresh} blocked={false} />}
          </li>
        })}
      </ul>
    </>}
  </div>
}
