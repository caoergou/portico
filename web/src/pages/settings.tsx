import * as React from "react"
import { PlusIcon } from "lucide-react"
import { Heading } from "@/components/heading"
import { PortalEmpty, PortalErrorView, PortalLoading, PortalPage, PortalRefreshing, PortalTabs, type PortalTabItem } from "@/components/portal"
import { usePanelAddress, usePanelRows } from "@/components/side-panel"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { inboxReturnFrom, withInboxReturn } from "@/lib/inbox-return"
import { useAddressValue } from "@/lib/list-query"
import type { PageProps } from "./index"
import { useSetting } from "./settings/data"
import { newProxy, ProxyPanel } from "./settings/editor"
import {
  guardrailHasUnsaved,
  guardrailsPath,
  GuardrailsSection,
  validGuardrailPolicy,
  type GuardrailConflict,
  type GuardrailEdited,
  type GuardrailPolicy,
} from "./settings/guardrails"
import { Instance, type CurrencyDraft } from "./settings/instance"
import { LeaveQuestion, useLeaveQuestion } from "./settings/leave"
import { inventory, proxyPath, type Inventory } from "./settings/proxy"

const settingsTabs = ["instance", "guardrails", "proxies"] as const
type SettingsTab = (typeof settingsTabs)[number]

function parseSettingsTab(raw: string | null): SettingsTab {
  return settingsTabs.find((t) => t === raw) ?? "instance"
}

