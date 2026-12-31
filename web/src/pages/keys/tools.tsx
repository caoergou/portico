import { useLayoutEffect, useRef, useState, type RefObject } from "react"
import { Heading } from "@/components/heading"
import { Pager, PortalEmpty, PortalErrorView, SearchBox } from "@/components/portal"
import { neighbors, SidePanel, usePanelAddress, usePanelRows } from "@/components/side-panel"
import { Button, buttonVariants } from "@/components/ui/button"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useI18n } from "@/i18n"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { cn } from "@/lib/utils"
import { useDebounced } from "@/lib/portal"
import { LeaveQuestion, useLeaveQuestion } from "../settings/leave"
import { CopyValue } from "../reference/blocks"
import { names } from "../reference/clients"
import { gateway } from "../reference/examples"
import { Details } from "./details"
import { ResourceDisclosure } from "./resource-disclosure"
import { canUseMCP, mcpClients, mcpSetup, resources, skillInstall, status, type Resource } from "./resources"
import type { Profile } from "./data"
import type { ServiceRequestState } from "./managed-services"

function Setup({ items, base }: { items: Resource[]; base: string }) {
  const { t } = useI18n()
  const [client, choose] = useState<typeof mcpClients[number]>("claude")
  return (
    <div>
      {items.some(canUseMCP) && <ResourceDisclosure label={t("keys.mcpSetup")}>
        <div className="space-y-3 pb-4">
          {base.startsWith("http://") && <p className="text-warning">{t("reference.http")}</p>}
          <p className="text-muted-foreground">{t("keys.mcpHelp")}</p>
          <ToggleGroup type="single" spacing={1} aria-label={t("keys.client")} className="flex-wrap" value={client}
            onKeyDown={(e) => selectOnArrow(e.currentTarget, mcpClients, client, e.key, choose)}
            onValueChange={(v) => { if (v) choose(v as typeof client) }}>
            {mcpClients.map((id) => <ToggleGroupItem value={id} key={id}>{names[id]}</ToggleGroupItem>)}
          </ToggleGroup>
          <CopyValue key={client} value={mcpSetup(base, client)} label={names[client]} />
        </div>
      </ResourceDisclosure>}
      {items.some((item) => item.kind === "skill" && item.available && item.entitled) && <ResourceDisclosure label={t("keys.skillSetup")}>
        <div className="space-y-3 pb-4">
          {base.startsWith("http://") && <p className="text-warning">{t("reference.http")}</p>}
          <p className="text-muted-foreground">{t("keys.skillHelp")}</p>
          <CopyValue value={skillInstall(base)} label="cURL" />
        </div>
      </ResourceDisclosure>}
    </div>
  )
}

