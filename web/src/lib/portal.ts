import { demoVersion } from "@/lib/demo-version"
import * as React from "react"
import { CLI_MANIFEST, PortalReads, sharedRead, type Payload, refusedAsOld } from "./portal-reads"

let key = ""
type Reject = (error: PortalError) => void
const sessions = new Map<PortalReads, Reject | undefined>()
export const SessionContext = React.createContext<PortalReads | null>(null)

function rejectSession(reads: PortalReads, error: PortalError) {
  const reject = sessions.get(reads)
  sessions.delete(reads)
  reads.clear(error)
  reject?.(error)
}

export function setPortalKey(value: string) {
  if (key !== value.trim()) sessions.forEach((_, reads) => rejectSession(reads, new PortalError(401, "")))
  key = value.trim()
}

export function hasPortalKey() {
  return key !== ""
}

export type PortalErrorDetail = {
  expectedOrigin?: string
  revision?: number
  enforced?: "blocked" | "previous_valid"
  /** What can still be read of a damaged guardrail policy. */
  saved?: unknown
}

export class PortalError extends Error {
  readonly status: number
  readonly requestId: string
  // The input the server refused, by its API name. Never shown as text.
  readonly param: string
  // What kind of refusal it is, for a status that has several. Never shown as text.
  readonly kind: string
  readonly code: string
  readonly detail?: PortalErrorDetail

  constructor(status: number, requestId: string, param = "", kindOrCode = "", detail?: PortalErrorDetail, code?: string) {
    super(`Portal request failed (${status})`)
    this.status = status
    this.requestId = requestId
    this.param = param
    this.kind = kindOrCode
    this.code = code ?? kindOrCode
    this.detail = detail
  }
}

export function demoMessage(code: unknown) {
  if (code === "public_demo_not_available") return "demo.unavailable"
  if (code === "public_demo_full") return "reference.err.public_demo_full"
  if (code === "public_demo_visitor_limit") return "reference.err.public_demo_visitor_limit"
  if (code === "public_demo_day_limit") return "reference.err.public_demo_day_limit"
}

export function originMismatch(error: unknown): error is PortalError & { code: "origin_mismatch" } {
  return error instanceof PortalError && error.status === 403 && error.code === "origin_mismatch"
}

