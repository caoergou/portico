import { Fragment, useEffect, useRef, useState } from "react"
import { ChevronRight, Layers } from "lucide-react"
import { useNow } from "@/components/time"
import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { PortalErrorView, PortalLoading, PortalPage, PortalTabs } from "@/components/portal"
import { useI18n } from "@/i18n"
import { hasPortalKey, useLastGood, usePortal } from "@/lib/portal"
import { INLINE_LINK } from "@/lib/inline-link"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { saveSetupContext } from "@/lib/setup-context"
import { usePageLeave } from "@/lib/use-page-leave"
import type { PageProps } from "@/pages"
import { validOwner, validPath, type Profile, type Key } from "./keys/data"
import { resources } from "./keys/resources"
import { Resources } from "./keys/tools"
import { DirectoryView, ReferenceContent } from "./reference/blocks"
import { ClientIcon, clients, compatible, names, required, type SetupClient } from "./reference/clients"
import { protocols, type Model } from "./reference/examples"
import { ModelField } from "./reference/fields"
import { switchSetupTab, useSetupChoice } from "./reference/navigation"
import { detectOS, osToPlatform, type OS } from "./reference/os-icons"
import { useCliManifest } from "@/lib/cli-manifest"
import { chooseClient, preferencesFrom, settings, setupQuery, success, validUsage, type ClaudeTiers, type Path, type Preferences, type Usage } from "./tools/presets"
import type { Computers } from "./tools/installer"
import { useIssuedKeys, type IssuedKeys } from "./tools/issued-keys"
import { Setup } from "./tools/manual"
import { groupedKeyOptions, type KeyOptionItem } from "./usage/data"

type ListedKey = Pick<Key, "id" | "name" | "prefix" | "expires_at">
type Listing = { keys: ListedKey[]; cli_computers?: number }
// Absent when the gateway cannot tell, which is not the same as none.
const signedInComputers = (data?: Listing) =>
  Number.isSafeInteger(data?.cli_computers) && data!.cli_computers! >= 0 ? data!.cli_computers : undefined
const validKeys = (data: Listing) => Array.isArray(data?.keys) && data.keys.every((k) =>
  validPath(k?.id) && (k.name === undefined || typeof k.name === "string") &&
  (k.prefix === undefined || typeof k.prefix === "string") &&
  (k.expires_at == null || Number.isFinite(Date.parse(k.expires_at))))

function ClaudeTierPanel({
  choices,
  tiers,
  overrides,
  onUpdate,
}: {
  choices: Model[]
  tiers: ClaudeTiers
  overrides?: Partial<ClaudeTiers>
  onUpdate: (next: Partial<ClaudeTiers>) => void
}) {
  const { t } = useI18n()
  const modelIds = choices.map((m) => m.id)
  const slots: { key: keyof ClaudeTiers; labelKey: "tools.tierOpus" | "tools.tierSonnet" | "tools.tierHaiku" | "tools.tierSubagent"; env: string }[] = [
    { key: "opus", labelKey: "tools.tierOpus", env: "ANTHROPIC_DEFAULT_OPUS_MODEL" },
    { key: "sonnet", labelKey: "tools.tierSonnet", env: "ANTHROPIC_DEFAULT_SONNET_MODEL" },
    { key: "haiku", labelKey: "tools.tierHaiku", env: "ANTHROPIC_DEFAULT_HAIKU_MODEL" },
    { key: "subagent", labelKey: "tools.tierSubagent", env: "CLAUDE_CODE_SUBAGENT_MODEL" },
  ]
  const allSame = tiers.opus === tiers.sonnet && tiers.sonnet === tiers.haiku && tiers.haiku === tiers.subagent
  const summaryText = allSame
    ? tiers.sonnet
    : tiers.subagent !== tiers.haiku
      ? t("tools.claudeTiersSummarySubagent", tiers.opus, tiers.sonnet, tiers.haiku, tiers.subagent)
      : t("tools.claudeTiersSummary", tiers.opus, tiers.sonnet, tiers.haiku)
  return (
    <details data-testid="claude-tier-summary" className="group rounded-lg border px-3 py-2 text-xs">
      <summary className="flex min-h-7 cursor-pointer list-none flex-wrap items-center justify-between gap-2 font-medium text-foreground">
        <span className="inline-flex items-center gap-1.5">
          <ChevronRight className="size-3.5 shrink-0 text-muted-foreground transition-transform group-open:rotate-90" />
          <Layers className="size-3.5 text-muted-foreground" />
          <span>{t("tools.claudeTiersTitle")}</span>
        </span>
        <span className="font-mono font-normal text-muted-foreground">{summaryText}</span>
      </summary>
      <div className="mt-2.5 grid gap-2 border-t pt-2.5 md:grid-cols-2">
        {slots.map(({ key, labelKey, env }) => (
          <div key={key} className="flex min-w-0 flex-col gap-1 text-xs">
            <span className="flex flex-wrap items-center justify-between gap-1 text-muted-foreground">
              <span>{t(labelKey)}</span>
              <code className="font-mono text-muted-foreground">{env}</code>
            </span>
            <Select value={tiers[key]} onValueChange={(id) => onUpdate({ ...overrides, [key]: id })}>
              <SelectTrigger aria-label={t(labelKey)} className="w-full font-mono"><SelectValue>{tiers[key]}</SelectValue></SelectTrigger>
              <SelectContent>{modelIds.map((id) => <SelectItem key={id} value={id}>{id}</SelectItem>)}</SelectContent>
            </Select>
          </div>
        ))}
      </div>
    </details>
  )
}

