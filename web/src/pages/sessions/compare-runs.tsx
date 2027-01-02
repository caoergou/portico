import { useEffect, useRef, useState } from "react"
import { ArrowRight, ChevronRight } from "lucide-react"
import { Heading } from "@/components/heading"
import { Pager } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { NativeSelect } from "@/components/ui/native-select"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { estimatedCharges } from "@/lib/charge"
import { compareMicros, formatMoney, money, toDisplay, unitMoney } from "@/lib/currency"
import { useTime } from "@/lib/time-zone"
import { Outcome } from "../traces/detail"
import { amount as preciseAmount, charge, ratio, size, type Detail, type Step } from "./data"
import { compareRuns, difference, earlier, type Facts } from "./comparison"

const units = { input_tokens: "traces.input", output_tokens: "traces.output", cache_read_tokens: "traces.read", cache_write_tokens: "traces.write" } as const
const dims = Object.keys(units) as (keyof typeof units)[]
const amount = (micros: number | undefined, code: string) => micros === undefined ? "—" : money(micros / 1e6, code)

// Rounding up would overstate a minimum, so whole cents are cut off.
function minimum(micros: number, code: string) {
  const [shown, value] = toDisplay(micros, code)
  let floor = Math.round(value)
  if (compareMicros(floor, shown, micros, code) === 1) floor--
  const cents = Math.floor(floor / 1e4)
  return cents ? formatMoney(cents / 100, shown) : preciseAmount(floor, shown)
}

function Change({ change, code, pending, headline = false }: {
  change: ReturnType<typeof difference>; code: string; pending: boolean; headline?: boolean
}) {
  const { t } = useI18n()
  if (!change) return <span className="text-muted-foreground">{t(pending ? "compare.incomplete" : "compare.noAmount")}</span>
  const { micros, atLeast } = change
  const value = (micros > 0 ? "+" : micros < 0 ? "−" : "") +
    (atLeast ? minimum : amount)(Math.abs(micros), code)
  const style = headline ? "text-base font-semibold text-primary" : micros ? "text-sm font-semibold" : "text-sm text-muted-foreground"
  return <span className={style}>{atLeast ? t("compare.atLeast", value) : value}</span>
}

function Metrics({ before, now, runs }: { before: Facts; now: Facts; runs?: Detail[] }) {
  const { t, locale } = useI18n()
  const sides = [before, now]
  function row(name: string, values: (number | string)[]) {
    return <TableRow key={name}><TableCell className="text-muted-foreground">{name}</TableCell>
      {values.map((v, i) => <TableCell key={i} className="text-right">{v}</TableCell>)}</TableRow>
  }
  function count(field: keyof typeof units | "attempt_count" | "retries") {
    return sides.map(({ steps }) => {
      const values = steps.flatMap(s => s[field] ?? [])
      if (!values.length) return "—"
      const total = values.reduce((sum, n) => sum + BigInt(n), 0n)
      return new Intl.NumberFormat(locale).format(total) + (values.length < steps.length ? "*" : "")
    })
  }
  const all = [...before.steps, ...now.steps]
  const mix = new Set(all.map(s => s.model))
  return <Table className="table-fixed text-xs [&_td]:whitespace-normal [&_th]:text-right">
    <TableHeader><TableRow><TableHead /><TableHead>{t("compare.previous")}</TableHead><TableHead>{t("compare.current")}</TableHead></TableRow></TableHeader>
    <TableBody>
      {row(t("usage.calls"), sides.map(s => s.steps.length))}
      {row(t("compare.attempts"), count("attempt_count"))}
      {all.some(s => s.retries) && row(t("sessions.retries"), count("retries"))}
      {row(t("usage.input_total"), count("input_tokens"))}
      {row(t("usage.output"), count("output_tokens"))}
      {row(t("traces.read"), count("cache_read_tokens"))}
      {all.some(s => s.cache_write_tokens != null) && row(t("traces.write"), count("cache_write_tokens"))}
      {runs && row(t("usage.cache"), runs.map(({ session }) => ratio(session, locale)))}
      {runs && row(t("compare.coverage"), runs.map(({ session: s }) => s.cache_input_reports + " / " + s.requests))}
      {(runs || mix.size > 1) && row(t("usage.model"), sides.map(({ steps }) => {
        const models = new Map<string, number>()
        for (const s of steps) models.set(s.model, (models.get(s.model) ?? 0) + 1)
        return Array.from(models, ([name, n]) => (name || t("compare.unassigned")) + " × " + n).join(", ") || "—"
      }))}
      {!runs && <TableRow><TableCell colSpan={3} className="pt-4 font-medium">{t("compare.rates")}</TableCell></TableRow>}
      {!runs && dims.map(dim => {
        if (dim === "cache_write_tokens" && !all.some(s => s.rates?.some(r => r.dim === dim))) return null
        return row(t(units[dim]), sides.map(({ steps }) => {
          const prices = steps.map(s => s.rates?.filter(r => r.dim === dim) ?? [])
          const values = new Set(prices.flat().map(r => unitMoney(r.unit_price * 1e6, r.currency)))
          return values.size ? [...values].join(", ") + (prices.some(p => !p.length) ? "*" : "") : "—"
        }))
      })}
    </TableBody>
  </Table>
}

