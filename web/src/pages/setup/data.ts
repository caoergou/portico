import { readPref, writePref } from "@/lib/prefs"
import { PortalError, responseError, portalFetch } from "@/lib/portal"
import type { ProviderHealth } from "../status/health"

export class SetupError extends PortalError {
  readonly origin: boolean
  readonly retryAfter?: number
  constructor(status: number, id: string, origin = false, retryAfter?: number) {
    super(status, id)
    this.origin = origin
    this.retryAfter = retryAfter
  }
}

function parseRetryAfterSeconds(raw: string | null) {
  if (!raw) return undefined
  const trimmed = raw.trim()
  if (!/^[1-9]\d*$/.test(trimmed)) return undefined
  const seconds = Number(trimmed)
  return Number.isSafeInteger(seconds) && seconds > 0 ? seconds : undefined
}

function post(path: string, body: unknown, signal: AbortSignal) {
  return portalFetch(path, {
    method: "POST", body: JSON.stringify(body), signal, headers: { "Content-Type": "application/json" },
  })
}

export async function createAdmin(fields: FormData, signal: AbortSignal) {
  const token = fields.get("token")
  const response = await post("/setup", {
    token: typeof token === "string" ? token.trim() : "", publicURL: fields.get("publicURL") || window.location.origin,
    email: fields.get("email"), password: fields.get("password"), name: fields.get("name") || "",
  }, signal)
  const body = await response.json().catch(() => null)
  const id = response.headers.get("X-Tollarch-Request-Id") ?? ""
  if (!response.ok || typeof body?.backup_available !== "boolean") {
    const retryAfter = response.status === 429 ? parseRetryAfterSeconds(response.headers.get("Retry-After")) : undefined
    throw new SetupError(response.status, id, body?.error?.type === "invalid_origin", retryAfter)
  }
  return body.backup_available as boolean
}

export async function backupFile(signal: AbortSignal) {
  const response = await post("/setup/backup", {}, signal)
  const id = response.headers.get("X-Tollarch-Request-Id") ?? ""
  if (!response.ok || response.headers.get("Content-Type") !== "application/octet-stream") throw responseError(response)
  const blob = await response.blob().catch(() => null)
  if (!blob?.size) throw new PortalError(response.status, id)
  return blob
}

export function setupMessage(error: Error) {
  if (error instanceof SetupError) {
    if (error.status === 400) return "setup.invalid"
    if (error.status === 403) return error.origin ? "setup.origin" : "setup.code"
    if (error.status === 410) return "setup.expired"
    if (error.status === 429) return error.retryAfter !== undefined ? "setup.wait" : "signin.wait"
    if (error.status === 404) return "setup.closed"
  }
  return "setup.failed"
}

export const setupCommands = {
  docker: "docker exec tollarch tollarch-server setup-token",
  compose: "docker compose exec tollarch tollarch-server setup-token",
  binary: "tollarch-server setup-token",
} as const

// The metadata is absent on an unlocked instance. An invalid locked setting
// must never appear editable or be echoed into the page.
export function configuredOrigin(content: string | undefined) {
  if (content === undefined) return undefined
  try {
    const url = new URL(content)
    if ((url.protocol === "http:" || url.protocol === "https:") && content === url.origin) return content
  } catch {
    return null
  }
  return null
}

export const startupSteps = [
  { label: "setup.addProvider", href: "/vendors?add=1" },
  { label: "setup.bindModel", href: "/models" },
  { label: "setup.useClient", href: "/connect/tools" },
] as const

/** Offered after the three steps; none of them holds a step back. */
export const startupExtras = [
  { label: "setup.fixedNames", href: "/models?tab=aliases" },
  { label: "setup.limits", href: "/people?groups" },
  { label: "setup.invite", href: "/people" },
] as const

/** How client requests ended, at any time; trials and administrator tests are not client requests. */
export const firstRequestPath = "/admin/api/first-request?guide=1"

export type FirstRequest = { answered?: boolean; guide_open?: boolean; preference?: string; latest?: { request_id: string; outcome: string; canceled: boolean } }
export const validFirstRequest = (data: FirstRequest) =>
  (typeof data?.answered === "boolean" || (data?.guide_open === false && data.answered === undefined)) &&
  (data.guide_open === undefined || typeof data.guide_open === "boolean") &&
  (data.preference === undefined || typeof data.preference === "string") &&
  (data.latest === undefined || typeof data.latest.request_id === "string" && typeof data.latest.outcome === "string")

