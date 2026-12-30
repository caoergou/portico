import { demoVersion } from "@/lib/demo-version"
import { useEffect, useEffectEvent, useRef, useState, type RefObject } from "react"
import { Heading } from "@/components/heading"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Button } from "@/components/ui/button"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Time } from "@/components/time"
import { clientName, unknownClient } from "@/lib/client-name"
import { useI18n } from "@/i18n"
import { cliAvailable, useCliManifest, type ManifestQuery } from "@/lib/cli-manifest"
import { portalJSON } from "@/lib/portal"
import type { KeyOptionItem } from "../usage/data"
import { installCommand } from "../cli/commands"
import { CommandLine } from "../reference/blocks"
import { names, type SetupClient } from "../reference/clients"
import type { Model } from "../reference/examples"
import type { OS } from "../reference/os-icons"
import {
  buildsFor,
  canVerifyClient,
  computerKeyName,
  verificationEvidence,
  setupCommand,
  setupQuery,
  toolClients,
  validUsage,
  verifiedModel,
  type Config,
  type Preferences,
  type Usage,
} from "./presets"

/** On how many computers the member is signed in. Without an answer nothing is claimed. */
export type Computers = { count?: number; loading: boolean }

export function SetupTool({ config, os, prefs, watch, onCopyContext, manifest: sharedManifest, computers }: {
  config: Config; os: OS; prefs: Preferences; watch: () => void; onCopyContext?: () => void; manifest?: ManifestQuery; computers?: Computers
}) {
  const { t } = useI18n()
  const fallbackManifest = useCliManifest(!sharedManifest)
  const manifest = sharedManifest ?? fallbackManifest
  if (!toolClients.includes(config.client)) return <p className="text-muted-foreground">{t("tools.toolUnsupported", names[config.client])}</p>
  if (manifest.error) return <PortalErrorView error={manifest.error} retry={manifest.reload} />
  if (manifest.loading || computers?.loading) return <PortalLoading />
  const command = setupCommand(config)
  if (!command || !cliAvailable(manifest.data) || !buildsFor(manifest.data?.targets ?? [], os).length) return <p className="rounded-lg rounded-ss-none border border-input p-3 text-muted-foreground">{t("tools.toolMissing")}</p>
  const copied = () => { onCopyContext?.(); watch() }
  const install = computers?.count === 0 && installCommand(config.base, os)
  if (install) return (
    <div className="space-y-4">
      <div className="space-y-2">
        <CommandLine primary key={install} label={t("cli.installLabel")} value={install} onCopy={copied} />
        <p className="text-muted-foreground">{t("cli.installHint")}</p>
      </div>
      <div className="space-y-2">
        <p>{t("tools.afterInstall", names[config.client])}</p>
        <CommandLine key={command} label={t("tools.runLabel")} value={command} onCopy={copied} />
      </div>
    </div>
  )
  const choices = setupQuery(config.client, { model: config.model, os, claudeTiers: prefs.claudeTiers })
  return (
    <div className="space-y-2">
      <CommandLine primary key={command} label={t("tools.runLabel")} value={command} onCopy={copied} />
      <p>
        <span className="text-muted-foreground">{t("tools.notInstalled")}</span>{" "}
        {/* Keep the choices in this entry too, so the browser's Back button restores them. */}
        <a className="text-primary hover:underline max-md:inline-flex max-md:items-center" href={"/cli" + choices}
          onClick={() => window.history.replaceState(null, "", "/connect/tools" + choices)}>{t("tools.installFirst")}</a>
      </p>
    </div>
  )
}

type Result = { match?: { time: string; request_id: string }; recent?: boolean; timeout?: boolean; error?: unknown }

export type ComputerLogin = { name: string; system: string; started_at: string; expires_at: string }

// The terminal collects its key after Allow. A name alone can also belong to a
// personal key or a previous login. Only the gateway knows which keys came from login.
async function computerKey(login: ComputerLogin, signal: AbortSignal) {
  type Computer = { name: string; system?: string; key_id: string; signed_in_at: string }
  const { computers } = await portalJSON<{ computers: Computer[] }>("/portal/api/sign-ins", {
    signal,
    validate: data => Array.isArray(data?.computers) && data.computers.every(c =>
      typeof c?.name === "string" && typeof c.key_id === "string" && !!c.key_id && Number.isFinite(Date.parse(c.signed_in_at))),
  })
  const matches = computers.filter(c => c.name === login.name && c.system === login.system &&
    Date.parse(c.signed_in_at) >= Date.parse(login.started_at) && Date.parse(c.signed_in_at) < Date.parse(login.expires_at))
  return matches.length === 1 ? matches[0].key_id : undefined
}

