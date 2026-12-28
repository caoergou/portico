// Shared reads belong to exactly one mounted, authenticated shell. Never retain
// keys, prompts, error bodies, write receipts or arbitrary detail queries.
const ME = "/portal/api/me"
const MODELS = "/portal/api/models" // what the administrator can call, and through whom
export const CLI_MANIFEST = "/connect/bin/manifest.json"
const lists = new Set([
  ME, "/auth/info", MODELS, CLI_MANIFEST, "/admin/api/requests?status=pending", "/admin/api/channels",
  "/admin/api/channels?model_metrics=1", "/admin/api/connections", "/admin/api/slots",
  "/admin/api/people", "/admin/api/entitlements", "/admin/api/drift", "/admin/api/overview",
  "/admin/api/overview/status", "/admin/api/pending",
])
const range = /^\/admin\/api\/(?:overview|stats\/flows)\?from=\d{4}-\d\d-\d\d&to=\d{4}-\d\d-\d\d$/
export function sharedRead(path: string) {
  return lists.has(path) || range.test(path)
}

// A date range is one snapshot of two reads.
const snapshotOf = (path: string) => range.test(path)
  ? ["/admin/api/overview", "/admin/api/stats/flows"].map(base => base + path.slice(path.indexOf("?")))
  : [path]

const PENDING = "/admin/api/pending"
const OVERVIEW = "/admin/api/overview" // with its status, and every date range with its flows
// Only the configuration file and the first setup decide /auth/info.
const everything = ["/admin/api/", ME, MODELS]

// What a write can change, for the writes that change little. A write that is not
// here makes every shared read old, so a forgotten one costs time and never shows
// old data. That is on purpose for money, limits, groups, members, models and
// providers: they reach almost every page.
export const narrowWrites: readonly [written: RegExp, reads: readonly string[]][] = [
  // The decision gives or refuses one grant. No page shows the grants in the list of people.
  [/^requests\/[^/]+$/, ["/admin/api/requests", PENDING, "/admin/api/entitlements", OVERVIEW, ME, MODELS]],
  [/^grants\/[^/]+\/.+$/, ["/admin/api/entitlements", ME, MODELS]],
  [/^drift\/[^/]+\/[^/]+$/, ["/admin/api/drift", PENDING, OVERVIEW, ME]],
  // Its groups bring limits, and these decide which prices need an exchange rate.
  [/^service-accounts(\/[^/]+(\/(disable|enable|keys(\/[^/]+)?))?)?$/, ["/admin/api/people", "/admin/api/entitlements", "/admin/api/channels", PENDING, OVERVIEW, ME]],
  [/^proxies(\/[^/]+)?$/, ["/admin/api/channels", "/admin/api/connections", PENDING, OVERVIEW, ME, MODELS]],
  // The alert about a damaged policy.
  [/^guardrails$/, ["/admin/api/channels", PENDING, OVERVIEW, ME]],
  [/^settings\/member-visibility$/, [ME, MODELS]],
  // The profile read notices when administrators end their own session.
  [/^people\/[^/]+\/(sign-out|sign-ins\/[^/]+\/end)$/, [ME]],
  // Account pools only organize accounts. Their own list is read afresh on open.
  [/^extensions$/, []],
  [/^subscription-providers$/, []],
  [/^account-pools(\/[^/]+)?$/, []],
  // These only ask or try something.
  [/^connections\/[^/]+\/subscription-preview$/, []],
  [/^(provider-models\/[^/]+|guardrails\/dry-run|slots\/review|proxies\/[^/]+\/(probe|ip|compare))$/, []],
]

/** The beginnings of the shared reads that a successful write makes old. */
export function readsChangedBy(path: string): readonly string[] {
  if (/^\/portal\/api\/(requests|vault)(?:\/|$)/.test(path)) return [ME]
  if (!path.startsWith("/admin/api/")) return []
  const written = path.slice("/admin/api/".length)
  return narrowWrites.find(([pattern]) => pattern.test(written))?.[1] ?? everything
}

/** Whether a write was refused because the page showed a version that is gone. Its
 *  reads are then as old as after a successful write, also those under way. */
export const refusedAsOld = (path: string, status: number) => /^\/admin\/api\/drift\/[^/]+\/[^/]+$/.test(path) && (status === 404 || status === 409)

export type Payload = { value: unknown; id: string }
type Answer = { refreshing?: boolean; data?: Payload; error?: Error; at: number }
type Read = (path: string, signal: AbortSignal) => Promise<Payload>
type Listener = () => void

const BUDGET = "/admin/api/overview"
const fresh = 5_000
const stale = 60_000

export class PortalReads {
  private readonly answers = new Map<string, Answer>()
  private readonly active = new Map<string, AbortController>()
  private readonly listeners = new Map<string, Set<Listener>>()
  private readonly read: Read

  constructor(read: Read, me: unknown) {
    this.read = read
    this.answers.set(ME, { data: { value: me, id: "" }, at: Date.now() })
  }

  snapshot(path: string) {
    const entry = this.answers.get(path)
    if (entry && !this.listeners.has(path) && (entry.error || (path !== ME && Date.now() - entry.at > stale))) return undefined
    return entry
  }