export type StepState = "done" | "todo" | "failed" | "unchecked"
export type Step = {
  label: typeof startupSteps[number]["label"]
  href: string
  state: StepState
  /** Why a step failed or cannot be checked, or what it waits for. */
  reason?: { key: "setup.reason.providers" | "setup.reason.key" | "setup.reason.cooldown" | "setup.reason.failing" |
    "setup.reason.exchange" | "setup.reason.filePrice" | "setup.reason.price" | "setup.reason.configured" | "setup.reason.off" | "setup.reason.untested" | "setup.reason.models" | "setup.reason.noModel" |
    "setup.reason.notReady" | "setup.reason.records" | "setup.reason.request" | "setup.reason.canceled"; name?: string }
}

// An input is undefined while the gateway has not given it: that step is then
// unchecked, never done and never to do (INV-03).
export function startupState(
  providers: Pick<ProviderHealth, "connection" | "name" | "state" | "from_config">[] | undefined,
  models: { availability: string }[] | undefined,
  first: FirstRequest | undefined,
  priceBlocked: boolean | string = false,
): Step[] {
  return [providerStep(providers), modelStep(models, priceBlocked), requestStep(first)]
}

type Verdict = Omit<Step, "label">

function providerStep(providers: Parameters<typeof startupState>[0]): Step {
  const [{ label, href }] = startupSteps
  const step = (verdict: Partial<Verdict> & { state: StepState }) => ({ label, href, ...verdict })
  if (!providers) return step({ state: "unchecked", href: "/status", reason: { key: "setup.reason.providers" } })
  if (!providers.length) return step({ state: "todo" })
  if (providers.some(p => p.state === "working" || p.state === "warning" || p.state === "degraded")) return step({ state: "done" })
  const reasons = {
    credential_error: "setup.reason.key", cooldown: "setup.reason.cooldown", failing: "setup.reason.failing",
    disabled: "setup.reason.off",
  } as const
  // The gateway puts the provider that needs a look first.
  const broken = providers.find(p => p.state in reasons)
  // "unknown" says that the records cannot be read, not that nothing was tried.
  if (!broken && providers.some(p => p.state === "unknown")) {
    return step({ state: "unchecked", href: "/status", reason: { key: "setup.reason.providers" } })
  }
  const shown = broken ?? providers[0]
  const untested = shown.from_config ? "setup.reason.configured" : "setup.reason.untested"
  return step({
    state: broken ? "failed" : "done",
    href: shown.from_config ? "/status" : "/vendors/" + encodeURIComponent(shown.connection),
    reason: { key: broken ? reasons[broken.state as keyof typeof reasons] : untested, name: shown.name },
  })
}

function modelStep(models: Parameters<typeof startupState>[1], priceBlocked: boolean | string): Step {
  const step = startupSteps[1]
  if (!models) return { ...step, state: "unchecked", reason: { key: "setup.reason.models" } }
  if (models.some(m => m.availability === "ready")) return { ...step, state: "done" }
  if (priceBlocked === "exchange_rate") return { ...step, state: "todo", href: "/settings", reason: { key: "setup.reason.exchange" } }
  if (priceBlocked === "config_price") return { ...step, state: "todo", href: "/status", reason: { key: "setup.reason.filePrice" } }
  if (priceBlocked) return { ...step, state: "todo", href: "/models?show=unpriced", reason: { key: "setup.reason.price" } }
  return models.length ? { ...step, state: "failed", reason: { key: "setup.reason.notReady" } }
    : { ...step, state: "todo", reason: { key: "setup.reason.noModel" } }
}

function requestStep(first?: FirstRequest): Step {
  const step = startupSteps[2]
  if (first?.answered === undefined) return { ...step, state: "unchecked", href: "/traces?range=all&origin=client", reason: { key: "setup.reason.records" } }
  if (first.answered) return { ...step, state: "done" }
  const { latest } = first
  if (!latest || latest.outcome === "pending") return { ...step, state: "todo" }
  return { ...step, state: "failed", href: "/traces?id=" + encodeURIComponent(latest.request_id),
    reason: { key: latest.canceled ? "setup.reason.canceled" : "setup.reason.request" } }
}

// A navigation hint for the return from Add provider. It never opens the guide.
const startupKey = "tollarch-first-request"
export function markStartup(active: boolean) {
  writePref(startupKey, active ? "active" : "")
}
export const inFirstRun = () => readPref(startupKey) === "active"

export function hideStartup(preference: string) {
  writePref(startupKey + "-hidden-" + preference, "yes")
  markStartup(false)
}

export function restoreStartup(preference: string) {
  writePref(startupKey + "-hidden-" + preference, "")
  markStartup(true)
}

export function guideHidden(first?: FirstRequest) {
  return !!first?.preference && readPref(startupKey + "-hidden-" + first.preference) === "yes"
}

// Older gateways report only whether a client received an answer.
export function guideOpen(first: FirstRequest) {
  return !guideHidden(first) && (first.guide_open ?? !first.answered)
}

export function showStartup(range: { from: string; to: string }, today: string, finished?: boolean) {
  return range.from <= today && today <= range.to && finished !== false
}
