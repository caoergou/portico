import { equivalentText, FundingEvidence, FundingLabel, fundingPath } from "./funding"
import * as React from "react"
import { KeyRound, Shield, ShieldAlert, ShieldCheck, ShieldOff } from "lucide-react"

import { IPPlace } from "@/components/ip-place"
import { BudgetRefusalInfo } from "@/components/budget-refusal"
import { ServiceAccountName } from "@/components/service-account"
import { Heading } from "@/components/heading"
import { CopyID, useCopyFeedback } from "@/components/copy-id"
import { Facts, Section, type Fact } from "@/components/facts"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { en } from "@/i18n/en"
import { clientName } from "@/lib/client-name"
import { currencyCode, formatMoney, inDisplay, toDisplay } from "@/lib/currency"
import { keepInboxReturn } from "@/lib/inbox-return"
import { INLINE_LINK } from "@/lib/inline-link"
import { ruleName } from "@/lib/guardrail-rules"
import { exactDuration } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { Time } from "@/components/time"
import { CostTable, dimName } from "../usage/cost-table"
import { Adjustments } from "./adjustments"
import { exactBill, isTest, itemized, model, recordsAttempts, redacted, requestName, type Attempt, type Trace, type WireText } from "./data"
import { fromConsole, OriginLine, TestNote } from "./origin"
import { fileSize, readableJSON } from "./format"
import { formatExactMicros, formatFxRate } from "./billing-data"
import { Cause, costKnown, costText, planSettlement, formatEgress, formatProtocol, formatServiceTier, pendingReason } from "./detail"

type Key = keyof typeof en
type T = ReturnType<typeof useI18n>["t"]

// What the cost is and why it is pending are two facts.
function reasonFact(row: Trace, t: T): Fact[] {
  const value = pendingReason(row, t)
  return value ? [{ label: t("request.cost_pending"), value }] : []
}

const answered = (a: Attempt) => a.http_status !== undefined && a.http_status >= 200 && a.http_status < 300

// A Latin name keeps a space on both sides, also in text that has none of its own.
// tidy() removes the spaces that turn out to be double or at an end.
function useName() {
  const { t } = useI18n()
  return (name?: string) => (name || t("request.provider")).replace(/^(?=[!-~])/, " ").replace(/([!-~])$/, "$1 ")
}
const tidy = (text: string) => text.replace(/ {2,}/g, " ").trim()

function Headline({ row }: { row: Trace }) {
  const { t, locale } = useI18n()
  const name = useName()
  const seen = row.observed ?? { kind: "not_recorded" }
  const account = name(seen.account)
  const after = exactDuration(seen.after_ms ?? 0, locale, t)
  const status = seen.http_status ?? 0
  let text: string
  if (row.details_unrecorded) text = t("request.test_not_recorded")
  else switch (seen.kind) {
    case "ok": text = (row.attempts?.length ?? 0) > 1 ? t("request.ok_after_switch", account) : t("request.ok"); break
    case "http_error": case "error_in_reply": case "unusable_reply": text = t(`request.${seen.kind}`, account, status); break
    case "client_canceled": text = t("request.client_canceled", after); break
    case "provider_closed": case "gateway_timeout": text = t(`request.${seen.kind}`, account, after); break
    case "not_connected": {
      const key = `request.stage.${seen.stage}`
      text = t(key in en ? key as Key : "request.stage.connect", account)
      break
    }
    case "running": case "not_sent": case "tool_failed": text = t(`request.${seen.kind}`); break
    default: text = t("request.not_recorded")
  }
  text = tidy(text).replace(/^[a-z]/, (c) => c.toUpperCase())
  // Only the observed status has a color.
  const mark = seen.kind === "ok" ? t("request.ok").trim() : `HTTP ${status}`
  const tone = seen.kind === "ok" ? "text-success" : "text-destructive"
  const at = seen.kind === "ok" || status >= 300 ? text.indexOf(mark) : -1
  return <Heading level={2} headline data-testid="request-headline" data-kind={seen.kind}>
    {at < 0 ? text : <>{text.slice(0, at)}<span className={tone}>{mark}</span>{text.slice(at + mark.length)}</>}
  </Heading>
}