export default function Settings({ hash }: Partial<PageProps>) {
  const { t } = useI18n()
  const rawQuery = hash !== undefined ? (hash.split("?")[1] ?? "") : window.location.search.replace(/^\?/, "")
  const params = new URLSearchParams(rawQuery)
  const inboxBack = inboxReturnFrom(rawQuery)
  const urlTab = parseSettingsTab(params.get("tab"))
  const [activeTab, setTab] = useAddressValue(urlTab)

  const rows = useSetting<Inventory>(proxyPath, inventory)
  const guardrailPolicy = useSetting<GuardrailPolicy>(guardrailsPath, validGuardrailPolicy)
  const refreshing = activeTab === "guardrails" ? guardrailPolicy.refreshing : activeTab === "proxies" && rows.refreshing
  const [guardrailEdited, setGuardrailEdited] = React.useState<GuardrailEdited>()
  const [guardrailConflict, setGuardrailConflict] = React.useState<GuardrailConflict>()
  const [currencyDraft, setCurrencyDraft] = React.useState<CurrencyDraft>()
  const [proxyUnsaved, setProxyUnsaved] = React.useState(false)
  const [notice, setNotice] = React.useState<"settings.saved" | "settings.deleted">()
  const add = React.useRef<HTMLButtonElement>(null)
  const scroller = React.useRef<HTMLDivElement>(null)
  // The built-in system and direct modes are not proxies an administrator added; providers choose them directly.
  const proxies = rows.data?.proxies.filter(p => !p.read_only)

  function switchTab(nextId: string) {
    const next = parseSettingsTab(nextId)
    setTab(next)
    const base = next === "instance" ? "/settings" : `/settings?tab=${next}`
    const dest = inboxBack ? withInboxReturn(base) : base
    if (typeof window !== "undefined" && window.history?.pushState && window.location.pathname + window.location.search !== dest) {
      window.history.pushState(null, "", dest)
      window.dispatchEvent(new PopStateEvent("popstate"))
    }
  }

  const guardrailUnsaved = !!guardrailConflict || guardrailHasUnsaved(guardrailPolicy.data, guardrailEdited, t)
  const question = useLeaveQuestion([
    ...(currencyDraft ? [t("settings.currency")] : []),
    ...(guardrailUnsaved ? [t("settings.tab.guardrails")] : []),
    ...(proxyUnsaved ? [t("settings.tab.proxies")] : []),
  ])
  const { ask: askToLeave } = question
  const ask = React.useCallback((go: () => void) => askToLeave(go, [t("settings.tab.proxies")]), [askToLeave, t])
  const panel = usePanelAddress("proxy", { scroller, ready: !!rows.data, ask: proxyUnsaved ? ask : undefined })
  const proxyRows = usePanelRows(proxies?.map(p => p.id) ?? [], panel)
  function open(id: string) {
    setNotice(undefined)
    panel.select(id)
  }
  const unsavedBadge = (id: SettingsTab) => <Badge variant="warning" className="px-1.5 py-0 text-xs" data-testid={`${id}-tab-unsaved`}>{t("settings.kind.unsaved")}</Badge>
  const tabs: PortalTabItem[] = [
    { id: "instance", label: t("settings.tab.instance"), badge: currencyDraft && unsavedBadge("instance") },
    { id: "guardrails", label: t("settings.tab.guardrails"), badge: guardrailUnsaved && unsavedBadge("guardrails") },
    { id: "proxies", label: t("settings.tab.proxies"), count: proxies?.length || undefined },
  ]

  const proxiesSection = (
    <section>
      <div className="mb-3 flex flex-wrap items-center justify-between gap-2">
        <div className="min-w-0">
          <Heading level={2}>{t("settings.proxies")}</Heading>
          <p className="mt-0.5 text-muted-foreground">{t("settings.proxiesHint")}</p>
        </div>
        <Button ref={add} variant="outline" aria-haspopup="dialog" disabled={!rows.data} onClick={() => open(newProxy)}>
          <PlusIcon />{t("settings.add")}
        </Button>
      </div>
      {notice && <p role="status" className="py-2 text-success">{t(notice)}</p>}
      <ProxyPanel panel={panel} proxies={rows} onUnsaved={setProxyUnsaved}
        // A deleted proxy has no row to return to.
        returnFocus={id => id === newProxy || notice === "settings.deleted" ? add.current : proxyRows.find(id)}
        done={message => { panel.close(); setNotice(message); rows.reload() }} />
      {rows.loading && !rows.data && <PortalLoading />}
      {rows.error && <PortalErrorView error={rows.error} retry={rows.reload} />}
      {proxies && !proxies.length && <PortalEmpty title={t("settings.noProxies")} />}
      {proxies?.map(p => (
        <Button key={p.id} type="button" variant="ghost" data-proxy-id={p.id} {...proxyRows.row(p.id)} onClick={() => open(p.id)}
          className={`grid h-auto min-h-11 w-full grid-cols-2 gap-2 rounded-none border-0 border-t border-border px-0 py-3 text-start font-normal whitespace-normal wrap-anywhere md:grid-cols-4 ${panel.id === p.id ? "bg-sidebar-accent!" : ""}`}>
          <strong className="font-semibold">{p.name}</strong>
          <code>{p.address && p.scheme + "://" + p.address}</code>
          <span className="text-muted-foreground">{!p.configured ? t("settings.notConfigured") : p.has_auth && t("settings.secured")}</span>
          <span className="text-end tabular-nums">{t("settings.refs", p.connections.length)}</span>
        </Button>
      ))}
    </section>
  )

  return (
    <PortalPage ref={scroller} title={t("nav.settings")} testId="settings-page"
      back={inboxBack ? { href: inboxBack, label: t("inbox.back") } : undefined}>
      <PortalTabs tabs={tabs} active={activeTab} onChange={switchTab} label={t("nav.settings")} />
      <div className="relative" aria-busy={refreshing}>
        {refreshing && <PortalRefreshing />}
        {activeTab === "instance" && <Instance currencyDraft={currencyDraft} onCurrencyDraft={setCurrencyDraft} />}
        {activeTab === "guardrails" && (
          <GuardrailsSection
            policyState={guardrailPolicy}
            defaultOpen
            collapsible={false}
            edited={guardrailEdited}
            onEditedChange={setGuardrailEdited}
            conflict={guardrailConflict}
            onConflictChange={setGuardrailConflict}
          />
        )}
        {activeTab === "proxies" && proxiesSection}
      </div>
      <LeaveQuestion {...question} />
    </PortalPage>
  )
}
