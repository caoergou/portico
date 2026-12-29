import * as React from "react"

import { Row } from "@/components/facts"
import { Heading } from "@/components/heading"
import { IPPlace, validPlace, type Place } from "@/components/ip-place"
import { Pager, PortalErrorView, PortalLoading } from "@/components/portal"
import { StatusDot } from "@/components/status-dot"
import { Time } from "@/components/time"
import { useI18n } from "@/i18n"
import { useLastGood, usePortal } from "@/lib/portal"
import { useTime } from "@/lib/time-zone"
import { Action } from "./actions"

const methods = ["password", "single_sign_on", "invitation", "setup"] as const
type Method = (typeof methods)[number]
type Seen = { address?: string; address_location?: Place; signed_in_at: string }
type Browser = Seen & { id: string; browser?: string; system?: string; method: Method; last_active_at: string; current?: boolean }
type Computer = Seen & { key_id: string; name: string; system?: string; last_used_at?: string }
type Answer = {
  last_sign_in?: { at: string; method: Method }
  /** Set while sign-ins can be missing, because an earlier version did not record them. */
  recorded_since?: string
  kept_days: number; browsers: Browser[]; ended: Browser[]; computers: Computer[]
  /** The list has the latest only. */
  browsers_truncated: boolean; ended_truncated: boolean
  last_request_at?: string
}

const time = (v: unknown) => typeof v === "string" && Number.isFinite(Date.parse(v))
const optional = (v: unknown) => v === undefined || typeof v === "string"
const segment = (v: unknown) => typeof v === "string" && !["", ".", ".."].includes(v)
const validSeen = (s: Seen & { system?: string }) => time(s.signed_in_at) && optional(s.system) && optional(s.address) && validPlace(s.address_location)
const validBrowsers = (rows: Browser[]) => Array.isArray(rows) && rows.every((b) =>
  segment(b?.id) && validSeen(b) && optional(b.browser) && methods.includes(b.method) && time(b.last_active_at) && (b.current === undefined || typeof b.current === "boolean"))
const validSignIns = (a: Answer) => validBrowsers(a?.browsers) && validBrowsers(a.ended) && Number.isSafeInteger(a.kept_days) && a.kept_days > 0
  && (a.last_sign_in === undefined || (time(a.last_sign_in?.at) && methods.includes(a.last_sign_in.method)))
  && [a.recorded_since, a.last_request_at].every((v) => v === undefined || time(v))
  && typeof a.browsers_truncated === "boolean" && typeof a.ended_truncated === "boolean"
  && Array.isArray(a.computers) && a.computers.every((c) => segment(c?.key_id) && typeof c.name === "string" && validSeen(c) && (c.last_used_at === undefined || time(c.last_used_at)))

const openShown = 10
const endedShown = 5

/** One browser or computer: what it is, when it was used and from where. */
function Device({ name, current, facts, seen, children }: { name: string; current?: boolean; facts: React.ReactNode[]; seen: Seen; children?: React.ReactNode }) {
  const { t } = useI18n()
  return <div className="flex flex-wrap items-center justify-between gap-2 py-3">
    <div className="min-w-0 flex-1 basis-52 wrap-anywhere">
      <p className="flex flex-wrap items-center gap-x-3">{name}{current && <StatusDot tone="ok" className="text-xs text-muted-foreground" label={t("devices.current")} />}</p>
      <p className="text-xs text-muted-foreground tabular-nums">{facts.filter(Boolean).map((fact, i) => <React.Fragment key={i}>{i > 0 && " · "}{fact}</React.Fragment>)}</p>
      {seen.address && <p className="text-xs text-muted-foreground"><span className="font-mono">{seen.address}</span>{seen.address_location && " · "}<IPPlace value={seen.address_location} /></p>}
    </div>
    {children}
  </div>
}

const listClass = "-my-3 min-w-0 flex-1 basis-full divide-y md:basis-0"

// An administrator asks about a member. Without one it is the own account.
const apiBase = (user?: string) => user === undefined ? "/portal/api" : "/admin/api/people/" + encodeURIComponent(user)

/** What the gateway recorded. The page reads it again when something else on it ends a sign-in or a key. */
export const useSignIns = (user?: string) => usePortal<Answer>(apiBase(user) + "/sign-ins", 0, validSignIns)