function person(row: Trace, names: Map<string, string>, t: T): React.ReactNode {
  if (row.service_account) return <ServiceAccountName id={row.user} account={row.service_account} href={"/people?" + new URLSearchParams({ services: row.user })} />
  if (names.has(row.user)) {
    return <a href={"/people/" + encodeURIComponent(row.user)} className={INLINE_LINK}>{names.get(row.user)}</a>
  }
  return names.get(row.user) ?? (names.size ? t("request.former_member") : "")
}

// Says what the check did, also when it found nothing or did not run.
function Guardrail({ row }: { row: Trace }) {
  const { t } = useI18n()
  const { guardrail_action: action = "", redacted_count: count = 0 } = row
  const replaced = redacted(row)
  const detail = `traces.guardrailDetail.${action}`
  const kinds = Object.entries(row.guardrail_matches ?? {})
  const [Icon, tone, ink] = replaced ? [ShieldCheck, "bg-success-soft", "text-success"]
    : action === "off" ? [ShieldOff, "bg-destructive-soft", "text-destructive"]
      : count ? [ShieldAlert, "bg-warning-soft", "text-warning"]
        : [action === "exempt" ? ShieldOff : Shield, "bg-muted", "text-muted-foreground"]
  const title = count ? t(replaced ? "traces.guardrailRedacted" : "traces.guardrailCount", count)
    : t(action === "off" ? "traces.guardrailOff" : action === "exempt" ? "traces.guardrailExempt" : "traces.guardrailNone")
  return <section data-testid="request-guardrail" data-action={action} aria-label={t("traces.guardrailTitle")} className={`mt-4 flex gap-3 rounded-lg p-4 ${tone}`}>
    <Icon aria-hidden className={`mt-0.5 size-5 shrink-0 ${ink}`} />
    <div className="min-w-0 flex-1">
      <div className="flex items-baseline justify-between gap-4">
        <Heading level={3} className={count ? ink : undefined}>{title}</Heading>
        <a href="/settings?tab=guardrails" className="shrink-0 font-medium text-primary underline-offset-4 hover:underline">{t("traces.guardrailRules")}</a>
      </div>
      {!!count && detail in en && <p className="mt-0.5 text-foreground">{t(detail as Key)}</p>}
      {kinds.length > 0 && <ul className="mt-2.5 flex flex-wrap gap-2">
        {kinds.map(([c, n]) => <li key={c} className="inline-flex items-center gap-1.5 rounded-md bg-background px-2 py-1 text-xs font-semibold text-foreground first-letter:uppercase">
          <KeyRound aria-hidden className={`size-3.5 ${ink}`} />{ruleName(c, t)}{count > 1 && <span className="tabular-nums text-muted-foreground">× {n}</span>}
        </li>)}
      </ul>}
      {!!row.guardrail_unchecked?.length && <p className="mt-1.5 text-foreground">
        {t("traces.guardrailUnchecked", row.guardrail_unchecked.map((c) => ruleName(c, t)).join(t("guardrail.separator")))}
      </p>}
    </div>
  </section>
}

function callFacts(row: Trace, a: Attempt | undefined, t: T, locale: string): Fact[] {
  const facts: Fact[] = []
  if (row.upload) facts.push({ label: t("request.upload"), value: `${exactDuration(row.upload.ms, locale, t)} · ${fileSize(row.upload.bytes, locale)}` })
  if (a) {
    const mode = a.stream === undefined ? "" : ` · ${t(a.stream ? "request.streaming" : "request.not_streaming")}`
    if (a.client_protocol) facts.push({ label: t("request.client_protocol"), value: formatProtocol(a.client_protocol) + mode })
    if (a.protocol) {
      // Both sides stream or neither does, so one line says it.
      const text = formatProtocol(a.protocol) + (a.client_protocol ? "" : mode)
      facts.push({ label: t("request.provider_protocol"), value: a.converted ? t("request.converted", text) : text })
    }
    if (a.request_line) facts.push({ label: t("request.address"), value: a.request_line, mono: true })
    if (a.upstream_model) facts.push({ label: t("request.model_id"), value: a.upstream_model, mono: true })
  }
  return facts
}

