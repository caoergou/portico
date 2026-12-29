import { useEffect, useRef, useState, type ReactNode } from "react"
import { ChevronRight } from "lucide-react"
import { Button } from "@/components/ui/button"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useI18n } from "@/i18n"
import { cliAvailable, type ManifestQuery } from "@/lib/cli-manifest"
import { useTime } from "@/lib/time-zone"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { hasPortalKey, portalJSON } from "@/lib/portal"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { CopyValue, copyText } from "../reference/blocks"
import { osToPlatform } from "../reference/os-icons"
import { names } from "../reference/clients"
import type { Model } from "../reference/examples"
import type { KeyOptionItem } from "../usage/data"
import type { IssuedKeys } from "./issued-keys"
import { SetupTool, Verification, type Computers } from "./installer"
import { OsToggle } from "./os-toggle"
import { configPath, defaultSetupPath, keyCommand, keyPath, manual, setupOptions, toolClients, type Config, type Path, type Preferences } from "./presets"
import { useWrite } from "./use-write"

function Agent({ config, watch, onCopyContext }: { config: Config; watch: () => void; onCopyContext?: () => void }) {
  const { t } = useI18n()
  const { client, base } = config
  const guideUrl = base.replace(/\/+$/, "") + "/connect/agent.md"
  const clientName = names[client]
  const options = setupOptions(config).flat().join(" ")
  const setupPrompt = options ? t("tools.agentPromptOptions", guideUrl, clientName, options) : t("tools.agentPrompt", guideUrl, clientName)
  const undoPrompt = t("tools.agentUndoPrompt", guideUrl, clientName)
  return <div className="space-y-3">
    <p>{t("tools.agentIntro")}</p>
    <CopyValue primary value={setupPrompt} label={t("tools.agenthint")} onCopy={() => { onCopyContext?.(); watch() }} />
    <p className="text-sm text-muted-foreground">{t("tools.agentSummary")}</p>
    <CopyValue value={undoPrompt} label={t("tools.agentUndoLabel")} />
  </div>
}

