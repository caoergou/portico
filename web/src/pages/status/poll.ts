import { demoVersion } from "@/lib/demo-version"
import * as React from "react"
import { validGuardrailAlert } from "@/components/guardrail-alert"
import { validServiceAccount } from "@/components/service-account"
import { PortalError, portalJSON, requestId, SessionContext } from "@/lib/portal"
import { filters, validImpact, type RequestEvent, type Snapshot } from "./data"
import { validVerdict } from "./health"

const interval = 30_000
// Keep interactive waits short. A background read can take longer while
// the last snapshot stays visible and manual refresh remains available.
const interactiveTimeout = 15_000
const backgroundTimeout = 120_000
const timestamp = (value: string) => typeof value === "string" && Number.isFinite(Date.parse(value))
const outcomes = ["ok", "error", "denied", "unknown"]
const kinds = filters.filter(kind => kind !== "all")

// A malformed response must not replace the last known events with an empty
// list or a clean bill of health.
function validSnapshot(value: Snapshot) {
  return timestamp(value?.as_of) && typeof value.truncated === "boolean" &&
    Array.isArray(value.alerts) && value.alerts.every(a =>
      typeof a?.name === "string" && typeof a.connection === "string" && typeof a.members_affected === "boolean" &&
      Number.isFinite(a.remaining_seconds) && typeof a.state === "string" && !!a.state &&
      (a.reason === undefined || typeof a.reason === "string") && validImpact(a)) &&
    Array.isArray(value.events) && value.events.every(e =>
      typeof e?.request_id === "string" && !!e.request_id && timestamp(e.time) && typeof e.model === "string" &&
      (e.user === undefined || typeof e.user === "string") &&
      (e.user_name === undefined || typeof e.user_name === "string") && validServiceAccount(e.service_account) &&
      (e.client === undefined || typeof e.client === "string") &&
      kinds.includes(e.kind) && outcomes.includes(e.status) &&
      typeof e.pending === "boolean" && typeof e.unbilled === "boolean" &&
      (e.charge === undefined || typeof e.charge === "string") &&
      (e.cause === undefined || typeof e.cause === "string") &&
      e.cost && typeof e.cost === "object" && !Array.isArray(e.cost) && Object.values(e.cost).every(Number.isFinite) &&
      Array.isArray(e.attempts) && e.attempts.every(a =>
        typeof a?.name === "string" && outcomes.includes(a.status) && Number.isFinite(a.latency_ms) &&
        (a.failure_class === undefined || typeof a.failure_class === "string") &&
        (a.http_status === undefined || Number.isFinite(a.http_status)))) &&
    (value.health_verdict === undefined || validVerdict(value.health_verdict)) &&
    validGuardrailAlert(value.guardrail_alert)
}

const dialogSelector = '[role="dialog"], [role="alertdialog"], dialog[open]'
const waiting = "data-awaits-list"
const pauseSelector = `${dialogSelector}, [${waiting}]`

/**
 * The list that an open failure was found in, so that it and its neighbors stay
 * while the page reads again. Until a list has had it, the newest one applies.
 */
export function heldEvents(held: RequestEvent[] | undefined, latest: RequestEvent[], id: string) {
  if (!id) return undefined
  const has = (events: RequestEvent[]) => events.some((event) => event.request_id === id)
  return held && has(held) ? held : has(latest) ? latest : undefined
}

// Every dialog holds the list still, except one that waits for the list to have
// the failure it was opened for.
function paused() {
  if (document.hidden || document.body.inert) return true
  // Most reads find no dialog at all, and the first look settles that.
  if (!document.querySelector(dialogSelector)) return false
  return Array.from(document.querySelectorAll(dialogSelector)).some(dialog => !dialog.querySelector(`[${waiting}]`))
}

function changesPause(nodes: NodeList) {
  for (const node of nodes) {
    if (!(node instanceof Element)) continue
    if (node.matches(pauseSelector) || (node.childElementCount && node.querySelector(pauseSelector))) return true
  }
  return false
}

function affectsPause(change: MutationRecord) {
  if (change.type === "childList") return changesPause(change.addedNodes) || changesPause(change.removedNodes)
  const { attributeName, target, oldValue } = change
  if (attributeName === waiting) return true
  if (attributeName === "inert") return target === document.body
  if (attributeName === "open") return target.nodeName === "DIALOG"
  // A sheet losing its role no longer matches the selector at delivery time.
  return attributeName === "role" && (oldValue === "dialog" || oldValue === "alertdialog" ||
    (target instanceof Element && target.matches(dialogSelector)))
}

type Result =
  | { state: "ready"; snapshot: Snapshot }
  | { state: "error"; requestId: string; snapshot?: Snapshot }

export function useStatusEvents(attempt: number) {
  const session = React.useContext(SessionContext)
  const [result, set] = React.useState<Result & { session: typeof session; attempt: number }>()

  React.useLayoutEffect(() => {
    let current: AbortController | undefined
    let timer: number | undefined
    let answered = false
    let stopped = false
    function cancel() {
      window.clearTimeout(timer)
      timer = undefined
      current?.abort()
      current = undefined
    }
    function schedule() {
      if (stopped || (answered && demoVersion)) return
      if (paused()) return cancel()
      if (current || timer !== undefined) return
      if (answered) timer = window.setTimeout(load, interval)
      else void load()
    }
    function fail(error?: unknown) {
      const denied = error instanceof PortalError && (error.status === 401 || error.status === 403)
      if (denied) stop()
      else if (paused()) return
      answered = true
      set(previous => ({
        session, attempt, state: "error", requestId: requestId(error),
        snapshot: !denied && previous?.session === session ? previous.snapshot : undefined,
      }))
    }
    async function load() {
      timer = undefined
      if (stopped || paused()) return
      const control = new AbortController()
      current = control
      const { signal } = control
      // Release the read slot even if abort never settles the transport.
      timer = window.setTimeout(() => {
        if (current !== control) return
        cancel()
        fail()
        schedule()
      }, answered ? backgroundTimeout : interactiveTimeout)
      try {
        const snapshot = await portalJSON<Snapshot>("/admin/api/stats/events", { signal, validate: validSnapshot })
        if (signal.aborted || paused()) return
        answered = true
        set({ session, attempt, state: "ready", snapshot })
      } catch (error) {
        if (!signal.aborted) fail(error)
      } finally {
        if (current === control) {
          window.clearTimeout(timer)
          timer = undefined
          current = undefined
          schedule()
        }
      }
    }
    // Sheets in the shell and the live session controls are portalled to
    // document.body. Cancel on open even if the sheet closes before receipt.
    const observer = new MutationObserver(changes => {
      if (changes.some(affectsPause)) schedule()
    })
    function stop() {
      stopped = true
      observer.disconnect()
      document.removeEventListener("visibilitychange", schedule)
      window.removeEventListener("pagehide", stop)
      cancel()
    }
    observer.observe(document.body, {
      childList: true, subtree: true, attributeFilter: ["role", "open", "inert", waiting], attributeOldValue: true,
    })
    document.addEventListener("visibilitychange", schedule)
    window.addEventListener("pagehide", stop)
    // The shell registers its session in a parent layout effect after this
    // child mounts. Include that session in the very first denial check.
    queueMicrotask(schedule)
    return stop
  }, [attempt, session])

  return result?.session === session ? result : undefined
}