// One call without an answer: when each step was reached.
function timeline(a: Attempt, t: T, locale: string, account: string): Fact[] {
  const steps: [number, string][] = [[0, tidy(t("request.step.start", account))]]
  const { connected_ms: connected, sent_ms: sent, replied_ms: replied } = a
  if (connected !== undefined && sent !== undefined && sent - connected < 100) steps.push([sent, t("request.step.connected_sent")])
  else {
    if (connected !== undefined) steps.push([connected, t("request.step.connected")])
    if (sent !== undefined) steps.push([sent, t("request.step.sent")])
  }
  if (replied !== undefined && a.http_status) steps.push([replied, t("request.step.replied", a.http_status)])
  if (a.first_byte_ms !== undefined) steps.push([a.first_byte_ms, t("request.step.first")])
  const who = { client: "client", provider: "provider", gateway_timeout: "gateway" }[a.ended_by ?? ""] as "client" | "provider" | "gateway" | undefined
  if (who && a.latency_ms !== undefined) steps.push([a.latency_ms, t(replied === undefined ? `request.step.${who}_nothing` : `request.step.${who}`)])
  return steps.map(([ms, text]) => ({ label: exactDuration(ms, locale, t), value: text }))
}

function attemptResult(a: Attempt, t: T, locale: string, name: (s?: string) => string): React.ReactNode {
  const good = answered(a) && a.status === "ok"
  const stage = `request.stage.${a.failure_stage}`
  const reason = a.ended_by === "client" ? t("request.canceled")
    : a.ended_by === "provider" ? t("request.step.provider") : a.ended_by === "gateway_timeout" ? t("request.step.gateway")
      : !a.http_status && stage in en ? tidy(t(stage as Key, name(a.account_name)))
        : a.failure_class && `cause.short.${a.failure_class}` in en ? t(`cause.short.${a.failure_class}` as Key) : ""
  return <>
    {!!a.http_status && <span className={good ? "text-success" : a.ended_by ? undefined : "text-destructive"}>HTTP {a.http_status}</span>}
    {[a.latency_ms !== undefined && [exactDuration(a.latency_ms, locale, t), a.first_byte_ms !== undefined && t("request.first_token_after", exactDuration(a.first_byte_ms, locale, t))]
      .filter(Boolean).join(t("request.comma")), reason].filter(Boolean).map((part, i) => <React.Fragment key={i}>{(i > 0 || !!a.http_status) && " · "}{part}</React.Fragment>)}
  </>
}

const MARKS = /⟦(key removed|member input removed)⟧/g

// The gateway's marks for removed text, in the reader's language.
function Marked({ text }: { text: string }) {
  const { t } = useI18n()
  return <>{text.split(MARKS).map((part, i) => i % 2 === 0 ? part
    : <span key={i} className="rounded-sm bg-border px-1 whitespace-nowrap text-muted-foreground">{t(part === "key removed" ? "request.key_removed" : "request.input_removed")}</span>)}</>
}

function Wire({ title, text }: { title: string; text: WireText }) {
  const { t, locale } = useI18n()
  const { state, copy: copyPlain } = useCopyFeedback()
  const head = [text.start, ...(text.headers ?? [])].join("\n")
  const size = fileSize(text.bytes, locale)
  const omitted = `request.omitted.${text.omitted}`
  const note = text.omitted ? t(omitted in en ? omitted as Key : "request.reply_not_recorded")
    : !text.body ? t("request.empty_body") : text.cut ? t("request.cut", size) : ""
  async function copy() {
    const plain = [head, text.body].filter(Boolean).join("\n\n")
      .replace(MARKS, (_, mark) => `[${t(mark === "key removed" ? "request.key_removed" : "request.input_removed")}]`)
    await copyPlain(plain)
  }
  return <Section title={title} action={<span className="inline-flex items-center gap-2">
    <span role="status" className="text-xs text-muted-foreground">{state === "copied" ? t("request.copied") : state === "failed" ? t("request.copy_failed") : ""}</span>
    <Button type="button" variant="outline" size="sm" aria-label={t("request.copy_text", title)} onClick={copy}>{t("request.copy")}</Button>
  </span>}>
    <pre data-testid="wire-text" className="mt-2 rounded-lg bg-muted p-3.5 font-mono text-xs leading-5 whitespace-pre-wrap text-foreground wrap-anywhere">
      <Marked text={head} />{text.body && <>{"\n\n"}<Marked text={readableJSON(text.body)} /></>}
    </pre>
    {note && <p className="mt-1 text-xs text-muted-foreground">{note}</p>}
  </Section>
}