  subscribe(path: string, notify: Listener) {
    const entry = this.snapshot(path)
    if (!entry) this.answers.delete(path)
    const subscribers = this.listeners.get(path) ?? new Set<Listener>()
    this.listeners.set(path, subscribers)
    subscribers.add(notify)
    // The shell already verified the profile. Refresh it on a write, explicit
    // reload or session change, never simply because a new tab reads it.
    // A recent dashboard visit already supplied the same monthly budget.
    const lifetime = path === BUDGET ? stale : fresh
    if (!entry?.data || (path !== ME && Date.now() - entry.at >= lifetime)) this.reload(path)
    return () => {
      subscribers.delete(notify)
      if (subscribers.size) return
      this.listeners.delete(path)
      // Let another consumer take over within the same navigation.
      queueMicrotask(() => {
        if (!this.listeners.has(path)) this.cancel(path)
      })
    }
  }

  private cancel(path: string) {
    const control = this.active.get(path)
    if (!control) return
    control.abort()
    for (const [key, pending] of this.active) {
      if (control !== pending) continue
      this.active.delete(key)
      if (this.answers.get(key)?.refreshing) this.answers.delete(key)
    }
  }

  // Download availability can change without a console write. A foreground
  // session check refreshes the shell once, even if multiple views use it.
  refreshDownloads() {
    const entry = this.answers.get(CLI_MANIFEST)
    if (this.listeners.has(CLI_MANIFEST) && (!entry || Date.now() - entry.at >= stale)) this.reload(CLI_MANIFEST)
  }

  reload(path: string) {
    if (this.active.has(path)) return
    // The badge counts these lists, so it is read again with them, unless it is new.
    if (/^\/admin\/api\/(channels|requests\?status=pending)$/.test(path) && this.listeners.has(PENDING) &&
      Date.now() - (this.answers.get(PENDING)?.at ?? -Infinity) >= fresh) this.reload(PENDING)
    // Both halves must be from the same refresh, even when a previous visit was
    // interrupted between the two responses.
    const paths = snapshotOf(path)
    const control = new AbortController()
    for (const key of paths) {
      this.active.set(key, control)
      const previous = this.answers.get(key)
      if (previous?.data) this.answers.set(key, { ...previous, refreshing: true })
    }
    const notify = () => paths.forEach(key => this.listeners.get(key)?.forEach(fn => fn()))
    notify()
    const settle = (results: Omit<Answer, "at">[]) => {
      if (control.signal.aborted) return
      const at = Date.now()
      paths.forEach((key, i) => {
        this.active.delete(key)
        this.answers.delete(key)
        this.answers.set(key, { ...results[i], at })
      })
      // Members only needs the current monthly budget, independent of range.
      // Seed a separate read so a later budget refresh cannot split the pair.
      if (paths.length === 2 && results[0].data && !this.listeners.has(BUDGET)) {
        this.answers.set(BUDGET, { ...results[0], at })
      }
      for (const key of this.answers.keys()) {
        if (this.answers.size <= 32) break
        if (key !== ME && !this.listeners.has(key)) this.answers.delete(key)
      }
      notify()
    }
    Promise.all(paths.map(key => this.read(key, control.signal))).then(
      values => settle(values.map(data => ({ data }))),
      error => {
        settle(paths.map(() => ({ error: error instanceof Error ? error : new Error("Read failed") })))
        control.abort()
      },
    )
  }

  /** Reads again what a successful write to this path can have changed. */
  written(path: string) {
    const changed = readsChangedBy(path)
    // Saving a provider may issue publish, sync and test requests. The
    // editor owns its refresh after the final receipt has been dismissed.
    this.invalidate(changed.filter(prefix => prefix !== ME), /^\/admin\/api\/(connections|channels)(?:\/|$)/.test(path))
    if (changed.includes(ME)) this.invalidate(ME)
  }

  invalidate(prefixes: string | readonly string[], defer = false) {
    const wanted = [prefixes].flat()
    const old = (path: string) => snapshotOf(path).some(half => wanted.some(prefix => half.startsWith(prefix)))
    const paths = new Set([...this.answers.keys(), ...this.active.keys()])
    for (const path of paths) {
      if (!old(path)) continue
      this.active.get(path)?.abort()
      this.active.delete(path)
      // An empty snapshot unmounts forms before the write can return its
      // receipt. Retain subscribed data only until its replacement settles.
      if (!this.listeners.has(path)) this.answers.delete(path)
      else if (defer) {
        const previous = this.answers.get(path)
        if (previous?.data) this.answers.set(path, { data: previous.data, at: -Infinity })
      }
    }
    for (const path of this.listeners.keys()) {
      if (old(path) && !(defer && this.answers.get(path)?.data)) this.reload(path)
    }
  }

  clear(error?: Error) {
    for (const path of this.active.keys()) this.cancel(path)
    this.answers.clear()
    if (error) {
      this.listeners.forEach((_, path) => this.answers.set(path, { error, at: Date.now() }))
    }
    this.listeners.forEach(subscribers => subscribers.forEach(fn => fn()))
  }
}