type Labels = Map<string, string>
function LabelEditor({ runs, labels, apply }: { runs: Detail[]; labels: Labels; apply: (next: Labels) => void }) {
  const { t } = useI18n()
  const [page, move] = useState(0)
  const [draft, edit] = useState(labels)
  return <div className="space-y-3">
    <p className="text-muted-foreground">{t("compare.local")}</p>
    <div className="grid grid-cols-2 gap-3">{runs.map(({ session, steps }, i) => <div key={session.id} className="space-y-2">
      <Heading level={4}>{t(i ? "compare.current" : "compare.previous")}</Heading>
      {steps.slice(page * size, (page + 1) * size).map((s, j) => <label className="block" key={s.request_id}>
        <span className="block truncate" title={s.request_id}>{page * size + j + 1} · {s.request_id}</span>
        <Input autoComplete="off" maxLength={64} placeholder={s.model} value={draft.get(s.request_id) ?? ""}
          onChange={e => edit(new Map(draft).set(s.request_id, e.target.value))} />
      </label>)}
    </div>)}</div>
    <Pager page={page} total={Math.max(...runs.map(r => r.total))} size={size} onPage={move} />
    <Button onClick={() => apply(draft)}>{t("compare.apply")}</Button>
  </div>
}

type Open = (step: Step, button: HTMLButtonElement) => void
function Requests({ before, now, open }: { before: Facts; now: Facts; open: Open }) {
  const { t } = useI18n()
  const [page, move] = useState(0)
  const steps = [...now.steps, ...before.steps]
  return <details className="group/requests border-t" data-requests="">
    <summary className="flex min-h-11 cursor-pointer items-center gap-2 font-medium">
      <ChevronRight className="size-4 group-open/requests:rotate-90" />{t("traces.show", steps.length)}
    </summary>
    {steps.slice(page * size, (page + 1) * size).map((s, i) => <Button key={s.request_id} variant="ghost" data-compare-request={s.request_id}
      className="h-auto w-full flex-wrap justify-start gap-x-3 gap-y-1 px-0 py-3 text-left text-xs font-normal whitespace-normal"
      onClick={e => open(s, e.currentTarget)}>
      <span className="text-muted-foreground">{t(page * size + i < now.steps.length ? "compare.current" : "compare.previous")}</span>
      <code className="min-w-0 flex-1 text-primary">{s.request_id}</code>
      <Outcome status={s.status} cause={s.reason} />
      {s.retries > 0 && <span>{t("sessions.retries")} · {s.retries}</span>}
      <span>{charge(s, t)}</span>
    </Button>)}
    <Pager page={page} total={steps.length} size={size} onPage={move} />
  </details>
}