// The ledger keeps the supplier total and an approximate rate. Today's
// display settings apply only to the breakdown, never to the settlement.
function recordedCharge(row: Trace, t: T): { facts: Fact[]; hasOriginal?: boolean } {
  const { native_currency: source, native_cost_micros: original, currency, microdollars: settled, fx_rate_bps: rate } = row
  const partial = row.charge === "unpriced_search_fee"
  if ((!costKnown(row) && !partial) || planSettlement(row)) return { facts: [] }
  const facts: Fact[] = []
  for (const code of Object.keys(exactBill(row).cost)) {
    const [target, value] = toDisplay(1, code)
    if (code !== target && Number.isFinite(value) && value > 0) {
      facts.push({ label: t("request.display_rate"), value: `1 ${code} ≈ ${Number(value.toPrecision(8))} ${target}` })
    }
  }
  if (!currencyCode(source) || original == null || !Number.isSafeInteger(original) || original < 0 ||
    (source === "USD" && !facts.length)) return { facts }
  const charge = { label: t(partial ? "request.priced_part" : "request.original_charge"), value: formatExactMicros(original, source) }
  if (source === currency) return { hasOriginal: true, facts: [charge, ...facts] }
  if (currency !== "USD" || settled == null || !Number.isSafeInteger(settled) || settled < 0) return { facts }
  return { hasOriginal: true, facts: [charge,
    { label: t("request.usd_charge"), value: formatExactMicros(settled, currency) },
    { label: t("request.recorded_rate"), value: rate != null && Number.isSafeInteger(rate) && rate > 0
      ? `1 ${source} ≈ ${formatFxRate(rate)} USD` : t("request.rate_missing") },
    ...facts] }
}

function usageFacts(row: Trace, a: Attempt | undefined, t: T, locale: string, several: boolean, charges: Fact[], costAction?: React.ReactNode): Fact[] {
  const labels = new Map<string, Key>([["input_tokens", "traces.input"], ["output_tokens", "traces.output"],
    ["cache_read_tokens", "traces.read"], ["cache_write_tokens", "traces.write"]])
  const tokens = row.dims?.filter((d) => labels.has(d.dim)).map((d) => `${t(labels.get(d.dim)!)} ${d.quantity.toLocaleString(locale)}`)
  const facts = [...charges]
  if (!itemized(row)) {
    if (tokens?.length) facts.push({ label: t("request.tokens"), value: tokens.join(" · ") })
    // The cost says that a search fee is missing. Nobody counted the searches.
    for (const d of row.dims ?? []) if (!labels.has(d.dim) && d.dim !== "unpriced_search_fee") facts.push({ label: dimName(d.dim, false, t), value: d.quantity.toLocaleString(locale) })
    const amount = costText(row, t)
    const estimated = planSettlement(row) && row.subscription_estimate
    facts.push({ label: planSettlement(row) ? t("vendors.fundPlan") : t("request.cost"),
      value: estimated ? <details>
        <summary className="cursor-pointer">{amount}</summary>
        <p className="mt-1 text-xs text-muted-foreground">{t("vendors.fundEstimateBasis")}</p>
      </details> : costAction ? <>{amount} {costAction}</> : amount })
  }
  const equivalent = row.funding && equivalentText(row.funding, t)
  if (equivalent && !row.subscription_estimate) facts.push({ label: t("vendors.fundCompare"), value: equivalent })
  facts.push(...reasonFact(row, t))
  // The steps already say it when there are several.
  if (a?.first_byte_ms !== undefined && !several) facts.push({ label: t("request.first_token"), value: exactDuration(a.first_byte_ms, locale, t) })
  if (row.billed_service_tier && row.billed_service_tier !== "standard") facts.push({ label: t("request.tier"), value: formatServiceTier(row.billed_service_tier, t) })
  if (row.context_tier_applied) facts.push({ label: t("request.context_tier"), value: row.context_tier_applied })
  return facts
}

