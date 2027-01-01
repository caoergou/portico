import * as React from "react"
import { X } from "lucide-react"
import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { NativeSelect } from "@/components/ui/native-select"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { useIsMobile } from "@/hooks/use-mobile"
import { useI18n } from "@/i18n"
import { calloutAlignClass, useChartInteraction } from "@/lib/chart-interaction"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { dayText, isDay } from "@/lib/time"
import { displayCurrency, formatMoney, inDisplay } from "@/lib/currency"
import { estimatedCharges } from "@/lib/charge"
import { incompleteCosts, metrics, spent, unitPrice, type Bucket, type Metric } from "./data"

// Lower on a phone, where the requests below start on the first screen.
const HEIGHTS = { wide: 180, phone: 96 }
const PAD = { top: 14, right: 10, bottom: 26, left: 60 }

function useWidth(fallback = 640) {
  const ref = React.useRef<HTMLDivElement>(null)
  const [width, setWidth] = React.useState(fallback)
  React.useEffect(() => {
    const el = ref.current
    if (!el) return
    if (el.clientWidth > 0) setWidth(Math.floor(el.clientWidth))
    if (typeof ResizeObserver === "undefined") return
    const observer = new ResizeObserver(([entry]) => {
      const measured = Math.floor(entry?.contentRect?.width ?? 0)
      if (measured > 0) setWidth(measured)
    })
    observer.observe(el)
    return () => observer.disconnect()
  }, [])
  return [ref, width] as const
}

const SERIES_DOTS = ["bg-chart-1", "bg-chart-2", "bg-chart-3", "bg-chart-4", "bg-chart-5", "bg-chart-6"] as const

// A sum of many amounts differs in its last digits when it is added in another order.
const ROUNDING = 1e-9

// Keep the same six model colors across days and bound the chart for large catalogs.
// The split is in the display currency.
function breakdown(buckets: Bucket[], currency: string) {
  const totals = new Map<string, number>()
  for (const day of buckets) {
    if (day.missing) continue
    for (const [id, usd] of day.models) if (id && usd > 0) totals.set(id, (totals.get(id) ?? 0) + usd)
  }
  const names = [...totals.keys()].sort((a, b) => totals.get(b)! - totals.get(a)!).slice(0, 6)
  let hasOther = false
  const parts = buckets.map(day => {
    const sum = inDisplay(day.cost)[currency]
    if (day.missing || !sum || !day.models.size) return []
    let used = 0
    const row = [...names, ""].flatMap((id, i) => {
      const amount = id ? day.models.get(id) ?? 0 : sum - used
      if (amount <= 0 || (!id && amount < sum * ROUNDING)) return []
      if (!id) hasOther = true
      const start = used / sum
      used += amount
      return [{ id, color: id ? "var(--chart-" + (i + 1) + ")" : "var(--chart-other)", amount, start, share: amount / sum }]
    })
    return used > sum * (1 + ROUNDING) ? [] : row
  })
  const series: { id: string; dot: string; other: boolean }[] = names.map((id, i) => ({ id, dot: SERIES_DOTS[i], other: false }))
  if (hasOther) series.push({ id: "", dot: "bg-chart-other opacity-60", other: true })
  return { parts, series }
}

