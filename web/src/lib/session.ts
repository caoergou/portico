import { hasPortalKey, portalFetch, PortalError, responseError, portalJSON, setPortalKey } from "./portal"
import { setDisplayCurrency } from "./currency"
import { CLI_LOGIN_PATH, cliCodePattern, isCliLogin, pageForPath } from "./routes"
import { clearSetupContext } from "./setup-context"

export type Me = { principal: { user: string; name?: string; email?: string; admin?: boolean }; can_administer?: boolean; currency?: unknown }

export { PortalError as SessionError }

export function canAdminister(me: Me): boolean {
  return me.can_administer === true && me.principal.admin === true
}

export async function loadMe(signal?: AbortSignal): Promise<Me | null> {
  const res = await portalFetch("/portal/api/me", { signal, headers: { Accept: "application/json" } })
  if (res.status === 401) return null
  const id = res.headers.get("X-Tollarch-Request-Id") ?? ""
  if (!res.ok) throw responseError(res)
  const me = await res.json().catch(() => undefined) as Me | undefined
  if (typeof me?.principal?.user !== "string" || !me.principal.user) throw new PortalError(res.status, id)
  setDisplayCurrency(me.currency)
  return me
}

const returnKey = "tollarch-sign-in-return"

// Accept only registered pages. Never carry an account link, fragments,
// secrets or an external URL through the sign-in form or OIDC round trip.
export function safeReturn(value: string | null): string {
  if (!value || value.length > 2048 || value.includes("#") || value.includes("\\")) return "/"
  if (Array.from(value).some(c => c.charCodeAt(0) < 32 || c.charCodeAt(0) === 127)) return "/"
  const [path, query] = value.split("?")
  // The code only names a waiting sign-in and cannot collect its key. Nothing else is carried along.
  if (isCliLogin(path)) {
    const code = new URLSearchParams(query).get("code") ?? ""
    return cliCodePattern.test(code) ? CLI_LOGIN_PATH + "?code=" + code : CLI_LOGIN_PATH
  }
  if (path !== "/" && !pageForPath(path)) return "/"
  const parsed = new URL(value, "https://portal.invalid")
  if (parsed.origin !== "https://portal.invalid" || parsed.pathname !== path) return "/"
  for (const key of parsed.searchParams.keys()) {
    if (/key|pass|token|secret|credential|authorization|code|signin|next/i.test(key)) return path
  }
  return parsed.pathname + parsed.search
}

export function signInURL(returnTo: string, ended = true): string {
  return "/signin?" + new URLSearchParams({ next: safeReturn(returnTo), ...(!ended && { signed_out: "browser" }) })
}

// Whether the sign-in page follows a sign-out that only this browser knows of.
export function signedOutHereOnly(search: string): boolean {
  return new URLSearchParams(search).get("signed_out") === "browser"
}

export function rememberSignInReturn(next: string) {
  try {
    sessionStorage.setItem(returnKey, safeReturn(next))
  } catch {
    // Sign-in can still finish at the default page when storage is unavailable.
  }
}

export function consumeSignInReturn() {
  try {
    const value = sessionStorage.getItem(returnKey)
    sessionStorage.removeItem(returnKey)
    return safeReturn(value)
  } catch {
    return "/"
  }
}

// "/" leads a member who has no key and has never sent a request to Client setup.
// Everybody else, and anybody when the gateway does not answer in time, starts as before.
export async function landing(me: Me, to: string, signal: AbortSignal): Promise<string> {
  if (to !== "/" || canAdminister(me) || hasPortalKey()) return to
  try {
    const limit = AbortSignal.any([signal, AbortSignal.timeout(3000)])
    const [{ keys }, { recent }] = await Promise.all([
      portalJSON<{ keys: unknown[] }>("/portal/api/keys", { signal: limit, validate: (d) => Array.isArray(d?.keys) }),
      portalJSON<{ recent: unknown[] }>("/portal/api/usage?n=1", { signal: limit, validate: (d) => Array.isArray(d?.recent) }),
    ])
    return keys.length || recent.length ? to : "/connect/tools"
  } catch {
    signal.throwIfAborted()
    return to
  }
}

// Always check the session before offering credentials. A key would otherwise
// mask an active cookie until the next refresh or local key sign-out.
export async function loadSession(signal: AbortSignal) {
  const me = await loadMe(signal)
  signal.throwIfAborted()
  const { pathname, search } = window.location
  const destination = consumeSignInReturn()
  if (pathname === "/signin") {
    const next = safeReturn(new URLSearchParams(search).get("next"))
    if (!me) return { state: { kind: "signin", next }, replace: null } as const
    return { state: { kind: "ready", me }, replace: await landing(me, next, signal) } as const
  }
  if (!me) {
    const next = safeReturn(pathname + search)
    return { state: { kind: "signin", next }, replace: signInURL(next) } as const
  }
  const start = pathname === "/" ? await landing(me, destination, signal) : "/"
  return { state: { kind: "ready", me }, replace: start === "/" ? null : start } as const
}

// Tells whether the gateway ended the session too. If not, it has removed the
// cookie all the same. Any other failure leaves the session in this browser.
export async function signOut(): Promise<boolean> {
  // Another tab may have started a cookie session since the key was entered.
  // Logout carries same-origin cookies only. Do not reveal that session on failure.
  const ended = await portalJSON("/auth/logout", { method: "POST", body: {} }).then(() => true, (error: unknown) => {
    if (error instanceof PortalError && error.code === "session_not_ended") return false
    throw error
  })
  setPortalKey("")
  consumeSignInReturn()
  clearSetupContext()
  return ended
}