// Addresses an administrator who can add a model on the Providers page.
function AdminUnsupported({ client, protocol }: { client: string; protocol: string }) {
  const { t } = useI18n()
  const page = t("nav.vendors")
  // Split on the page placeholder so the page name stays a real link.
  const parts = t("tools.unsupportedAdmin", client, protocol, "\u0000").split("\u0000")
  return <>{parts.map((part, i) => <Fragment key={i}>{i > 0 && <a href="/vendors" className={INLINE_LINK}>{page}</a>}{part}</Fragment>)}</>
}

type ClientSetupProps = { base: string; models: Model[]; hash: string; user?: string; keyChoices?: KeyOptionItem[]; hasExistingKey?: boolean; keyUnknown?: boolean; computers?: Computers; issued?: IssuedKeys; canAdminister?: boolean; onKeyCreated?: () => void; onVerified?: () => void }
export function ClientSetup({ base, models, hash, user, keyChoices, hasExistingKey = false, keyUnknown, computers, issued: pageKeys, canAdminister = false, onKeyCreated, onVerified }: ClientSetupProps) {
  const { t } = useI18n()
  const query = new URLSearchParams(hash.split("?")[1])
  // Set by the page that allowed a sign-in. A reload does not start the check again.
  const [signedIn] = useState(() => query.get("check") === "1")
  useEffect(() => {
    if (!signedIn || !window.history?.replaceState || !window.location?.href) return
    const url = new URL(window.location.href)
    if (!url.searchParams.has("check")) return
    url.searchParams.delete("check")
    window.history.replaceState(window.history.state, "", url.pathname + url.search + url.hash)
  }, [signedIn])
  const history = usePortal<{ recent: Usage[] }>("/portal/api/usage?n=50", 0, validUsage)
  const manifest = useCliManifest()
  const ownKeys = useIssuedKeys()
  const issued = pageKeys ?? ownKeys
  const [chosen, choose] = useState<SetupClient>()
  const [saved, save] = useState<Partial<Record<SetupClient, Preferences>>>({})
  const recent = history.data?.recent ?? []
  const client = chosen ?? chooseClient(models, query, recent)
  const initial = preferencesFrom(query)
  const [inheritedModel, setInheritedModel] = useState(initial.model)
  const prefs = saved[client] ?? { ...initial, model: inheritedModel }
  const detectedOs = detectOS(typeof navigator !== "undefined" ? navigator.userAgent : "")
  const selectedOs: OS = prefs.os ?? (
    prefs.platform === "windows"
      ? "windows"
      : prefs.platform === "unix"
        ? (detectedOs === "windows" ? "linux" : detectedOs)
        : detectedOs
  )
  const effectivePrefs: Preferences = { ...prefs, os: selectedOs, platform: osToPlatform(selectedOs) }
  const selection = settings(client, models, effectivePrefs, osToPlatform(selectedOs), base)
  const seen = (path: Path) => {
    history.reload()
    // The installer can issue its own key. A local copy already refreshed the list.
    if (path !== "manual") onVerified?.()
    else issued.markUsed(client)
  }
  const persistContext = (nextClient: SetupClient, nextPrefs: Preferences, nextModel?: string) => {
    saveSetupContext(new URLSearchParams(setupQuery(nextClient, {
      model: nextModel,
      os: nextPrefs.os ?? selectedOs,
      claudeTiers: nextPrefs.claudeTiers,
    })), user)
  }
  const update = (value: Preferences) => {
    const nextPrefs = { ...prefs, ...saved[client], ...value }
    choose(client)
    save((old) => ({ ...old, [client]: nextPrefs }))
    persistContext(client, nextPrefs, nextPrefs.model || model)
  }
  const usedBefore = (id: SetupClient) => hasExistingKey && recent.some((row) => success(row, id))
  const config = selection?.config
  const model = config?.model ?? prefs.model
  useSetupChoice(model, required[client], client)
  const switchClient = (next: SetupClient) => {
    // Keep explicit links pinned even when incompatible. A fresh wizard
    // can still use the next client’s default when no model is shared.
    const carry = initial.model || !selection || compatible(next, selection.selected)
    const nextModel = carry ? model : ""
    setInheritedModel(nextModel)
    choose(next)
    const nextPrefs = saved[next] ?? { ...initial, model: nextModel }
    const nextOs = nextPrefs.os ?? selectedOs
    const resolvedModel = nextPrefs.model || nextModel || settings(next, models, { ...nextPrefs, model: nextModel, os: nextOs, platform: osToPlatform(nextOs) }, osToPlatform(nextOs), base)?.config.model
    persistContext(next, nextPrefs, resolvedModel)
  }
  const alternatives = !selection && prefs.model ? models.filter(m => compatible(client, m)) : []
  return (
    <section className="space-y-4">
      <Heading level={2}>1. {t("tools.client")}</Heading>
      <ToggleGroup
        type="single"
        variant="outline"
        spacing={2}
        value={client}
        onValueChange={(id) => { if (id) switchClient(id as SetupClient) }}
        onKeyDown={(e) => selectOnArrow(e.currentTarget, clients, client, e.key, switchClient)}
        className="w-full flex-wrap"
        aria-label={t("tools.client")}
      >
        {clients.map((id) => (
          <ToggleGroupItem key={id} value={id} data-client-pick={id} data-compatible={models.some((m) => compatible(id, m))}
            className="gap-2 px-3 aria-checked:bg-sidebar-accent aria-checked:text-primary">
            <ClientIcon client={id} />
            <span>{names[id]}</span>
            {usedBefore(id) && <span className="text-xs text-muted-foreground">{t("tools.usedBefore")}</span>}
          </ToggleGroupItem>
        ))}
      </ToggleGroup>
      {history.error && <PortalErrorView error={history.error} retry={history.reload} />}
      {selection && config ? <>
        <Heading level={2} className="flex items-center gap-2 border-t pt-4">
          2. {t("tools.setup", names[client])}
        </Heading>
        <Setup
          key={client}
          config={config}
          options={<>
            <ModelField key={client} label={t("tools.model")} models={selection.choices} selected={selection.selected} onChange={(model) => update({ model })} />
            {client === "claude" && config.claudeTiers && (
              <ClaudeTierPanel
                choices={selection.choices}
                tiers={config.claudeTiers}
                overrides={prefs.claudeTiers}
                onUpdate={(claudeTiers) => update({ claudeTiers })}
              />
            )}
            {(client === "opencode" || client === "pi" || client === "dsh") && selection.choices.length > 1 && (
              <p className="flex items-center gap-2 text-xs text-muted-foreground">
                <Layers className="size-3.5 shrink-0" />
                <span>{t("tools.multiModelRegistered", selection.choices.length, names[client])}</span>
              </p>
            )}
          </>}
          models={models}
          prefs={prefs}
          update={update}
          seen={seen}
          onCopyContext={() => persistContext(client, prefs, model)}
          manifest={manifest}
          computers={computers}
          keyChoices={keyChoices}
          hasExistingKey={hasExistingKey}
          keyUnknown={keyUnknown}
          autoCheck={signedIn && !chosen}
          onKeyCreated={onKeyCreated}
          issued={issued}
        />
      </> : prefs.model ? (
        <div className="space-y-3 border-t pt-4">
          <p role="status">{t("connect.modelUnavailable", prefs.model, names[client])}</p>
          {alternatives.length > 0 && (
            <Select key={client} value="" onValueChange={model => { if (model) update({ model }) }}>
              <SelectTrigger aria-label={t("tools.model")} className="w-full"><SelectValue placeholder={t("tools.model")} /></SelectTrigger>
              <SelectContent>{alternatives.map(m => <SelectItem key={m.id} value={m.id}>{m.id}</SelectItem>)}</SelectContent>
            </Select>
          )}
          <Button variant="link" className="px-0" asChild><a href="/connect">{t("reference.models")}</a></Button>
        </div>
      ) : (
        <p className="border-t pt-4">
          {canAdminister
            ? <AdminUnsupported client={names[client]} protocol={protocols[required[client]].name} />
            : t("tools.unsupported", names[client], protocols[required[client]].name)}
        </p>
      )}
    </section>
  )
}