export function CompareRuns({ previous, current, hidden, open }: {
  previous: Detail; current: Detail; hidden: boolean; open: (step: Step) => void
}) {
  const { t, locale } = useI18n()
  const time = useTime()
  const [currency, select] = useState("")
  const [labels, setLabels] = useState<Labels>(new Map())
  const [editing, edit] = useState(false)
  const restore = useRef<HTMLButtonElement | null>(null)
  useEffect(() => {
    if (!hidden) {
      restore.current?.focus()
      restore.current = null
    }
  }, [hidden])
  const result = earlier(previous.session, current.session) && compareRuns(previous, current, labels)
  if (!result) return <p role="alert" className="text-warning">{t("compare.changed")}</p>
  const { before, now, codes, rank } = result
  const code = codes.includes(currency) ? currency : codes[0]
  const total = now.amounts[code]
  // The comparison has every step, but only shows one billing currency at a time.
  function sideAmount(side: Facts) {
    const estimated = side.steps.filter(s => s.currency === code && s.cost_estimated).length
    return <span>{amount(side.amounts[code], code)}
      {!!estimated && <span className="block text-xs font-normal text-muted-foreground">{estimatedCharges(estimated, t)}</span>}
    </span>
  }
  const pending = (count: number) => t(count === 1 ? "sessions.pending" : "compare.pending", count)
  const runs = [previous, current]
  function show(step: Step, button: HTMLButtonElement) {
    restore.current = button
    open(step)
  }
  return <section hidden={hidden} className="space-y-4 py-4 text-xs" data-testid="cost-delta">
    {codes.length > 1 && <div className="flex flex-wrap items-center gap-2 text-muted-foreground"><NativeSelect aria-label={t("compare.currency")} value={code} onChange={e => select(e.target.value)}>
      {codes.map(c => <option key={c}>{c}</option>)}
    </NativeSelect><span>{t("compare.currencies", code)}</span></div>}
    <div className="rounded-lg bg-muted/60 px-3 pt-3">
      <div className="grid grid-cols-3 gap-2">
        {[before, now].map((side, i) => <div key={i}>
          <Heading level={4}>{t(i ? "compare.current" : "compare.previous")}</Heading>
          <p className="my-1 text-base font-semibold">{sideAmount(side)}</p>
          <span className="text-muted-foreground">{time.day(previous.session.started_at) === time.day(current.session.started_at) ? time.row(runs[i].session.started_at) : time.date(runs[i].session.started_at)}</span>
          {side.pending > 0 && <p className="text-warning">{pending(side.pending)}</p>}
        </div>)}
        <div className="text-right">
          <Heading level={4}>{t("compare.change")}</Heading>
          <p className="my-1"><Change headline change={difference(before, now, code)} code={code} pending={!!(before.pending || now.pending)} /></p>
        </div>
      </div>
      <details className="group mt-3 border-t" data-usage="">
        <summary className="flex min-h-11 cursor-pointer items-center gap-1 font-medium">
          <ChevronRight className="size-4 group-open:rotate-90" />{t("compare.usage")}
        </summary>
        <Metrics before={before} now={now} runs={runs} />
        <p className="py-2 text-muted-foreground">{t("compare.missing")}</p>
      </details>
    </div>
    {(before.pending + now.pending > 0) && <p className="text-warning">{t("compare.partial")}</p>}
    <div>
      <div className="flex items-center justify-between gap-2 border-b pb-2">
        <Heading level={3}>{t("compare.contributors")}</Heading>
        <Button variant="ghost" size="sm" data-testid="label-steps" onClick={() => edit(!editing)}>
          {t(editing ? "compare.cancel" : "compare.label")}
        </Button>
      </div>
      {editing ? <LabelEditor runs={runs} labels={labels} apply={next => { setLabels(next); edit(false) }} /> :
        <div className="divide-y">{rank(code).map(row => {
          const value = row.now.amounts[code]
          const unnamedAmount = !row.name && (row.before.amounts[code] !== undefined || value !== undefined)
          return <details key={row.key} className="group" data-contributor="">
            <summary className="flex cursor-pointer items-center gap-2 py-3">
              <ChevronRight className="size-4 shrink-0 text-muted-foreground group-open:rotate-90" />
              <span className="min-w-0 flex-1 space-y-1">
                <span className="block text-sm font-medium">{row.key.startsWith("label:") && t("compare.step") + " · "}{row.name || t("compare.unassigned")}</span>
                <span className="flex flex-wrap items-center gap-x-4 overflow-hidden text-muted-foreground">
                  <span className="flex flex-wrap items-center gap-2">
                    {sideAmount(row.before)} <ArrowRight className="size-3" aria-hidden /> {sideAmount(row.now)}
                  </span>
                  {/* The divider sits in the gap, outside the line when the share wraps. */}
                  {total > 0 && value !== undefined && <span className="relative before:absolute before:inset-y-0 before:-start-2 before:w-px before:bg-border">
                    {t(now.pending ? "compare.knownShare" : "compare.share", (value / total).toLocaleString(locale, { style: "percent", maximumFractionDigits: 2 }))}
                  </span>}
                </span>
                {[row.before, row.now].map((side, i) => side.pending > 0 && <span key={i} className="block text-warning">
                  {t("compare.sidePending", t(i ? "compare.current" : "compare.previous"), pending(side.pending))}
                </span>)}
              </span>
              <span className="max-w-2/5 text-right">
                {unnamedAmount ? <span className="text-muted-foreground">{t("compare.notCompared")}</span>
                  : <Change change={row.change} code={code} pending={!!(row.before.pending || row.now.pending)} />}
              </span>
            </summary>
            <div className="pb-2 pl-6">
              <Metrics before={row.before} now={row.now} />
              <p className="py-2 text-muted-foreground">{t("compare.missing")}</p>
              <Requests before={row.before} now={row.now} open={show} />
            </div>
          </details>
        })}</div>}
    </div>
    <p className="text-muted-foreground">{t("compare.scope")}</p>
  </section>
}