type VerificationProps = {
  client?: SetupClient; model?: string; computer?: ComputerLogin
  models: Model[]; keyId?: string; observeOnly?: boolean; onSuccess?: () => void
}

function usageQuery(keyId?: string, filters?: Record<string, string>) {
  const params = new URLSearchParams(filters)
  if (keyId) params.set("key", keyId)
  return params.size ? "?" + params : ""
}

function Watch({ client, model = "", computer, models, keyId, observeOnly, onSuccess, stop, retry, freshOnly, ignoredRef }: VerificationProps & {
  stop: () => void; retry: () => void; freshOnly: boolean; ignoredRef: RefObject<Set<string>>
}) {
  const { t } = useI18n()
  const [result, setResult] = useState<Result>()
  const [activity, setActivity] = useState<Usage>()
  const [startedChecking, setStartedChecking] = useState(false)
  const [earlier, setEarlier] = useState<Result["match"]>()
  const evidence = useEffectEvent((recent: Usage[], now: number, id?: string) =>
    verificationEvidence(recent, client, model, models, ignoredRef.current, now, id, computer && computerKeyName(computer.name)))
  const verified = useEffectEvent(() => onSuccess?.())
  const name = client ? names[client] : ""
  useEffect(() => {
    // The first read is the boundary, not the clipboard event. Show
    // earlier activity separately, and invite a new call only once ready.
    const pendingBefore = new Set<string>()
    const started = performance.now()
    const localStart = Date.now()
    let gatewayStart: number | undefined
    const controller = new AbortController()
    const { signal } = controller
    const ignored = ignoredRef.current
    let id = keyId
    let first = true
    let timer: number | undefined
    const timeout = window.setTimeout(() => { controller.abort(); setResult({ timeout: true }) }, 600000)
    async function check() {
      if (signal.aborted) return
      if (!document.hidden) {
        try {
          if (computer && !id) {
            id = await computerKey(computer, signal)
            if (signal.aborted) return
            if (!id) {
              setStartedChecking(true)
              timer = window.setTimeout(check, 4000)
              return
            }
          }
          const path = "/portal/api/usage" + usageQuery(id, { n: "20" })
          const { recent } = await portalJSON<{ recent: Usage[] }>(path, {
            onReadBoundary: (boundary) => { if (first) gatewayStart = boundary },
            signal, validate: (data) => validUsage(data) && data.recent.every((row) => typeof row.request_id === "string" && !!row.request_id),
          })
          if (signal.aborted) return
          const since = gatewayStart ?? localStart
          const needsNew = observeOnly || freshOnly
          // A proxy may strip both clock headers. After the initial snapshot
          // compare ledger times with each other, never with the browser.
          const now = gatewayStart === undefined && !first
            ? recent.reduce((latest, row) => Math.max(latest, Date.parse(row.time ?? "") || 0), 0)
            : since + (performance.now() - started)
          const before = (row: Usage) => {
            if (!needsNew) return false
            // Without a server clock, compare request IDs with the first
            // snapshot. A pending request may finish on the next read.
            if (!row.request_id || pendingBefore.has(row.request_id)) return true
            if (gatewayStart === undefined) return first
            return !row.time || Date.parse(row.time) < since
          }
          const { match, activity } = evidence(recent.filter((row) => !before(row)), now, id)
          if (needsNew && !match) {
            const prior = evidence(recent.filter(before), now, id).match
            if (prior) setEarlier(prior)
          }
          for (const row of recent) {
            if (!row.request_id || (id && row.key_id !== id)) continue
            if (row.status !== "pending") ignored.add(row.request_id)
            else if ((first && gatewayStart === undefined) || before(row)) pendingBefore.add(row.request_id)
          }
          if (first) setStartedChecking(true)
          if (match) {
            window.clearTimeout(timeout)
            const prior = !!keyId && (gatewayStart === undefined
              ? first || pendingBefore.has(match.request_id)
              : Date.parse(match.time) < gatewayStart)
            setResult({ match, recent: prior })
            if (!prior) verified()
            return
          }
          if (activity) setActivity(activity)
          first = false
        } catch (error) {
          window.clearTimeout(timeout)
          if (!signal.aborted) setResult({ error })
          return
        }
      }
      timer = window.setTimeout(check, 4000)
    }
    check()
    return () => { controller.abort(); window.clearTimeout(timer); window.clearTimeout(timeout) }
  }, [computer, freshOnly, ignoredRef, keyId, observeOnly])
  const source = activity?.client && !unknownClient(activity.client) && clientName(activity.client, t)
  const received = activity && verifiedModel(activity, models)
  const buttonLabel = !result ? "tools.stop"
    : result.timeout ? "tools.watchOn"
      : result.recent ? "tools.watchNew" : "shell.retry"
  return (
    <div className="space-y-2" role="status">
      {result?.error ? <PortalErrorView error={result.error} retry={retry} /> : <>
        {result?.match ? <>
          {!client ? <p className="text-success">{t("tools.computerSeen")}</p>
            : observeOnly ? <p>{t("tools.observed", name, model)}</p>
              : result.recent ? <p>{t("tools.previous", name, model)}</p>
                : <p className="text-success">{t("tools.verified", name, model)}</p>}
          <div className="flex flex-wrap items-center gap-x-3">
            <Time value={result.match.time} />
            <a className="text-primary hover:underline" href={"/usage" + usageQuery(keyId, { record: result.match.request_id })}>
              {t("usage.detail", result.match.request_id)}
            </a>
          </div>
        </> : result?.timeout ? <p>{t("tools.timeout")}</p> : <>
          {activity && <p className="text-muted-foreground">
            {source ? (received ? t("tools.activityModel", source, received) : t("tools.activity", source)) :
              <>{received && t("tools.sent", received)} {t("tools.unknownSource")}</>}
          </p>}
          {earlier && <p className="text-muted-foreground">
            {t("tools.beforeRead")}{" "}
            <a className="text-primary hover:underline" href={"/usage" + usageQuery(keyId, { record: earlier.request_id })}>
              {t("usage.detail", earlier.request_id)}
            </a>
          </p>}
          <p>{!startedChecking ? t("tools.starting") : client ? t("tools.waiting", name, model) : t("tools.waitingComputer")}</p>
        </>}
        {(client || !result?.match) && <Button variant="outline" onClick={result ? retry : stop}>{t(buttonLabel)}</Button>}
      </>}
    </div>
  )
}

