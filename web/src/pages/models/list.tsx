import * as React from "react"

import { Button } from "@/components/ui/button"
import { Tooltip, TooltipContent, TooltipTrigger } from "@/components/ui/tooltip"
import { useI18n } from "@/i18n"
import { currencyCode, displayCurrency, toDisplay, unitAmount } from "@/lib/currency"
import { PortalErrorView } from "@/components/portal"
import { demoMessage, originMismatch, PortalError } from "@/lib/portal"
import { inputOnly } from "@/lib/model-price"
import { exactDuration } from "@/lib/time"
import { tracePath } from "../status/data"
import { speedLabels } from "../vendors/history"
import { modelPath } from "./changes"
import { type Account, type Directory, type Model } from "./data"
import { count, Mark, unpricedEffect } from "./facts"
import { PassedRecords, protocolName, resultTitle, SupplierDot } from "./result"
import { StateDot, stateText } from "../status/verdict"
import { firstSupplier, rowName, suppliersOf, testSupplier, trouble, type Result, type Supplier, type TestOutcome } from "./suppliers"
import { completePrice } from "./validation"

function TotalTime({ summary }: { summary: Model["s"] }) {
  const [open, setOpen] = React.useState(false)
  const i18n = useI18n()
  const { t } = i18n
  const speed = speedLabels(summary, i18n)
  if (speed.state === "none") return null
  return <Tooltip open={open} onOpenChange={setOpen}>
    <TooltipTrigger asChild onClick={event => { event.preventDefault(); setOpen(true) }}>
      <Button variant="ghost" type="button" data-total-time=""
        className="h-auto max-w-full px-0 py-0.5 text-xs font-normal whitespace-normal text-muted-foreground tabular-nums underline decoration-dotted underline-offset-4 max-sm:min-h-11">
        {t("vendors.totalTime")} {speed.total}
      </Button>
    </TooltipTrigger>
    <TooltipContent className="block max-w-64 wrap-anywhere" collisionPadding={12}>
      <p>{t("models.last30Days")}</p>
      <p>{t("vendors.firstToken")} · {speed.first}</p>
      <p>{t("vendors.outputSpeed")} · {speed.output}</p>
    </TooltipContent>
  </Tooltip>
}

const notes = { backup_working: "models.noteBackupWorking", backup_failing: "models.noteBackupFailing" } as const

type RowProps = { model: Model; d: Directory; accounts: Account[]; refresh: () => void; open: () => void }

// The column heading supplies the currency unless a price has no exchange rate.
function listPrice({ price, model_type }: Model["s"]) {
  if (!price || !currencyCode(price.currency)) return
  if (price.input == null || !Number.isFinite(price.input) || price.input < 0) return
  const [currency, input] = toDisplay(price.input, price.currency)
  if (inputOnly(model_type, price.output)) return { text: unitAmount(input), currency, inputOnly: true }
  if (!completePrice(price)) return
  const [, output] = toDisplay(price.output, price.currency)
  return { text: unitAmount(input) + " / " + unitAmount(output), currency, inputOnly: false }
}