// The gateway returns a canonical origin. Never carry credentials, a path, a query
// or a fragment from an error response into a link or the visible address.
function publicOrigin(value: unknown) {
  if (typeof value !== "string" || !/^https?:\/\//.test(value)) return
  try {
    if (new URL(value).origin === value) return value
  } catch { /* An invalid address leaves the instruction to contact the administrator. */ }
}

// Keep the same refusal for forms that decode their own responses.
const refusals = new WeakMap<Response, PortalError>()
export function originRefusal(res: Response) {
  const error = refusals.get(res)
  return originMismatch(error) ? error : undefined
}

export function responseError(res: Response) {
  return refusals.get(res) ?? new PortalError(res.status, res.headers.get("X-Tollarch-Request-Id") ?? "")
}

export function requestId(error: unknown): string {
  return error instanceof PortalError ? error.requestId : ""
}

// A pasted key lasts only in this document. Never attach it to a redirect,
// a login request, a static file or an external URL.
export async function portalFetch(path: string, init: RequestInit = {}): Promise<Response> {
  if (!/^\/(?!\/)/.test(path) || /[\\\r\n\t]/.test(path)) throw new PortalError(0, "")
  const base = window.location.origin
  const url = new URL(path, base)
  if (url.origin !== base || url.username || url.password) throw new PortalError(0, "")
  const headers = new Headers(init.headers)
  headers.delete("Authorization")
  const withKey = key !== "" && /^\/(admin|portal)\/api\//.test(url.pathname)
  if (withKey) headers.set("Authorization", "Bearer " + key)
  const method = (init.method ?? "GET").toUpperCase()
  // A sign-in GET normally has no Origin. Check the address before a key can
  // be entered or the browser can be sent to an identity provider.
  if (method === "GET" && url.pathname === "/auth/info") headers.set("X-Tollarch-Console-Origin", base)
  const owners = [...sessions.keys()]
  const res = await fetch(url.href, { ...init, headers, redirect: "error", credentials: withKey ? "omit" : "same-origin" })
  const error = res.status === 403 || (demoVersion && [429, 503].includes(res.status))
    ? (await res.clone().json().catch(() => null))?.error : undefined
  const id = res.headers.get("X-Tollarch-Request-Id") ?? ""
  if (res.status === 403 && error?.code === "origin_mismatch") {
    refusals.set(res, new PortalError(403, id, "", "origin_mismatch", { expectedOrigin: publicOrigin(error.expected_origin) }))
  } else if (demoVersion && demoMessage(error?.code)) {
    refusals.set(res, new PortalError(res.status, id, "", error.code))
    const box = document.getElementById("demo-refusal")
    if (box) {
      box.dataset.reason = error.code
      box.removeAttribute("hidden")
    }
  }
  const read = method === "GET" || method === "HEAD"
  const adminPath = url.pathname.startsWith("/admin/api/")
  // A proxy can require separate access to CLI downloads while the portal session remains valid.
  const expired = res.status === 401 && !(method === "GET" && path === CLI_MANIFEST)
  // A blocked provider address or a stale console address does not revoke a role.
  const denied = res.status === 403 && (url.pathname === "/portal/api/me" || url.pathname === "/portal/api/session" ||
    (adminPath && (read || error?.type === "not_entitled")))
  // Never let a late response from an old sign-in invalidate its successor.
  for (const reads of owners) {
    if (!sessions.has(reads) || init.signal?.aborted) continue
    if (expired || denied || (res.ok && path === "/auth/logout")) {
      rejectSession(reads, new PortalError(denied ? 403 : 401, id))
    } else if (!read && (res.ok || refusedAsOld(url.pathname, res.status))) {
      reads.written(url.pathname)
    }
  }
  return res
}

type Validator<T> = (value: T) => boolean
type Options<T> = {
  method?: "GET" | "POST" | "PUT" | "DELETE" | "PATCH"
  body?: unknown
  signal?: AbortSignal
  validate?: Validator<T>
  onReadBoundary?: (milliseconds: number) => void
}

export async function portalJSON<T = void>(path: string, options: Options<T> = {}): Promise<T> {
  const { method = "GET", signal, body, validate } = options
  const headers = new Headers({ Accept: "application/json" })
  if (method !== "GET") headers.set("Content-Type", "application/json")
  const res = await portalFetch(path, { method, headers, signal, body: body === undefined ? undefined : JSON.stringify(body) })
  const payload = await decode(res)
  if (options.onReadBoundary) {
    // Do not attribute an earlier call to this check when the gateway and
    // browser clocks disagree. Exclude the ambiguous millisecond (or the
    // whole second on gateways that supply only the HTTP Date header).
    const started = Date.parse(res.headers.get("X-Tollarch-Usage-Started") ?? "")
    const boundary = Number.isFinite(started) ? started + 1 : Date.parse(res.headers.get("Date") ?? "") + 1000
    if (Number.isFinite(boundary)) options.onReadBoundary(boundary)
  }
  const value = payload.value as T
  if (validate) {
    try {
      if (validate(value)) return value
    } catch {
      // Never echo payload contents or validator exceptions.
    }
    throw new PortalError(res.status, payload.id)
  }
  return value
}

async function sharedJSON(path: string, signal: AbortSignal): Promise<Payload> {
  return decode(await portalFetch(path, { method: "GET", signal, headers: { Accept: "application/json" } }))
}

async function decode(res: Response): Promise<Payload> {
  const id = res.headers.get("X-Tollarch-Request-Id") ?? ""
  if (!res.ok) {
    const refusal = refusals.get(res)
    if (refusal) throw refusal
    const body = res.status === 400 || res.status === 503 || (demoVersion && res.status === 403) ? await res.json().catch(() => null) : null
    const param = res.status === 400 ? body?.error?.param : ""
    const kind = res.status === 400 ? body?.error?.type : ""
    const code = res.status === 503 || res.status === 403 ? body?.error?.code : ""
    const detail = res.status === 503 && code === "guardrail_policy_unusable"
      ? {
          revision: typeof body?.revision === "number" && Number.isSafeInteger(body.revision) ? body.revision : undefined,
          enforced: body?.enforced === "blocked" || body?.enforced === "previous_valid" ? body.enforced : undefined,
          saved: body?.saved && typeof body.saved === "object" ? body.saved : undefined,
        }
      : undefined
    throw new PortalError(
      res.status,
      id,
      typeof param === "string" ? param : "",
      typeof kind === "string" && kind ? kind : (typeof code === "string" ? code : ""),
      detail,
      typeof code === "string" ? code : "",
    )
  }
  try {
    return { value: res.status === 204 ? undefined : await res.json(), id }
  } catch {
    throw new PortalError(res.status, id)
  }
}

// Compare only the server's identity and access verdict, never credentials.
function identity(value: unknown) {
  const me = value as { principal?: { user?: string; admin?: boolean; groups?: string[]; kind?: string; key_id?: string }; can_administer?: boolean }
  const p = me?.principal
  if (!p?.user) return null
  return JSON.stringify([p.user, p.kind, p.key_id, p.admin, me.can_administer, Array.isArray(p.groups) ? [...p.groups].sort() : []])
}

export function useSessionReads(me: unknown | null, reject?: Reject) {
  const cache = React.useMemo(() => {
    if (!me) return null
    const actor = identity(me)
    const reads: PortalReads = new PortalReads(async (path, signal) => {
      const payload = await sharedJSON(path, signal)
      if (path === "/portal/api/me" && !signal.aborted && actor !== identity(payload.value)) {
        rejectSession(reads, new PortalError(403, payload.id))
      }
      return payload
    }, me)
    return reads
  }, [me])
  React.useLayoutEffect(() => {
    if (!cache) return
    sessions.set(cache, reject)
    // A cookie can change in another tab. The shell owns this check even
    // when navigation unmounts the last profile reader.
    let checking: AbortController | undefined
    // A child's visibility can remain visible while its transition runs.
    // Conceal the whole composited subtree and exclude it from interaction.
    const body = document.body
    const opacity = body?.style?.opacity ?? ""
    const visible = body?.style?.visibility ?? ""
    const inert = body?.inert ?? false
    const reveal = () => {
      if (!body?.style) return
      body.style.opacity = opacity
      body.style.visibility = visible
      body.inert = inert
    }
    const suspend = () => {
      checking?.abort()
      checking = undefined
      if (body?.style) {
        body.style.opacity = "0"
        body.style.visibility = "hidden"
        body.inert = true
      }
    }
    // Returning to the wizard must not unmount a one-time key mid-copy.
    const refreshDownloads = () => {
      if (window.location.pathname.replace(/\/+$/, "") !== "/connect/tools") cache.refreshDownloads()
    }
    const verify = () => {
      if (!sessions.has(cache)) return
      if (hasPortalKey()) {
        if (!document.hidden) refreshDownloads()
        return
      }
      if (document.hidden) return suspend()
      if (checking) return
      suspend()
      const control = new AbortController()
      checking = control
      const fail = (error: unknown) => {
        if (control.signal.aborted || !sessions.has(cache)) return
        rejectSession(cache, error instanceof PortalError ? error : new PortalError(0, ""))
        control.abort()
      }
      const timeout = window.setTimeout(fail, 10_000)
      control.signal.addEventListener("abort", () => window.clearTimeout(timeout))
      sharedJSON("/portal/api/session", control.signal).then(payload => {
        if (control.signal.aborted || !sessions.has(cache)) return
        if (identity(me) !== identity(payload.value)) return fail(new PortalError(403, payload.id))
        reveal()
        refreshDownloads()
        checking = undefined
        window.clearTimeout(timeout)
      }, fail)
    }
    const hide = () => {
      suspend()
      cache.clear()
    }
    const restore = (e: PageTransitionEvent) => { if (e.persisted) window.location.reload() }
    window.addEventListener("pagehide", hide)
    window.addEventListener("pageshow", restore)
    window.addEventListener("focus", verify)
    document.addEventListener("visibilitychange", verify)
    return () => {
      sessions.delete(cache)
      checking?.abort()
      reveal()
      window.removeEventListener("pagehide", hide)
      window.removeEventListener("pageshow", restore)
      window.removeEventListener("focus", verify)
      document.removeEventListener("visibilitychange", verify)
      cache.clear()
    }
  }, [cache, me, reject])
  return cache
}

export function usePortal<T>(path: string | null, delay = 0, validate?: Validator<T>): {
  data?: T; loading: boolean; refreshing?: boolean; error: Error | null; reload: () => void
} {
  const session = React.useContext(SessionContext)
  const cache = path && !delay && sharedRead(path) ? session : null
  const subscribe = React.useCallback((notify: () => void) =>
    cache && path ? cache.subscribe(path, notify) : () => {}, [cache, path])
  const snapshot = React.useCallback(() => cache && path ? cache.snapshot(path) : undefined, [cache, path])
  const shared = React.useSyncExternalStore(subscribe, snapshot, snapshot)
  const local = usePrivateRead<T>(cache ? null : path, delay, validate)
  const reload = React.useCallback(() => { if (path) cache?.reload(path) }, [cache, path])
  const answer = React.useMemo(() => {
    const payload = shared?.data
    if (!payload) return { data: undefined, error: shared?.error ?? null }
    try {
      const data = payload.value as T
      if (!validate || validate(data)) return { data, error: null }
    } catch {
      // Invalid shapes are local to the reader. Another page may use a different projection.
    }
    return { data: undefined, error: new PortalError(200, payload.id) }
  }, [shared, validate])
  return cache ? { ...answer, loading: !shared, refreshing: !!shared?.refreshing, reload } : { ...local, refreshing: false }
}

function usePrivateRead<T>(path: string | null, delay: number, validate?: Validator<T>) {
  const [version, reload] = React.useReducer((i: number) => i + 1, 0)
  const query = React.useMemo(() => ({ path, version, delay, validate }), [path, version, delay, validate])
  const [result, setResult] = React.useState<{ query: typeof query; data?: T; error?: Error }>()
  React.useEffect(() => {
    const { path: target } = query
    if (!target) return
    const controller = new AbortController()
    const signal = controller.signal
    const load = () => {
      portalJSON<T>(target, { signal, validate: query.validate }).then(
        (data) => { if (!signal.aborted) setResult({ query, data }) },
        (error: unknown) => {
          if (!signal.aborted) setResult({ query, error: error instanceof Error ? error : new PortalError(0, "") })
        },
      )
    }
    const timer = query.delay > 0 ? window.setTimeout(load, query.delay) : undefined
    if (timer === undefined) load()
    return () => { window.clearTimeout(timer); controller.abort() }
  }, [query])
  const current = result?.query === query ? result : undefined
  return { data: current?.data, loading: !!path && !current, error: current?.error ?? null, reload }
}

/** The last good answer while a read is repeated, so that a reload does not empty
 * the page. After a failed read there is none, also while it is tried again: what
 * was read before may be wrong. It never outlives the sign-in that read it. */
export function useLastGood<T>({ data, error }: { data?: T; error: Error | null }): T | undefined {
  const session = React.useContext(SessionContext)
  const [last, setLast] = React.useState<{ session: typeof session; data: T }>()
  if (error ? last : data && (data !== last?.data || session !== last.session)) setLast(error || !data ? undefined : { session, data })
  return error ? undefined : data ?? (last?.session === session ? last?.data : undefined)
}

export function useDebounced<T>(value: T, delay = 200): T {
  const [stable, setStable] = React.useState(value)
  React.useEffect(() => {
    const timer = window.setTimeout(() => setStable(value), delay)
    return () => window.clearTimeout(timer)
  }, [value, delay])
  return stable
}