function providerID(a: Attempt, t: T): Fact {
  const label = t("request.provider_id")
  if (a.provider_request_id) return { label, value: <ID id={a.provider_request_id} copyLabel={t("request.copy_provider_id")} manualLabel={t("request.manual_provider_id")} /> }
  return { label, value: t(a.http_status ? "request.no_id" : "request.no_reply_id") }
}

function heldUntil(row: Trace, t: T, time: ReturnType<typeof useTime>) {
  const hold = row.hold!
  const [[currency, amount]] = Object.entries(inDisplay({ [hold.currency]: hold.amount / 1e6 }))
  // The day is only needed when it is not the day of the request.
  return t("request.held_until", formatMoney(amount, currency), time.day(hold.held_until) === time.day(row.time) ? time.clock(hold.held_until) : time.full(hold.held_until))
}

// The copy button is taller than a line of text, so it reaches into the row's padding.
function ID({ id, copyLabel, manualLabel }: { id: string; copyLabel?: string; manualLabel?: string }) {
  return <span className="-my-1.5 block"><CopyID id={id} copyLabel={copyLabel} manualLabel={manualLabel} /></span>
}

function FormatGuidance({ advice }: { advice: NonNullable<Trace["format_guidance"]> }) {
  const { t } = useI18n()
  const { client_protocol: client, native_protocols: formats, omit_field: field, suggested_model: alternative } = advice
  const facts: Fact[] = [
    { label: t("request.client_format"), value: client ? formatProtocol(client) : t("request.unrecorded") },
    { label: t("request.model_formats"), value: formats?.length ? formats.map(formatProtocol).join(t("cause.join")) : t("request.unrecorded") },
  ]
  if (field) facts.push({ label: t("request.change"), value: t("request.omit", field) })
  if (alternative) facts.push({ label: t("request.alternative"), value:
    <a className={INLINE_LINK} href={"/models/" + encodeURIComponent(alternative)}>{alternative}</a> })
  return <Facts testId="request-format" title={t("request.cannot_convert")} facts={facts} />
}