export function ModelRow({ model, d, accounts, refresh, open }: RowProps) {
  const { t, locale } = useI18n()
  const { key, s, owners } = model
  const [testing, setTesting] = React.useState(false)
  const [outcome, setOutcome] = React.useState<TestOutcome>()
  const [failedTest, setFailedTest] = React.useState<"models.testNotDone" | ReturnType<typeof demoMessage> | PortalError>()
  const flight = React.useRef<AbortController | null>(null)
  React.useEffect(() => () => flight.current?.abort(), [])
  const suppliers = suppliersOf(model, d, accounts)
  const first = firstSupplier(model, suppliers)
  // A literal account name can look exactly like another name with its model in parentheses.
  // In that row, give every model its own labelled line, including the first choice.
  // Compare the text as it appears, but keep the original spelling in the label.
  const visible = (text: string) => text.replace(/\p{Default_Ignorable_Code_Point}/gu, "").normalize("NFC").trim().replace(/\s+/g, " ")
  const names = new Set(suppliers.map(s => visible(s.name)))
  const separate = suppliers.some(s => s.detail && names.has(visible(rowName(s))))
  function label(supplier: Supplier, suffix = "") {
    // Without a name the supplier falls back to an internal ID. Keep it out of the list.
    if (!supplier.account?.name && !d.channel_status[supplier.row.routes[0].id]?.supplier_name) return null
    if (!separate) return rowName(supplier) + suffix
    return <>{supplier.name}{suffix} <span className="block">{t("models.model")} <code>{supplier.detail || supplier.row.upstream}</code></span></>
  }
  const provider = first && label(first, owners > 1 ? " +" + count(owners - 1) : "")
  const price = listPrice(s)
  const requests = s.requests_30d
  const success = s.success_rate_30d
  const who = suppliers.length > 1 ? t("models.primary") + " " : ""

  async function test() {
    if (testing || !first) return
    const control = new AbortController()
    flight.current = control
    setTesting(true)
    setOutcome(undefined)
    setFailedTest(undefined)
    try {
      const result = await testSupplier(first.row, undefined, control.signal)
      if (control.signal.aborted) return
      setOutcome(result)
      refresh()
    } catch (error) {
      if (!control.signal.aborted) setFailedTest(originMismatch(error) ? error : (error instanceof PortalError ? demoMessage(error.code) : undefined) ?? "models.testNotDone")
    } finally {
      if (!control.signal.aborted) setTesting(false)
    }
  }
  const mark = unpricedEffect(t, s.unpriced_effect, "mark")
  const failed = outcome?.results.find((r) => !r.ok)
  const note = s.supplier_note && s.supplier_note in notes ? t(notes[s.supplier_note as keyof typeof notes]) : ""
  // The backup note says which choice works. It never says which providers are off.
  const others = suppliers.filter(({ status: { status } }) =>
    status !== s.supplier_status && (status === "disabled" || (!note && trouble(status) > 0)))
  const line = (r: Result) => who + (outcome?.works ? protocolName(d, r.protocol) + " " : "") + resultTitle(t, r) + " · " + exactDuration(r.elapsed_ms, locale, t)
  return (
    <li data-model-row={key} className="grid grid-cols-12 items-center gap-x-4 gap-y-1 py-3"
      onClick={event => {
        if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
        const target = event.target as Element
        if (!event.currentTarget.contains(target) || target.closest("button, a:not([data-model])")) return
        if (!target.closest("a") && window.getSelection()?.toString()) return
        event.preventDefault()
        open()
      }}>
      <div data-row-main="" className="col-span-9 flex min-w-0 items-start gap-2 @4xl:col-span-4">
        <span className="mt-0.5 shrink-0 max-sm:mt-3.5"><Mark s={s} /></span>
        <div className="min-w-0">
          <a href={modelPath(key)} data-model={key} data-row-title=""
            className="inline-flex max-w-full scroll-mt-20 items-center font-mono font-semibold wrap-anywhere text-primary focus-visible:outline-2 focus-visible:outline-ring"
            onKeyDown={event => {
              if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return
              event.preventDefault()
              const links = [...event.currentTarget.closest("ul")!.querySelectorAll<HTMLAnchorElement>("a[data-model]")]
              links[links.indexOf(event.currentTarget) + (event.key === "ArrowDown" ? 1 : -1)]?.focus()
            }}>{key}</a>
          <p className="text-xs wrap-anywhere text-muted-foreground">
            {provider || (owners === 1 ? t("models.single") : t("models.providers", owners))}
            {s.retired && " · " + t("vendors.retired")}
          </p>
          <TotalTime summary={s} />
        </div>
      </div>
      <p className="col-span-12 text-sm wrap-anywhere tabular-nums @max-4xl:order-last @4xl:col-span-2 @4xl:text-end">
        {price ? <>
          {price.text}{price.currency === displayCurrency() ? <span className="@4xl:hidden"> {price.currency}</span> : " " + price.currency}
          <span className="text-xs text-muted-foreground @4xl:hidden"> {t("models.unit")}</span>
          {price.inputOnly && <span className="text-xs text-muted-foreground"> · {t("models.inputOnly")}</span>}
        </> : <span className="text-warning">{t("models.unpriced")}</span>}
        {mark && <span data-unpriced={s.unpriced_effect} className="block text-xs text-warning">{mark}</span>}
        {s.missing_rate && <span data-missing-rate={s.missing_rate} className="block text-xs text-warning">{t("models.markNoRate", s.missing_rate)}</span>}
      </p>
      <p className="col-span-12 text-xs wrap-anywhere text-muted-foreground tabular-nums @max-4xl:order-last @4xl:col-span-3 @4xl:text-end">
        <span className="@4xl:hidden">{t("models.last30Days")} · </span>
        {requests == null || !Number.isSafeInteger(requests) || requests < 0 ? "—"
          : requests === 1 ? t("models.oneRequest") : t("vendors.requests", count(requests))}
        {success != null && success >= 0 && success <= 1 && Number.isFinite(success) &&
          <span className="text-foreground"> · {t("models.succeeded", count(success * 100))}</span>}
      </p>
      <div role="status" className="col-span-12 min-w-0 text-sm @max-4xl:order-last @4xl:col-span-2">
        <SupplierDot status={s.supplier_status ?? "unknown"} testing={testing} />
        {others.map(other => {
          const { status } = other.status
          const name = label(other)
          return <div key={other.key} data-other-state={status} className="text-xs wrap-anywhere">
            <StateDot state={status}>{stateText(t, status)}{name && <> · {name}</>}</StateDot>
          </div>
        })}
        {failedTest instanceof PortalError ? <PortalErrorView error={failedTest} /> : !testing && (
          <p data-row-result="" className="text-xs wrap-anywhere text-muted-foreground">
            {failedTest ? t(failedTest) : failed ? line(failed)
              : outcome ? t("models.testPassed", exactDuration(Math.max(...outcome.results.map((r) => r.elapsed_ms)), locale, t)) : note}
            {failed?.request_id && <>{" "}<a className="inline-flex items-center text-primary hover:underline max-md:min-h-11" href={tracePath(failed.request_id)}>{t("models.fullError")}</a></>}
            <PassedRecords outcome={outcome} d={d} />
          </p>
        )}
      </div>
      <Button variant="outline" size="sm" data-quick-test={key} className="col-span-3 justify-self-end disabled:pointer-events-auto disabled:cursor-not-allowed @4xl:col-span-1" disabled={testing || !first}
        aria-label={t("models.testNamed", key)} title={first && t(first.status.test_requests === 1 ? "models.testNoteOne" : "models.testNote", first.status.test_requests)}
        onClick={test}>{t("models.test")}</Button>
    </li>
  )
}