function Manual({ config, watch, stop, onCopyContext, onKeyCreated, hasExistingKey, keyUnknown, issued }: {
  config: Config; watch: () => void; stop: () => void; onCopyContext?: () => void; onKeyCreated?: () => void; hasExistingKey: boolean; keyUnknown?: boolean; issued: IssuedKeys
}) {
  const { t } = useI18n()
  const time = useTime()
  const { client, platform } = config
  const portalHasKey = hasPortalKey()
  const asked = issued.asked === client
  const creating = asked && issued.pending
  const error = asked && issued.error
  const key = issued.keyFor(client)?.text
  const clipboard = useWrite<boolean>()
  // Another system, model or way unmounts this part. The key stays, also a copied one: the
  // template without it would take its place on the clipboard.
  const mounted = useRef(false)
  useEffect(() => {
    mounted.current = true
    return () => { mounted.current = false }
  }, [])
  const blockLabel = configPath(config) || names[client]
  const separate = !!keyPath(config)
  const ready = portalHasKey || hasExistingKey || !!key

  // Key creation succeeds independently of the clipboard. Only copy a single
  // destination, even on retry; the config file must never contain a command.
  const [commandCopied, setCommandCopied] = useState(false)
  function copyKey(key: string) {
    clipboard.run(() => copyText(separate ? keyCommand(config, key) : manual(config, key)), (ok) => {
      if (!ok) return
      onCopyContext?.()
      if (separate) setCommandCopied(true)
      else watch()
    })
  }

  function issue() {
    issued.issue(client, signal => portalJSON<{ key: string; meta?: { id?: string } }>("/portal/api/keys", {
      method: "POST",
      signal,
      body: { name: `${client}-${time.today()}` },
      validate: (d) => typeof d?.key === "string" && !!d.key.trim(),
    }), (key) => {
      onKeyCreated?.()
      if (mounted.current) copyKey(key)
    })
  }

  const createLabel = separate
    ? (ready ? "tools.newCommand" : "tools.createCommand")
    : (ready ? "tools.oneClickNew" : "tools.oneClick")
  const failed = clipboard.value === false || !!clipboard.error
  const commandLabel = (platform === "windows" ? "PowerShell" : "Shell (Bash / zsh)") + " · " + keyPath(config)
  const copyButton = key ? (
    <Button type="button" variant={failed || !clipboard.value ? "default" : "outline"} disabled={clipboard.pending}
      aria-label={failed ? t("tools.retryCopy") : t("reference.copy", separate ? commandLabel : blockLabel)}
      onClick={() => copyKey(key)}>
      {failed ? t("tools.retryCopy") : t("reference.button")}
    </Button>
  ) : ready ? undefined : false
  const preview = (label: string) => ready ? label : t("tools.preview", label)
  const create = <Button type="button" variant={ready ? "outline" : "default"}
    data-testid="tools-one-click-setup" disabled={issued.pending} onClick={issue}>
    {creating ? t("tools.oneClickBusy") : t(createLabel)}
  </Button>
  const canCheck = ready && !creating && (!key || clipboard.value)
  const nextIsConfig = !separate || commandCopied
  return (
    <div className="space-y-3">
      {!key && ready && <p className="text-muted-foreground">
        {t("tools.replaceKey", names[client])}
      </p>}
      {(!portalHasKey || key) && <div className="space-y-1.5">
        {key ? <>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <p role="status" className="text-sm">{clipboard.value
              ? t(separate ? "tools.commandCopied" : "tools.oneClickCopied")
              : t("tools.keyCreated")}<span className="block">{t("tools.keyOnce")}</span></p>
            <Button type="button" variant="outline" onClick={() => { clipboard.clear(); setCommandCopied(false); stop(); issued.forget(client) }}>
              {t("tools.hideKey")}
            </Button>
          </div>
          {failed && <p role="alert" className="text-warning">{t("tools.copyFailed")}</p>}
        </> : !keyUnknown && (ready ? (
          <details className="group/recover">
            <summary className="flex min-h-11 w-fit cursor-pointer list-none items-center gap-1 text-primary">
              {t("tools.lostKey")}<ChevronRight className="size-4 group-open/recover:rotate-90" />
            </summary>
            {create}
          </details>
        ) : create)}
        {!!error && <PortalErrorView error={error} message={t("tools.oneClickFailed")} />}
      </div>}
      <p className="text-sm">{t(`tools.${client}`)}</p>
      {separate && <CopyValue key={key ? "command" : "example-command"} label={preview(commandLabel)}
        value={keyCommand(config, key)} primary={!!canCheck && !nextIsConfig} copyButton={copyButton}
        onCopy={() => { setCommandCopied(true); onCopyContext?.() }} />}
      <CopyValue key={key ? "config" : "example-config"} primary={!!canCheck && nextIsConfig} label={separate ? blockLabel : preview(blockLabel)}
        value={manual(config, key)} copyButton={separate && ready ? undefined : copyButton}
        onCopy={() => { onCopyContext?.(); if (canCheck) watch() }} />
    </div>
  )
}