// The record of one request. Everything is open: what was observed, how the
// provider was called, what happened, usage, and the identifiers.
export function RequestView({ row, names }: { row: Trace; names: Map<string, string> }) {
  const { t, locale } = useI18n()
  const time = useTime()
  const name = useName()
  const attempts = row.attempts ?? []
  const skipped = row.skipped_channels ?? []
  const last = attempts.at(-1)
  const kind = row.observed?.kind ?? "not_recorded"
  const recorded = !!last?.request_line
  const several = attempts.length > 1 || skipped.length > 0
  const timed = ["client_canceled", "provider_closed", "gateway_timeout"].includes(kind)
  const advice = row.format_guidance
  const linkedModel = isTest(row) ? row.requested_model : advice ? advice.managed_model
    : row.capability.startsWith("model:managed/") ? row.capability.slice("model:managed/".length) : undefined
  const reasonShowsSetPrice = !attempts.length && !advice && row.cause === "price" && !!linkedModel
  const setPriceLink = (row.charge === "unpriced" || row.cause === "price") && linkedModel
    ? <a href={"/models/" + encodeURIComponent(linkedModel)} className={INLINE_LINK}>{t("request.set_price")}</a>
    : undefined
  // 若原因行已挂上「设置价格」，费用行不再重复出现第二个相同链接。
  const costSetPrice = reasonShowsSetPrice ? undefined : setPriceLink
  const subtitle = [linkedModel
    ? <a href={"/models/" + encodeURIComponent(linkedModel)} className={INLINE_LINK}>{model(row)}</a> : requestName(row, t) || t("request.model_unrecorded"),
    // Without a model, the account is the way on from a test.
    isTest(row) && !row.requested_model && last?.connection_id && last.account_name && <a href={"/vendors/" + encodeURIComponent(last.connection_id)} className={INLINE_LINK}>{last.account_name}</a>,
    <Time value={row.time} className="whitespace-nowrap" />,
    !timed && row.latency_ms !== undefined && kind !== "not_sent" && exactDuration(row.latency_ms, locale, t)].filter(Boolean)

  const source: Fact[] = []
  if (row.funding?.subscription_id) {
    const sourceInfo = row.funding
    const actual = attempts.filter(a => a.failure_stage !== "not_sent" && a.funding?.subscription_id === sourceInfo.subscription_id)
    const description = new Set([sourceInfo.provider, sourceInfo.plan, sourceInfo.product, ...actual.map(a => a.account_name)])
    description.delete(sourceInfo.label)
    source.push({ label: t("vendors.fundSource"), value: <div className="space-y-1">
      <a className={INLINE_LINK} href={fundingPath(row.user, row.funding.subscription_id)}><FundingLabel source={sourceInfo} /></a>
      <p className="text-xs text-muted-foreground">{[...description, t("vendors.fundDebit")].filter(Boolean).join(" · ")}</p>
      {actual.length === 1 && <FundingEvidence source={actual[0].funding!} />}
    </div> })
  } else if (row.funding && row.funding.mode !== "unsent") {
    source.push({ label: t("vendors.fundSource"), value: <FundingLabel source={row.funding} /> })
  }
  // The line below the headline says it for a trial and a test, and who ran a test.
  if (row.origin === "client") source.push({ label: t("request.type"), value: t("request.from_client") })
  const who = !isTest(row) && person(row, names, t)
  if (who) source.push({ label: t("request.member"), value: who })
  // The console has no key and no client of its own to name.
  const internal = fromConsole(row)
  // A key without a name is recorded by its ID, which says nothing here.
  if (!internal && row.key && row.key !== row.key_id) source.push({ label: t("usage.key_label"), value: row.key })
  if (!internal || row.client && row.client !== "other") source.push({ label: t("request.client"), value: row.client ? clientName(row.client, t, row.client_version) : t("request.source_unrecorded") })
  source.push({ label: t("request.ip"), value: row.client_ip ? <>
    <span className="font-mono text-xs leading-5 select-all">{row.client_ip}</span>
    <IPPlace value={row.client_ip_location} explain className="block" />
  </> : t("request.source_unrecorded") })

  const steps: Fact[] = []
  if (!attempts.length && !advice && !row.budget_refusal && row.cause) {
    const action = reasonShowsSetPrice ? setPriceLink
      : row.cause === "rate" ? <a href={keepInboxReturn("/settings")} className={INLINE_LINK}>{t("member.setRate")}</a>
        : undefined
    steps.push({ label: t("request.reason"), value: action ? <><Cause row={row} short /> {action}</> : <Cause row={row} short /> })
  }
  // A tool call has no attempts below, so the recorded text is its only detail.
  if (!attempts.length && !row.budget_refusal && (["unknown", "format"].includes(row.cause ?? "") || !recordsAttempts(row)) && row.error) steps.push({ label: t("cause.recorded"), value: <Marked text={row.error} />, mono: true })
  if (several) {
    for (const a of attempts) {
      const source = a.failure_stage === "not_sent" ? undefined : a.funding
      steps.push({ label: a.account_name || t("status.account"), value: <>
        {attemptResult(a, t, locale, name)}
        {source && <p>{source.subscription_id
          ? <a className={INLINE_LINK} href={fundingPath(row.user, source.subscription_id)}><FundingLabel source={source} /></a>
          : <FundingLabel source={source} />}</p>}
        {source && source.subscription_id && (!row.funding?.subscription_id || attempts.filter(a => a.failure_stage !== "not_sent").length > 1) &&
          <FundingEvidence source={source} />}
      </> })
    }
    skipped.forEach((s, i) => {
      const key = `cause.short.${row.skipped_causes?.[i]}`
      steps.push({ label: s.account_name || t("status.account"), value: t("request.skipped", t(key in en ? key as Key : "cause.short.unknown")) })
    })
  }
  if (last && timed && recorded) steps.push(...timeline(last, t, locale, name(last.account_name)))

  const replies = attempts.filter((a) => a.status !== "ok" && a.http_status && !a.ended_by)
  const sent = last?.attempt_id ? row.exchanges?.[last.attempt_id]?.request : undefined
  const charge = recordedCharge(row, t)
  const usage = row.dims?.length || kind === "ok" ? usageFacts(row, last, t, locale, several, charge.facts, costSetPrice) : []
  const usageSection = <>
    <Facts testId="request-usage" title={t("request.usage")} facts={usage} />
    {itemized(row) && <>
      <CostTable dims={row.dims!} cost={costText(row, t)} saved={row.cache_saved}
        totalLabel={charge.hasOriginal ? t("request.before_rounding") : undefined} />
      {costSetPrice && <p className="mt-1">{costSetPrice}</p>}
    </>}
  </>
  const adjustments = row.adjustments?.map((call, i) => <Adjustments key={i} items={call.items} account={attempts.length > 1 ? call.account || t("request.provider") : undefined} />)
  const plain = kind === "ok" && !several
  // What an older version did not record is said once.
  const unrecorded = last && !recorded ? [t("request.address"), ...(last.provider_request_id ? [] : [t("request.provider_id")])] : []

  const other: Fact[] = [{ label: t("status.id"), value: <ID id={row.request_id} /> }]
  if (last) {
    if (recorded || last.provider_request_id) other.push(providerID(last, t))
    if (last.account_name) other.push({
      label: t("request.account"),
      value: last.connection_id
        ? <a href={"/vendors/" + encodeURIComponent(last.connection_id)} className={INLINE_LINK}>{last.account_name}</a>
        : last.account_name,
    })
    const network = formatEgress(last.egress, last.egress_name, t)
    if (network) other.push({ label: t("request.network"), value: network })
    const stayed = `request.stayed.${last.not_switched}`
    if (last.not_switched && stayed in en) other.push({ label: t("request.stayed"), value: t(stayed as Key) })
  }
  if (!usage.length && !itemized(row) && kind !== "running") {
    other.push(...charge.facts, { label: t("request.cost"), value: costSetPrice ? <>{costText(row, t)} {costSetPrice}</> : costText(row, t) }, ...reasonFact(row, t))
  }
  if (unrecorded.length) other.push({ label: t("request.unrecorded"), value: unrecorded.join(t("cause.join")) })
  if (row.hold) other.push({
    label: t("request.held"),
    value: !row.service_account && names.has(row.user)
      ? <>{heldUntil(row, t, time)} <a href={"/people/" + encodeURIComponent(row.user)} className={INLINE_LINK}>{t("request.manage_holds")}</a></>
      : heldUntil(row, t, time),
  })

  return <div data-state="ready">
    <Headline row={row} />
    <OriginLine row={row} names={names} />
    <p className="mt-1 text-muted-foreground">{subtitle.map((part, i) => <React.Fragment key={i}>{part}{i < subtitle.length - 1 && "\u00a0· "}</React.Fragment>)}</p>
    <TestNote row={row} />
    {row.budget_refusal && <div className="mt-4">
      <BudgetRefusalInfo value={row.budget_refusal} reason={<Cause row={row} short />} sender={{ user: row.user, service: !!row.service_account }} />
    </div>}
    {advice && <FormatGuidance advice={advice} />}
    <Facts testId="request-origin" title={t("request.origin")} facts={source} />
    {row.guardrail_action && <Guardrail row={row} />}
    {plain && usageSection}
    {plain && adjustments}
    <Facts testId="request-call" title={t("request.call")} facts={callFacts(row, last, t, locale)} />
    {!plain && adjustments}
    <Facts testId="request-steps" title={t(advice ? "request.technical" : "request.steps")} facts={steps} />
    {replies.map((a, i) => {
      const reply = a.attempt_id ? row.exchanges?.[a.attempt_id]?.reply : undefined
      const title = attempts.length > 1 ? tidy(t("request.reply_of", name(a.account_name))) : t("request.reply")
      return reply ? <Wire key={i} title={title} text={reply} />
        : <Section key={i} title={title}><p className="mt-2 text-muted-foreground">{t("request.reply_not_recorded")}</p></Section>
    })}
    {sent && <Wire title={t("request.sent")} text={sent} />}
    {!plain && usageSection}
    <Facts testId="request-other" title={t("request.other")} facts={other} />
  </div>
}