export function Verification({ client, model = "", computer, models, keyId: issuedId, choices, observeOnly, active, setActive, onSuccess }: VerificationProps & {
  choices?: KeyOptionItem[]
  active: boolean; setActive: (active: boolean) => void
}) {
  const { t } = useI18n()
  const [attempt, setAttempt] = useState(0)
  const [freshOnly, setFreshOnly] = useState(false)
  const ignoredRef = useRef<Set<string>>(new Set())
  const [picked, pick] = useState("")
  // If the chosen key expires, wait for a new choice. Never transfer its check.
  const chooseKey = choices && choices.length > 0 && (choices.length > 1 || !!picked)
  const keyId = issuedId ?? (chooseKey ? choices.find((k) => k.id === picked)?.id : choices?.[0]?.id)
  const automatic = !demoVersion && (!client || canVerifyClient(client))
  const name = client ? names[client] : ""
  const usage = "/usage" + usageQuery(keyId, automatic ? undefined : { model })
  return (
    <section className="space-y-2 border-t pt-4">
      <div className="flex flex-wrap items-center justify-between gap-x-3">
        <Heading level={2}>{client ? "3. " + t("tools.verify") : t("tools.firstRequest")}</Heading>
        {client && (!choices || keyId) && <Button variant="link" className="px-0" asChild><a href={usage}>{t("nav.usage")}</a></Button>}
      </div>
      {chooseKey && !keyId && automatic && <p>{t("tools.chooseToCheck", name, model)}</p>}
      {chooseKey && (
        <Select value={keyId ?? ""} onValueChange={(id) => {
          pick(id)
          setFreshOnly(false)
          setActive(true)
        }}>
          <SelectTrigger aria-label={t("tools.whichKey")} className="w-full sm:w-80">
            <SelectValue placeholder={t("tools.whichKey")} />
          </SelectTrigger>
          <SelectContent>{choices.map((k) => <SelectItem key={k.id} value={k.id}>{k.label}</SelectItem>)}</SelectContent>
        </Select>
      )}
      {choices && !choices.length ? (
        <p>{t("tools.afterCreate", name)}</p>
      ) : choices && !keyId ? null : !automatic ? (
        <p>{t("tools.manualCheck", name, model)}</p>
      ) : active ? (
        <Watch
          key={JSON.stringify([client, model, keyId, attempt])}
          keyId={keyId}
          model={model}
          computer={computer}
          models={models}
          freshOnly={freshOnly}
          observeOnly={observeOnly}
          ignoredRef={ignoredRef}
          retry={() => {
            setFreshOnly(true)
            setAttempt((n) => n + 1)
          }}
          client={client}
          onSuccess={onSuccess}
          stop={() => setActive(false)}
        />
      ) : (
        <>
          {client && <p>{t("tools.beforeCheck", name, model)}</p>}
          <Button variant="outline" onClick={() => {
            setFreshOnly(false)
            setAttempt((n) => n + 1)
            setActive(true)
          }}>
            {t("tools.watch")}
          </Button>
        </>
      )}
    </section>
  )
}