/** The open sign-ins and computers of a member, each with its own way to end it. */
export function SignIns({ user, read, name = "", everywhere, revoked }: {
  user?: string
  read: ReturnType<typeof useSignIns>
  name?: string
  /** "others" keeps the browser in use. Without a value nobody can be signed out everywhere here. */
  everywhere?: "all" | "others"
  /** After the key of a computer was revoked. */
  revoked?: () => void
}) {
  const { t } = useI18n()
  const { full } = useTime()
  const own = user === undefined
  const base = apiBase(user)
  // The list stays while it is read again after a change.
  const data = useLastGood(read)
  const [result, setResult] = React.useState({ text: "", count: 0 })
  const [openPage, setOpenPage] = React.useState(0)
  const [page, setPage] = React.useState(0)
  const status = React.useRef<HTMLParagraphElement>(null)

  // The button that was pressed goes away with its row, so the result takes the focus.
  function changed(text: string) {
    setResult((r) => ({ text, count: r.count + 1 }))
    setOpenPage(0)
    setPage(0)
    read.reload()
    status.current?.focus()
  }
  const device = (b: Browser) => b.browser && b.system ? t("devices.on", b.browser, b.system) : b.browser || b.system || t("devices.unknown")
  const signedIn = (at: string) => <>{t("devices.signedIn")} <Time form="relative" value={at} /></>
  const browser = (b: Browser, end?: React.ReactNode) => <Device key={b.id} name={device(b)} current={b.current} seen={b}
    facts={[<>{t("devices.active")} <Time form="relative" value={b.last_active_at} /></>, signedIn(b.signed_in_at), t(`devices.${b.method}`)]}>{end}</Device>

  return <section data-testid="sign-ins">
    <div className="flex flex-wrap items-start justify-between gap-2 border-b pb-2">
      <Heading level={2} className={everywhere && "flex min-h-9 items-center"}>{t("devices.title")}</Heading>
      {/* The question stays beside the title, in two or three lines. The title does not move for it. */}
      <div className="max-w-md empty:hidden md:*:justify-end">
        {everywhere === "all" && !own && <Action key={result.count} path={base + "/sign-out"} label={t("devices.all")} prompt={t("devices.allAsk", name)} done={() => changed(t("devices.allDone"))}
          validate={(r: { user: string; signed_out: boolean }) => r?.user === user && r.signed_out === true} />}
        {everywhere === "others" && <Action key={result.count} path="/portal/api/session/sign-out-others" label={t("devices.others")} prompt={t("devices.othersAsk")} done={() => changed(t("devices.othersDone"))}
          validate={(r: { signed_out_others: boolean }) => r?.signed_out_others === true} />}
      </div>
    </div>
    <p ref={status} role="status" tabIndex={-1} className={result.text ? "pt-3 text-success outline-none" : "sr-only"}>{result.text}</p>
    {data && <Row label={t("devices.lastSignIn")} testId="last-sign-in">
      {data.last_sign_in ? <p><Time form="relative" value={data.last_sign_in.at} /> · {t(`devices.${data.last_sign_in.method}`)}</p>
        : <p className="text-muted-foreground">{data.recorded_since ? t("devices.notBefore", full(data.recorded_since)) : data.kept_days === 1 ? t("devices.noneOne") : t("devices.none", data.kept_days)}</p>}
    </Row>}
    {data && <Row label={t(own ? "people.lastRequest" : "people.lastPersonalRequest")} testId="last-request">
      {data.last_request_at ? <p><Time form="relative" value={data.last_request_at} /></p> : <p className="text-muted-foreground">{t("people.neverUsed")}</p>}
    </Row>}
    {data ? <>
      <Row label={t("devices.browsers")} testId="browsers">
        <div className={listClass}>
          {data.browsers.slice(openPage * openShown, (openPage + 1) * openShown).map((b) => browser(b, !b.current && <Action path={base + "/sign-ins/" + encodeURIComponent(b.id) + "/end"} label={t("devices.end")} name={t("devices.endOf", device(b))}
            prompt={t("devices.endAsk", device(b))} done={() => changed(t("devices.endDone", device(b)))} validate={(r: { ended: boolean; id: string }) => r?.ended === true && r.id === b.id} />))}
          {!data.browsers.length && <p className="py-3 text-muted-foreground">{t("devices.noBrowsers")}</p>}
          <Pager page={openPage} total={data.browsers.length} size={openShown} onPage={setOpenPage} />
          {data.browsers_truncated && <p className="py-3 text-xs text-muted-foreground">{t("devices.cut", data.browsers.length)}</p>}
          {data.recorded_since && <p className="py-3 text-xs text-muted-foreground">{t(everywhere ? `devices.before.${everywhere}` : "devices.before", full(data.recorded_since))}</p>}
        </div>
      </Row>
      <Row label={t("devices.computers")} testId="computers">
        <div className={listClass}>
          {data.computers.map((c) => <Device key={c.key_id} name={[c.name, c.system].filter(Boolean).join(" · ")} seen={c}
            facts={[c.last_used_at ? <>{t("devices.used")} <Time form="relative" value={c.last_used_at} /></> : t("devices.notUsed"), signedIn(c.signed_in_at)]}>
            <Action path={base + "/keys/" + encodeURIComponent(c.key_id) + (own ? "" : "/revoke")} method={own ? "DELETE" : "POST"} label={t("people.revoke")} name={t("devices.revokeOf", c.name)} destructive
              prompt={t("devices.revokeAsk", c.name)} done={() => { changed(t("devices.revokeDone", c.name)); revoked?.() }}
              validate={(r: { revoked: boolean; id: string } | undefined) => own ? r === undefined : r?.revoked === true && r.id === c.key_id} />
          </Device>)}
          {!data.computers.length && <p className="py-3 text-muted-foreground">{t("devices.noComputers")}</p>}
        </div>
      </Row>
      {data.ended.length > 0 && <Row label={t("devices.ended")} testId="ended-sign-ins">
        <div className={listClass}>
          {data.ended.slice(page * endedShown, (page + 1) * endedShown).map((b) => browser(b))}
          <Pager page={page} total={data.ended.length} size={endedShown} onPage={setPage} />
          {data.ended_truncated && <p className="py-3 text-xs text-muted-foreground">{t("devices.cut", data.ended.length)}</p>}
          <p className="py-3 text-xs text-muted-foreground">{data.kept_days === 1 ? t("devices.keptOne") : t("devices.kept", data.kept_days)}</p>
        </div>
      </Row>}
    </> : read.error ? <PortalErrorView error={read.error} retry={read.reload} /> : <PortalLoading />}
  </section>
}