export function Setup({ config, models, prefs, update, seen, onCopyContext, manifest, computers, keyChoices, onKeyCreated, hasExistingKey = false, keyUnknown, autoCheck = false, issued, options }: {
  config: Config
  models: Model[]
  prefs: Preferences
  update: (value: Preferences) => void
  seen: (path: Path) => void
  onCopyContext?: () => void
  manifest?: ManifestQuery
  computers?: Computers
  keyChoices?: KeyOptionItem[]
  onKeyCreated?: () => void
  hasExistingKey?: boolean
  keyUnknown?: boolean
  options?: ReactNode
  /** Start the check for the first request without a click. */
  autoCheck?: boolean
  issued: IssuedKeys
}) {
  const { t } = useI18n()
  const os = config.os ?? (config.platform === "windows" ? "windows" : "linux")
  const targets = cliAvailable(manifest?.data) ? manifest?.data?.targets : []
  const supported = defaultSetupPath(config.client, os, targets) === "tool"
  const paths: Path[] = supported ? ["tool", "agent", "manual"] : ["manual"]
  const path = prefs.path && paths.includes(prefs.path) ? prefs.path : paths[0]
  const held = issued.keyFor(config.client)
  const issuedKey = path === "manual" ? held : undefined
  const choices = path === "manual" && !issuedKey ? keyChoices : undefined
  const context = JSON.stringify([config, path])
  const [checking, setChecking] = useState<string>()
  if (checking && checking !== context) setChecking(undefined)
  const watch = () => setChecking(context)
  const waiting = (manifest?.loading || manifest?.refreshing) && prefs.path !== "manual" && toolClients.includes(config.client)
  // The way is known only after the download list, and the check belongs to one way.
  const [auto, setAuto] = useState(autoCheck)
  if (auto && !waiting) {
    setAuto(false)
    setChecking(context)
  }
  const hasSystems = path !== "agent" && toolClients.includes(config.client)
  // Do not offer to issue a key and then switch to the installer mid-copy.
  if (waiting) return <PortalLoading />
  return (
    <>
      <details className="group/setup">
        <summary className="flex min-h-11 cursor-pointer list-none items-center justify-between gap-2 sm:justify-start sm:gap-4">
          <span className="flex min-w-0 flex-wrap items-center gap-x-2 text-muted-foreground">
            <span className="font-mono text-foreground">{config.model}</span>
            {hasSystems && <span>· {t(`tools.os.${os}`)}</span>}
            <span className={supported ? undefined : "max-sm:hidden"}>· {t(`tools.path.${path}`)}</span>
          </span>
          <span className="inline-flex min-h-11 shrink-0 items-center gap-1 font-medium text-primary">
            {t("tools.change")}<ChevronRight className="size-4 group-open/setup:rotate-90" />
          </span>
        </summary>
        <div className="space-y-4 pb-2">
          {options}
          {hasSystems && <OsToggle value={os} onChange={(next) => update({ os: next, platform: osToPlatform(next) })} />}
          {supported && <ToggleGroup
            type="single"
            variant="outline"
            value={path}
            onValueChange={(v) => { if (v) update({ path: v as Path }) }}
            onKeyDown={(e) => selectOnArrow(e.currentTarget, paths, path, e.key, (v) => update({ path: v }))}
            aria-label={t("tools.paths")}
            className="grid w-full grid-cols-3 items-stretch"
          >
            {paths.map((id) => (
              <ToggleGroupItem key={id} value={id} className="h-auto min-h-11 min-w-0 px-2 py-1 whitespace-normal max-sm:leading-4 aria-checked:bg-sidebar-accent aria-checked:text-primary">
                {t(`tools.path.${id}`)}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>}
        </div>
      </details>
      {path !== "manual" && held && <p role="status" className="text-sm">{t("tools.keyWaiting")}<span className="block">{t("tools.keyOnce")}</span></p>}
      {path === "tool" && <SetupTool config={config} os={os} prefs={prefs} watch={watch} onCopyContext={onCopyContext} manifest={manifest} computers={computers} />}
      {path === "agent" && <Agent config={config} watch={watch} onCopyContext={onCopyContext} />}
      {path === "manual" && <Manual key={context} config={config} watch={watch} stop={() => setChecking(undefined)} onCopyContext={onCopyContext}
        onKeyCreated={onKeyCreated} hasExistingKey={hasExistingKey} keyUnknown={keyUnknown} issued={issued} />}
      {!(path === "manual" && keyUnknown && !issuedKey) && <Verification key={JSON.stringify([context, issuedKey?.id])} keyId={issuedKey?.id} choices={choices}
        observeOnly={path !== "manual" || (!!issuedKey && !issuedKey.id)} client={config.client} model={config.model} models={models}
        active={checking === context} setActive={(active) => setChecking(active ? context : undefined)} onSuccess={() => seen(path)} />}
    </>
  )
}