export default function ToolsPage({ hash }: PageProps) {
  const { t } = useI18n()
  const params = new URLSearchParams(hash.split("?")[1])
  const requestedTab = params.get("tab")
  // Links made for the former API entry now open the API reference.
  const chosen = requestedTab === "api" || params.get("client") === "curl" ? "api" : requestedTab === "mcp" ? "mcp" : "wizard"
  const scroller = useRef<HTMLDivElement>(null)
  const [keyCreated, setKeyCreated] = useState(false)
  const [keyRefresh, setKeyRefresh] = useState(0)
  // The shell already holds this profile. Show the MCP and skills tab only when the
  // installation serves them and at least one is available to this member.
  const mcpProfile = usePortal<Profile & { capability_hub?: boolean; can_administer?: boolean }>("/portal/api/me", 0, validOwner)
  const hub = mcpProfile.data?.capability_hub === true && !!resources(mcpProfile.data.capabilities)?.length
  // A personal key keeps its owner's role for data calls but cannot administer.
  const canAdminister = mcpProfile.data?.can_administer === true
  const tab = chosen === "mcp" && mcpProfile.data && !hub ? "wizard" : chosen
  const bearer = hasPortalKey()
  const now = useNow()
  const keys = usePortal<Listing>(bearer || tab !== "wizard" ? null : "/portal/api/keys", 0, validKeys)
  const { reload: reloadKeys } = keys
  useEffect(() => {
    if (keyRefresh > 0 && !bearer && tab === "wizard") reloadKeys()
  }, [keyRefresh, bearer, tab, reloadKeys])
  const active = keys.data?.keys.filter((k) => !k.expires_at || Date.parse(k.expires_at) > now)
  const current = mcpProfile.data?.principal
  const listed = bearer && validPath(current?.key_id)
    ? [{ id: current.key_id, name: current.key_name ?? "" }]
    : active
  const keyChoices = groupedKeyOptions(listed, [], "", t("usage.key_unnamed")).active
  const hasExistingKey = bearer || keyCreated || !!active?.length
  const listing = useLastGood(keys)
  const computers = { count: signedInComputers(listing), loading: keys.loading && !listing }
  // The sidebar has this link too, but a phone hides it from somebody who starts here.
  const [newcomer, setNewcomer] = useState<boolean>()
  if (newcomer === undefined && listing) setNewcomer(!listing.keys.length)
  const user = mcpProfile.data?.principal.user
  const issued = useIssuedKeys({ user })
  const [editingTool, setEditingTool] = useState(false)
  // With a draft open the panel asks about both losses, in either order of arrival.
  usePageLeave("member-connect", issued.unsaved && !editingTool ? go => { if (window.confirm(t("tools.leaveKey"))) go() } : undefined)
  return (
    <PortalPage ref={scroller} title={t("nav.member-connect")} testId="tools-page"
      actions={newcomer && <Button asChild variant="link" className="px-0"><a href="/connect">{t("tools.modelsFirst")}</a></Button>}>
      <PortalTabs
        tabs={[
          { id: "wizard", label: t("tools.tab_wizard") },
          ...(hub ? [{ id: "mcp", label: t("tools.tab_mcp") }] : []),
          { id: "api", label: t("tools.tab_api") },
        ]}
        active={tab}
        onChange={(id) => { if (id !== tab) switchSetupTab(id) }}
        label={t("tools.tabs_label")}
      />
      {tab === "mcp" ? (
        mcpProfile.error ? (
          <PortalErrorView error={mcpProfile.error} retry={mcpProfile.reload} />
        ) : !mcpProfile.data ? (
          <PortalLoading />
        ) : (
          <Resources
            page="member-connect"
            search={params.toString()}
            scroller={scroller}
            profile={mcpProfile.data}
            refresh={mcpProfile.reload}
            wizard={{ count: issued.unsavedCount, pending: issued.pending, onDraft: setEditingTool }}
            showEmpty
          />
        )
      ) : (
        <DirectoryView showAddress={tab === "api"}>{(base, models) => tab === "api" ? (
          <ReferenceContent key={hash} base={base} models={models} query={params} />
        ) : (
          <>
            {keys.error && <PortalErrorView error={keys.error} retry={keys.reload} />}
            {models.length > 0 && (
              <ClientSetup
                key={hash}
                hash={hash}
                base={base}
                models={models}
                user={user}
                issued={issued}
                computers={computers}
                keyChoices={keyChoices}
                hasExistingKey={hasExistingKey}
                keyUnknown={!hasExistingKey && (!!keys.error || keys.loading)}
                canAdminister={canAdminister}
                onKeyCreated={() => {
                  setKeyCreated(true)
                  setKeyRefresh((n) => n + 1)
                }}
                onVerified={() => setKeyRefresh((n) => n + 1)}
              />
            )}
          </>
        )}</DirectoryView>
      )}
    </PortalPage>
  )
}