type Props = {
  profile?: Profile; refresh: () => void; page: "member-tools" | "member-connect"
  /** The query of the address, with the open tool. */
  search: string
  scroller?: RefObject<HTMLElement | null>
  showEmpty?: boolean
  request?: ServiceRequestState
  onTrial?: (dirty: boolean) => void
  wizard?: { count: number; pending: boolean; onDraft: (dirty: boolean) => void }
}
export function Resources({ profile, refresh, page: owner, search, scroller, showEmpty = false, request, onTrial, wizard }: Props) {
  const { t } = useI18n()
  const [draft, setDraft] = useState<{ id: string; title: string; form: string; plugin: string }>()
  // A failed profile refresh removes the forms. Keep only the member's trial
  // input for a retry, never the token, the result or an old permission.
  const [trial, setTrial] = useState<Pick<Resource, "id" | "name"> & { text: string }>()
  const trialName = trial?.text.trim() ? trial.name : undefined
  const unsaved = trialName ?? draft?.title
  const onWizardDraft = wizard?.onDraft
  useLayoutEffect(() => {
    onTrial?.(!!trialName)
    onWizardDraft?.(!!unsaved)
    return () => { onTrial?.(false); onWizardDraft?.(false) }
  }, [onTrial, trialName, onWizardDraft, unsaved])
  const question = useLeaveQuestion(unsaved ? [unsaved] : [], owner)
  const panel = usePanelAddress("open", { search, scroller, ready: !!profile, keepField: !showEmpty,
    ask: unsaved ? go => question.ask(go, [unsaved]) : undefined })
  const selected = panel.id
  const [drafted, setDrafted] = useState(selected)
  if (drafted !== selected) {
    setDrafted(selected)
    setDraft(undefined)
    setTrial(undefined)
  }
  const [term, setTerm] = useState("")
  const [page, setPage] = useState(0)
  const heading = useRef<HTMLHeadingElement>(null)
  const query = useDebounced(term.trim().toLowerCase())
  const items = profile ? resources(profile.capabilities) : []
  const name = (r: Resource) => r.kind !== "tool" ? r.name :
    r.name === "web-search" ? t("keys.search") : r.name === "image-generation" ? t("keys.image") : r.name
  const filtered = (items ?? []).filter((r) => name(r).toLowerCase().includes(query))
  const index = Math.min(page, Math.max(0, Math.ceil(filtered.length / 50) - 1))
  const shown = filtered.slice(index * 50, index * 50 + 50)
  const ids = shown.map((r) => r.id)
  const rows = usePanelRows(ids, panel)
  // An old link names the plugin. It may now point to a different tool.
  const current = selected
    ? items?.find((r) => r.id === selected) ?? items?.find((r) => r.plugin === selected && selected !== "managed")
    : undefined
  if (draft && (!current || current.id !== draft.id || status(current) !== draft.form ||
    (draft.form === "account" && current.plugin !== draft.plugin))) setDraft(undefined)
  // A tool's plugin lists the current vendors, not the identity of the tool.
  if (profile && trial && (!current?.available || !current.entitled || current.kind !== "tool" ||
    current.id !== trial.id || current.name !== trial.name)) setTrial(undefined)

  function trialDescription(search: boolean) {
    if (!profile) return t(search ? "keys.retrySearch" : "keys.retryImage", t("settings.leaveStay"), t("shell.retry"))
    return search ? t(draft ? "keys.loseSearchToken" : "keys.loseSearch")
      : t(draft ? "keys.loseImageToken" : "keys.loseImage")
  }
  function leaveMessage() {
    // Tab switches and panel steps keep the wizard's key and any service request.
    const leavingPage = !question.leave?.lost
    let description = trialName ? trialDescription(trialName === "web-search") : undefined
    if (leavingPage && unsaved && wizard && (wizard.count || wizard.pending)) {
      description ??= t(draft?.form === "access" ? "tools.loseReason" : "tools.loseToken")
      if (wizard.pending) description = t(wizard.count ? "tools.anotherKeyPending" : "tools.keyPending", description)
      if (wizard.count > 1) description = t("tools.loseKeys", description, wizard.count)
      else if (wizard.count) description = t("tools.loseKey", description)
      return {
        title: t("tools.leaveSetup"),
        description,
        discard: t(wizard.count > 1 ? "tools.savedAllLeave" : wizard.count ? "tools.savedLeave" : "tools.discardLeave"),
      }
    }
    if (!description) return
    if (leavingPage && request) description = t(request === "pending" ? "keys.sendingRequest" : "keys.losePurpose", description)
    return { title: t("keys.discardInput"), description }
  }
  const leave = <LeaveQuestion {...question} message={leaveMessage()} />
  if (!profile) return leave
  if (!items) return <PortalErrorView error={null} retry={refresh} />
  if (!items.length && !selected && !showEmpty) return null
  const base = gateway(profile.public_url)
  const statusText = (r: Resource, inPanel = false) => {
    const state = status(r)
    // The whole row opens the form. Keep it a single focus target.
    if (state === "account" || state === "access") {
      return inPanel ? null : <span className={cn(buttonVariants({ variant: "outline", size: "sm" }), "border-control dark:border-control")}>
        {t(`keys.${state}`)}
      </span>
    }
    const color = state === "ready" || state === "saved" ? "bg-success" : state === "pending" ? "bg-warning" : "bg-muted-foreground"
    return <span className="flex shrink-0 items-center gap-1.5 text-xs text-muted-foreground">
      <span className={`size-1.5 rounded-full ${color}`} />{t(`keys.${state}`)}
    </span>
  }
  return (
    <section className="space-y-3 pt-2">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <Heading level={2} ref={heading} tabIndex={-1}>{t("keys.resources")}</Heading>
        {items.length > 5 && <SearchBox label={t("keys.filterTools")} value={term} onChange={(v) => { setTerm(v); setPage(0) }} />}
      </div>
      {!filtered.length && <PortalEmpty title={t(items.length ? "keys.noneTools" : "keys.noneGranted")} />}
      <ul className="divide-y">
        {shown.map((item) => (
          <li key={item.id}>
            <Button variant="ghost" data-tool={item.id} data-row-main="" className={cn("h-auto w-full justify-start gap-3 rounded-none px-0 py-3 text-left font-normal whitespace-normal", item === current && "bg-sidebar-accent!")}
              {...rows.row(item.id)} aria-expanded={current?.id === item.id}>
              <span className="min-w-0 grow">
                <span data-row-title="" className="block font-semibold wrap-anywhere">{name(item)}</span>
                <span className="text-xs text-muted-foreground">{t(`keys.${item.kind}`)}</span>
              </span>
              {statusText(item)}
            </Button>
          </li>
        ))}
      </ul>
      <Pager page={index} total={filtered.length} size={50} onPage={setPage} />
      {base ? <Setup items={items} base={base} /> : <p className="text-warning">{t("keys.setupError")}</p>}
      <SidePanel panel={panel} kind="record" title={current ? name(current) : t("keys.resources")} description={current ? t(`keys.${status(current)}`) : selected}
        returnFocus={(id) => rows.find(current?.id ?? id) ?? heading.current}
        navigation={neighbors(ids, current?.id ?? "", t("keys.prevTool"), t("keys.nextTool"))}>
        {current ? <div className="space-y-4">
          {statusText(current, true)}
          <Details key={current.id} item={current} refresh={refresh}
            onDraft={(on) => setDraft(on ? { id: current.id, title: name(current), form: status(current), plugin: current.plugin } : undefined)}
            trial={{
              text: trial?.text ?? "",
              onChange: (text) => setTrial(text ? { id: current.id, name: current.name, text } : undefined),
            }} />
        </div> : <p>{t("keys.missing")}</p>}
      </SidePanel>
      {leave}
    </section>
  )
}