/** `zone` names the clock that the hours or days of the chart follow. */
export function Trend({ buckets, zone, daily = false }: { buckets: Bucket[]; zone?: string; daily?: boolean }) {
  const { t, locale } = useI18n()
  const [ref, width] = useWidth(640)
  const phone = useIsMobile()
  const HEIGHT = phone ? HEIGHTS.phone : HEIGHTS.wide
  const plotRef = React.useRef<HTMLDivElement>(null)
  const [metric, setMetric] = React.useState<Metric>("cost")
  const [userUnit, setUserUnit] = React.useState<string | null>(null)
  const hatch = React.useId()
  const notes = { pending: t("usage.pending"), unpriced: t("usage.unpriced") }

  const formatAxisLabel = (raw: string) => (isDay(raw) ? dayText(raw, locale, "axis") : raw)
  const formatLongLabel = (raw: string) => (isDay(raw) ? dayText(raw, locale, "long") : [raw, zone].filter(Boolean).join(" "))

  // Amounts whose currency has no rate keep their own currency and get their own view.
  const shown = buckets.map(b => inDisplay(b.cost))
  const units = [...new Set([displayCurrency(), ...shown.flatMap(c => Object.keys(c))])]
  const preferred = userUnit ?? displayCurrency()
  const currency = units.includes(preferred) ? preferred : displayCurrency()
  const {
    setHovered,
    selected,
    activeIdx,
    kbdFocused,
    toggleSelect,
    clearSelect,
    containerProps,
  } = useChartInteraction({
    count: buckets.length,
    containerRef: plotRef,
    resetKey: `${metric}:${currency}:${buckets[0]?.label ?? ""}:${buckets[buckets.length - 1]?.label ?? ""}`,
  })
  // A period without requests spent nothing. A period whose requests have no
  // known amount in this currency stays unknown.
  const value = (b: Bucket, i: number) => {
    if (b.missing) return null
    if (metric === "calls") return b.calls
    if (!b.calls) return 0
    if (metric === "tokens") return b.tokens
    const unknown = b.pending_cost_rows + (b.unpriced_rows ?? 0)
    return shown[i][currency] ?? (unknown ? null : 0)
  }
  const amounts = buckets.map(value)
  const max = Math.max(0, ...amounts.map(n => n ?? 0))
  const heading = t(`usage.${metric}`) + (metric === "cost" ? ` · ${currency}` : "")
  const { parts, series } = metric === "cost" && currency === displayCurrency() ? breakdown(buckets, currency) : { parts: [], series: [] }
  const plotted = max > 0
  // Below one cent, show the digits so the axis and peak do not all read "< $0.01".
  const format = (v: number) => metric !== "cost" ? v.toLocaleString(locale, { maximumFractionDigits: 1 })
    : max < 0.01 ? unitPrice(v, currency) : formatMoney(v, currency)
  const unknownRows = buckets.reduce((n, b) => n + b.pending_cost_rows + (b.unpriced_rows ?? 0), 0)

  const detail = (b: Bucket, i: number) => {
    if (b.missing) return "—"
    if (metric !== "cost") return amounts[i]?.toLocaleString(locale) ?? "—"
    return [spent(b, notes, formatMoney(0, currency)), estimatedCharges(b.estimated_requests, t)].filter(Boolean).join(" · ")
  }

  const knownCost = (i: number) => metric === "cost" && amounts[i] != null ? format(amounts[i]!) : "—"

  // Axis labels round to two significant digits; the left margin fits the longest one.
  const tick = (v: number) => metric === "cost" && max < 0.01 ? unitPrice(Number(v.toPrecision(2)), currency) : format(v)
  const ticks = [0, 0.5, 1].map(share => tick(max * share))
  const left = Math.max(PAD.left, Math.max(...ticks.map(text => text.length)) * 7 + 12)
  const plotW = Math.max(1, width - left - PAD.right)
  const plotH = HEIGHT - PAD.top - PAD.bottom
  const step = buckets.length ? plotW / buckets.length : plotW
  const barW = Math.max(2, Math.min(32, Math.floor(step - Math.min(6, step * 0.25))))
  const y = (v: number) => PAD.top + plotH - (max > 0 ? (v / max) * plotH : 0)
  const days = daily ? metrics.slice(0, 2) : metrics
  const activeBucket = activeIdx !== null ? buckets[activeIdx] : undefined

  const chartHeading = metric === "cost" ? `${t("usage.chart")} · ${currency}` : t("usage.chart")

  return (
    <section aria-label={chartHeading} className="space-y-2.5 text-xs tabular-nums">
      <div className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1">
        <Heading level={2}>{chartHeading}</Heading>
        <p className="order-last w-full text-muted-foreground max-md:hidden md:-mt-2">{[heading, plotted && t("usage.peak", format(max)), zone].filter(Boolean).join(" · ")}</p>
        <div className="flex flex-wrap items-center gap-2">
          {metric === "cost" && units.length > 1 && (
            <NativeSelect
              aria-label={t("usage.unit")}
              value={currency}
              onChange={e => setUserUnit(e.target.value)}
            >
              {units.map(c => <option key={c}>{c}</option>)}
            </NativeSelect>
          )}
          <ToggleGroup
            type="single"
            variant="outline"
            aria-label={t("usage.metric")}
            value={metric}
            onValueChange={v => { if (v) setMetric(v as Metric) }}
            onKeyDown={e => selectOnArrow(e.currentTarget, days, metric, e.key, setMetric)}
          >
            {days.map(m => (
              <ToggleGroupItem key={m} value={m}>
                {t(`usage.${m}`)}
              </ToggleGroupItem>
            ))}
          </ToggleGroup>
        </div>
      </div>

      <div ref={ref} className="w-full">
      {!plotted && (
        <div className="rounded-lg border bg-card px-4 py-6 text-sm text-muted-foreground">
          <p>{t(metric === "cost" ? "usage.no_spend" : "usage.no_tokens")}</p>
          {metric === "cost" && unknownRows > 0 && <p className="mt-1">{t("usage.not_known_yet", unknownRows.toLocaleString(locale))}</p>}
        </div>
      )}
      {plotted && <div
        ref={plotRef}
        tabIndex={0}
        role="group"
        aria-label={heading}
        className="relative w-full outline-none md:rounded-lg md:border md:bg-card md:py-2 focus-visible:outline-2 focus-visible:outline-ring focus-visible:outline-offset-2"
        {...containerProps}
      >
        <svg width={width} height={HEIGHT} role="img" aria-label={heading} className="block w-full">
          <defs>
            <pattern id={hatch} width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
              <line x1="0" y1="0" x2="0" y2="6" stroke="var(--muted-foreground)" strokeWidth="1.5" />
            </pattern>
          </defs>

          {[0, 0.5, 1].map(share => {
            const yPos = y(max * share)
            const tickText = ticks[[0, 0.5, 1].indexOf(share)]
            return (
              <g key={share}>
                <line
                  x1={left}
                  x2={width - PAD.right}
                  y1={yPos}
                  y2={yPos}
                  className="stroke-border"
                  strokeWidth={1}
                  strokeDasharray={share === 0 ? undefined : "3 3"}
                />
                {tickText && (
                  <text
                    x={left - 8}
                    y={yPos}
                    dy="0.32em"
                    textAnchor="end"
                    className="fill-muted-foreground text-xs tabular-nums"
                  >
                    {tickText}
                  </text>
                )}
              </g>
            )
          })}

          {buckets.map((b, i) => {
            const n = amounts[i]
            const barH = n && max > 0 ? Math.max(2, (n / max) * plotH) : 0
            const colX = left + i * step
            const barX = colX + (step - barW) / 2
            const barTop = PAD.top + plotH - barH
            const pending = b.missing || (metric === "cost" && b.pending_cost_rows + (b.unpriced_rows ?? 0) > 0) || (n == null && b.calls > 0)
            const split = parts[i] ?? []
            const tips = split.map(({ id, amount }) => (id || t("usage.other")) + " · " + format(amount))
            const titleText = [formatLongLabel(b.label), detail(b, i), ...tips].join("\n")
            const focused = activeIdx === i
            return (
              <g
                key={i}
                onMouseEnter={() => setHovered(i)}
                onMouseLeave={() => setHovered(prev => (prev === i ? null : prev))}
                onClick={() => toggleSelect(i)}
                className="cursor-pointer"
              >
                <title>{titleText}</title>
                <rect
                  x={colX}
                  y={PAD.top}
                  width={step}
                  height={plotH}
                  rx={3}
                  className={focused ? "fill-muted/60" : "fill-transparent"}
                />
                {/* The names of the models would push the list down on a phone, so its bars have one color. A tap names them. */}
                {barH > 0 && (phone || split.length === 0) && (
                  <rect x={barX} y={barTop} width={barW} height={barH} rx={2} className="fill-primary" />
                )}
                {barH > 0 && !phone && split.map(({ id, start, share, color }, idx) => (
                  <rect
                    key={id || "other"}
                    x={barX}
                    y={barTop + barH * start}
                    width={barW}
                    height={Math.max(1, barH * share)}
                    rx={idx === 0 ? 2 : 0}
                    fill={color}
                  />
                ))}
                {pending && (
                  <rect
                    x={barX}
                    y={Math.max(PAD.top, barTop - 6)}
                    width={barW}
                    height={6}
                    rx={1}
                    fill={`url(#${hatch})`}
                  />
                )}
                {kbdFocused && focused && (
                  <rect
                    x={colX + 1}
                    y={PAD.top + 1}
                    width={Math.max(1, step - 2)}
                    height={plotH - 2}
                    rx={3}
                    fill="none"
                    stroke="var(--ring)"
                    strokeWidth={2}
                  />
                )}
              </g>
            )
          })}

          {buckets.length > 0 && buckets.length <= 7 ? (
            buckets.map((b, i) => (
              <text
                key={i}
                x={left + i * step + step / 2}
                y={HEIGHT - 6}
                textAnchor="middle"
                className="fill-muted-foreground text-xs"
              >
                {formatAxisLabel(b.label)}
              </text>
            ))
          ) : buckets.length > 0 && (
            <>
              <text x={left} y={HEIGHT - 6} textAnchor="start" className="fill-muted-foreground text-xs">
                {formatAxisLabel(buckets[0].label)}
              </text>
              {buckets.length > 2 && (
                <text x={left + plotW / 2} y={HEIGHT - 6} textAnchor="middle" className="fill-muted-foreground text-xs">
                  {formatAxisLabel(buckets[Math.floor(buckets.length / 2)].label)}
                </text>
              )}
              {buckets.length > 1 && (
                <text x={width - PAD.right} y={HEIGHT - 6} textAnchor="end" className="fill-muted-foreground text-xs">
                  {formatAxisLabel(buckets[buckets.length - 1].label)}
                </text>
              )}
            </>
          )}
        </svg>

        {activeBucket && activeIdx !== null && (
          <div
            data-testid="trend-hover-card"
            className={`absolute top-2 z-10 min-w-44 rounded-lg border bg-popover px-3 py-2 text-xs text-popover-foreground shadow-none ${
              selected !== null ? "pointer-events-auto" : "pointer-events-none"
            } ${calloutAlignClass(activeIdx, buckets.length, width, "left-16")}`}
          >
            <div className={selected !== null ? "min-w-0 pr-7 font-semibold max-md:pr-11" : "min-w-0 font-semibold"}>
              {formatLongLabel(activeBucket.label)}
            </div>
            {selected !== null && (
              <Button
                type="button"
                variant="ghost"
                size="icon-xs"
                aria-label={t("status.close")}
                onClick={(e) => {
                  e.stopPropagation()
                  clearSelect()
                }}
                className="absolute top-0.5 right-0.5"
              >
                <X />
              </Button>
            )}
            <div className="mt-1 space-y-0.5 tabular-nums">
              <div className={selected !== null ? "flex justify-between gap-4 max-md:min-h-5 max-md:pr-11" : "flex justify-between gap-4"}>
                <span className="text-muted-foreground">{t("usage.confirmed")}</span>
                <span className="font-medium">{metric === "cost" ? knownCost(activeIdx) : spent(activeBucket, notes, formatMoney(0, currency))}</span>
              </div>
              <div className="flex justify-between gap-4">
                <span className="text-muted-foreground">{t("usage.calls")}</span>
                <span>{activeBucket.calls.toLocaleString(locale)}</span>
              </div>
              {activeBucket.tokens != null && (
                <div className="flex justify-between gap-4">
                  <span className="text-muted-foreground">{t("usage.tokens")}</span>
                  <span>{activeBucket.tokens.toLocaleString(locale)}</span>
                </div>
              )}
              {!!activeBucket.estimated_requests && <div className="pt-0.5 text-muted-foreground">{estimatedCharges(activeBucket.estimated_requests, t)}</div>}
              {(activeBucket.unpriced_rows || activeBucket.pending_cost_rows) ? (
                <div className="pt-0.5 text-warning">{incompleteCosts(activeBucket, t, locale)}</div>
              ) : null}
            </div>
            {(parts[activeIdx]?.length ?? 0) > 0 && (
              <div className="mt-1.5 space-y-0.5 border-t pt-1.5 tabular-nums">
                {parts[activeIdx]!.map(({ id, amount }) => (
                  <div key={id || "other"} className="flex justify-between gap-4">
                    <span className="truncate text-muted-foreground">{id || t("usage.other")}</span>
                    <span className="shrink-0">{format(amount)}</span>
                  </div>
                ))}
              </div>
            )}
          </div>
        )}
      </div>}
      <p className="sr-only" aria-live="polite" aria-atomic="true">
        {plotted && selected !== null && activeBucket && activeIdx !== null
          ? `${formatLongLabel(activeBucket.label)} · ${detail(activeBucket, activeIdx)}`
          : ""}
      </p>
      </div>

      {plotted && metric === "cost" && (!phone && series.length > 0 || unknownRows > 0) && (
        <ul aria-label={t("usage.legend")} className="flex flex-wrap items-center gap-x-4 gap-y-1.5 text-xs text-muted-foreground md:border-t md:pt-2.5">
          {!phone && series.map(item => (
            <li key={item.id || "other"} className="inline-flex min-w-0 items-center gap-1.5">
              <span aria-hidden="true" className={`size-2.5 shrink-0 rounded-full ${item.dot}`} />
              <span className={item.other ? "truncate" : "truncate font-mono text-foreground"}>{item.id || t("usage.other")}</span>
            </li>
          ))}
          {unknownRows > 0 && (
            <li className="inline-flex items-center gap-1.5">
              <svg width={14} height={8} aria-hidden className="shrink-0">
                <defs>
                  <pattern id={`${hatch}-legend`} width="4" height="4" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
                    <line x1="0" y1="0" x2="0" y2="4" stroke="var(--muted-foreground)" strokeWidth="1.2" />
                  </pattern>
                </defs>
                <rect x={0} y={0} width={14} height={8} rx={1.5} fill={`url(#${hatch}-legend)`} />
              </svg>
              <span>{t("usage.pending_legend")}</span>
            </li>
          )}
        </ul>
      )}

      {/* For screen readers: the chart's values as text. */}
      <div className="sr-only">
        <Table className="table-fixed text-xs">
          <TableHeader>
            <TableRow>
              <TableHead className="w-28">{t("usage.time")}</TableHead>
              <TableHead className="text-right">{heading}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {buckets.map((b, i) => (
              <TableRow key={i}>
                <TableCell className="align-top">{b.label}</TableCell>
                <TableCell className="text-right whitespace-normal">
                  {detail(b, i)}
                  {parts[i]?.map(({ id, amount, color }) => (
                    <div key={id} className="mt-1 flex items-center gap-2 text-muted-foreground">
                      <svg width={8} height={8} aria-hidden className="shrink-0">
                        <circle cx={4} cy={4} r={4} fill={color} />
                      </svg>
                      <span className="mr-auto text-left">{id || t("usage.other")}</span>
                      <span className="shrink-0">{formatMoney(amount, currency)}</span>
                    </div>
                  ))}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      </div>
    </section>
  )
}
