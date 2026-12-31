import * as React from "react"
import { X } from "lucide-react"

import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { calloutAlignClass, useChartInteraction } from "@/lib/chart-interaction"
import { dayText } from "@/lib/time"
import { formatMoney, inDisplay } from "@/lib/currency"
import { modelColors, orderedModelColors, OTHER_COLOR, OTHER_DOT } from "./model-colors"
import { confirmedUSD, formatCount, formatUSD, isModel, modelName, validSpendDays, type DailyBucket } from "./overview-data"
import { useWidth } from "./use-width"

const HEIGHT = 176
const PAD = { top: 10, right: 8, bottom: 24, left: 56 }
const TOP_MODELS = 5
const HATCH = "overview-pending-hatch"

function niceAxisMax(rawMax: number): number {
  if (!Number.isFinite(rawMax) || rawMax <= 0) return 0
  const exp = 10 ** Math.floor(Math.log10(rawMax))
  const norm = rawMax / exp
  const step = [1, 1.2, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10].find((v) => norm <= v) ?? 10
  return Number((step * exp).toPrecision(6))
}

// Use the rounded display scale directly. Converting back and forth can put
// a value on the wrong side of the smallest amount the axis can name.
function axisTicks(max: number, code: string) {
  const tick = (share: number) => {
    const value = max * share
    // The heading gives the currency. Keep the dollar sign on USD ticks.
    const label = code === "USD" && max >= 2 && Number.isInteger(value)
      ? "$" + value.toLocaleString("en-US")
      : formatMoney(value, code).replace(` ${code}`, "")
    return { share, label }
  }
  const zero = tick(0)
  if (!max) return [zero]
  const middle = tick(0.5), top = tick(1)
  return middle.label === zero.label || middle.label === top.label ? [zero, top] : [zero, middle, top]
}

type Series = { key: string; label: string; color: string; dot: string; other: boolean }

// The five models that spent most over the range keep their own colour; every
// other capability stacks as one series.
function seriesOf(days: DailyBucket[], otherLabel: string, models?: readonly string[]): Series[] {
  const totals = new Map<string, number>()
  let rest = 0
  for (const day of days) {
    for (const [capability, usd] of Object.entries(day.by_capability ?? {})) {
      if (!isModel(capability)) {
        rest += usd
        continue
      }
      const model = modelName(capability)
      totals.set(model, (totals.get(model) ?? 0) + usd)
    }
  }
  const ranked = [...totals.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0]))
  const top = ranked.slice(0, TOP_MODELS).map(([model]) => model)
  const palette = models?.length ? orderedModelColors(models) : modelColors(top)
  const series: Series[] = top.map((model) => {
    const { color, dot } = palette.get(model) ?? modelColors([model]).get(model)!
    return { key: model, label: model, color, dot, other: false }
  })
  rest += ranked.slice(TOP_MODELS).reduce((sum, [, usd]) => sum + usd, 0)
  if (rest > 0) series.push({ key: "", label: otherLabel, color: OTHER_COLOR, dot: OTHER_DOT, other: true })
  return series
}

type SpendChartProps = { days: DailyBucket[]; bucket: "day" | "week"; models?: readonly string[] }

// Keep a malformed trend response local to its panel. Validate the entire
// series before mounting the chart so a missing day cannot become zero spend.
export function SpendChart(props: SpendChartProps) {
  const { t } = useI18n()
  if (!validSpendDays(props.days)) {
    return <p role="alert" className="text-destructive text-sm">{t("overview.chart.invalid")}</p>
  }
  return <SpendPlot {...props} />
}

// Spend per bucket, stacked by model. The axes stay when the range is empty so
// the picture never collapses into a blank box.
function SpendPlot({ days, bucket, models }: SpendChartProps) {
  const { t, locale } = useI18n()
  const [ref, width] = useWidth()
  const plotRef = React.useRef<HTMLDivElement>(null)
  const series = React.useMemo(() => seriesOf(days, t("overview.chart.other"), models), [days, models, t])
  const label = (day: string) => dayText(day, locale, "axis")

  const rows = React.useMemo(
    () =>
      days.map((day) => {
        // A capability that is not one of the named models, and every model
        // past the top five, stacks as one "other" series.
        const named = new Set(series.filter((s) => !s.other).map((s) => s.key))
        const byModel = new Map<string, number>()
        let other = 0
        for (const [capability, usd] of Object.entries(day.by_capability ?? {})) {
          const model = isModel(capability) ? modelName(capability) : null
          if (model === null || !named.has(model)) other += usd
          else byModel.set(model, (byModel.get(model) ?? 0) + usd)
        }
        const parts = series.map((s) => ({ ...s, usd: s.other ? other : (byModel.get(s.key) ?? 0) }))
        return { day, parts, total: confirmedUSD(day.cost, day.pending_cost_rows) }
      }),
    [days, series],
  )
  const {
    setHovered,
    selected,
    activeIdx,
    kbdFocused,
    toggleSelect,
    clearSelect,
    containerProps,
  } = useChartInteraction({
    count: rows.length,
    containerRef: plotRef,
    resetKey: `${bucket}:${days[0]?.day ?? ""}:${days[days.length - 1]?.day ?? ""}`,
  })
  const rawMax = Math.max(0, ...rows.map((row) => row.parts.reduce((sum, part) => sum + part.usd, 0)))
  const [[dispCode, dispRawMax]] = Object.entries(inDisplay({ USD: rawMax }))
  const dispMax = niceAxisMax(dispRawMax)
  const max = dispCode !== "USD" && dispRawMax > 0 ? (dispMax / dispRawMax) * rawMax : dispMax
  const empty = !days.some((day) => day.calls > 0)
  const plotW = Math.max(0, width - PAD.left - PAD.right)
  const plotH = HEIGHT - PAD.top - PAD.bottom
  const step = rows.length ? plotW / rows.length : 0
  const barW = Math.max(1, Math.min(28, step - Math.min(4, step * 0.25)))
  const y = (value: number) => PAD.top + plotH - (max > 0 ? (value / max) * plotH : 0)
  const active = activeIdx === null ? null : rows[activeIdx]
  const hasPending = rows.some((row) => row.day.pending_cost_rows > 0)
  const chartLabel = t(bucket === "week" ? "overview.chart.weekly_label" : "overview.chart.daily_label")

  return (
    <div ref={ref} className="relative w-full">
      <div
        ref={plotRef}
        tabIndex={rows.length > 0 ? 0 : undefined}
        role="group"
        aria-label={chartLabel}
        className="relative w-full rounded-md outline-none focus-visible:outline-2 focus-visible:outline-ring focus-visible:outline-offset-2"
        {...containerProps}
      >
        {width > 0 && (
          <svg
            width={width}
            height={HEIGHT}
            viewBox={`0 0 ${width} ${HEIGHT}`}
            role="img"
            aria-label={chartLabel}
            className="block max-w-full"
          >
            <defs>
              <pattern id={HATCH} width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
                <line x1="0" y1="0" x2="0" y2="6" stroke="var(--muted-foreground)" strokeWidth="2" />
              </pattern>
            </defs>
            {(max > 0 || empty) && axisTicks(dispMax, dispCode).map(({ share, label }) => {
              const value = max * share
              return (
                <g key={share}>
                  <line x1={PAD.left} x2={width - PAD.right} y1={y(value)} y2={y(value)} className="stroke-border" strokeWidth={1} />
                  <text x={PAD.left - 8} y={y(value)} dy="0.32em" textAnchor="end" className="fill-muted-foreground text-xs tabular-nums">
                    {label}
                  </text>
                </g>
              )
            })}
            {rows.map((row, i) => {
              const colX = PAD.left + i * step
              const x = colX + (step - barW) / 2
              let offset = 0
              const segments = row.parts.filter((part) => part.usd > 0)
              const pending = row.day.pending_cost_rows > 0
              const focused = activeIdx === i
              return (
                <g
                  key={row.day.day}
                  className="cursor-pointer"
                  onMouseEnter={() => setHovered(i)}
                  onMouseLeave={() => setHovered((prev) => (prev === i ? null : prev))}
                  onClick={() => toggleSelect(i)}
                >
                  <title>
                    {`${dayText(row.day.day, locale, "long")} · ${row.total === null ? t("overview.amount_unknown") : formatUSD(row.total)}`}
                  </title>
                  <rect x={colX} y={PAD.top} width={step} height={plotH} rx={3} className={focused ? "fill-muted/50" : "fill-transparent"} />
                  {segments.map((part, index) => {
                    const top = y(offset + part.usd)
                    const height = Math.max(1, y(offset) - top)
                    offset += part.usd
                    const last = index === segments.length - 1
                    return (
                      <rect
                        key={part.label}
                        x={x}
                        y={top}
                        width={barW}
                        height={height}
                        rx={last ? 2 : 0}
                        fill={part.color}
                      />
                    )
                  })}
                  {pending && (
                    <rect x={x} y={Math.max(PAD.top, y(offset) - 6)} width={barW} height={6} fill={`url(#${HATCH})`} />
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
            {rows.length > 0 && (
              <>
                <text x={PAD.left} y={HEIGHT - 6} textAnchor="start" className="fill-muted-foreground text-xs">
                  {label(rows[0].day.day)}
                </text>
                {rows.length > 2 && (
                  <text x={PAD.left + plotW / 2} y={HEIGHT - 6} textAnchor="middle" className="fill-muted-foreground text-xs">
                    {label(rows[Math.floor(rows.length / 2)].day.day)}
                  </text>
                )}
                <text x={width - PAD.right} y={HEIGHT - 6} textAnchor="end" className="fill-muted-foreground text-xs">
                  {label(rows[rows.length - 1].day.day)}
                </text>
              </>
            )}
          </svg>
        )}
        {active && activeIdx !== null && (
          <div
            className={`bg-popover text-popover-foreground border-(--overlay-border) shadow-(--shadow-overlay) absolute top-1 z-10 rounded-md border px-2.5 py-1.5 text-xs ${
              selected !== null ? "pointer-events-auto" : "pointer-events-none"
            } ${calloutAlignClass(activeIdx, rows.length, width, "left-14")}`}
          >
            <div className={selected !== null ? "min-w-0 pr-7 max-md:min-h-10 max-md:pr-11" : "min-w-0"}>
              <div className="font-semibold">
                {dayText(active.day.day, locale, "long")}
              </div>
              <div className="text-muted-foreground tabular-nums">
                {t("overview.chart.tooltip", active.total === null ? t("overview.amount_unknown") : formatUSD(active.total), formatCount(active.day.calls, locale), formatCount(active.day.errors, locale))}
              </div>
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
            {active.parts
              .filter((part) => part.usd > 0)
              .map((part) => (
                <div key={part.label} className="flex justify-between gap-4 tabular-nums">
                  <span className="truncate text-muted-foreground">{part.label}</span>
                  <span className="shrink-0">{formatUSD(part.usd)}</span>
                </div>
              ))}
            {active.day.pending_cost_rows > 0 && (
              <div className="text-muted-foreground">{t(active.day.pending_cost_rows === 1 ? "overview.one_pending_cost" : "overview.pending_cost", formatCount(active.day.pending_cost_rows, locale))}</div>
            )}
          </div>
        )}
        {empty && (
          <p className="text-muted-foreground absolute inset-x-0 top-1/2 -translate-y-1/2 text-center text-sm">
            {t("overview.chart.empty")}
          </p>
        )}
      </div>
      <p className="sr-only" aria-live="polite" aria-atomic="true">
        {selected !== null && active
          ? `${dayText(active.day.day, locale, "long")} · ${t("overview.chart.tooltip", active.total === null ? t("overview.amount_unknown") : formatUSD(active.total), formatCount(active.day.calls, locale), formatCount(active.day.errors, locale))}`
          : ""}
      </p>
      {(series.length > 0 || hasPending) && (
        <ul aria-label={t("overview.chart.legend")} className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1.5 border-t pt-2.5 text-xs text-muted-foreground">
          {series.map((item) => (
            <li key={item.label} className="inline-flex min-w-0 items-center gap-1.5">
              <span aria-hidden="true" className={`size-2.5 shrink-0 rounded-full ${item.dot}`} />
              <span className="truncate font-mono text-foreground">{item.label}</span>
            </li>
          ))}
          {hasPending && (
            <li className="inline-flex items-center gap-1.5">
              <svg width={14} height={8} aria-hidden="true" className="shrink-0">
                <defs>
                  <pattern id={`${HATCH}-legend`} width="4" height="4" patternUnits="userSpaceOnUse" patternTransform="rotate(45)">
                    <line x1="0" y1="0" x2="0" y2="4" stroke="var(--muted-foreground)" strokeWidth="1.2" />
                  </pattern>
                </defs>
                <rect x={0} y={0} width={14} height={8} rx={1.5} fill={`url(#${HATCH}-legend)`} />
              </svg>
              <span>{t("overview.chart.pending_legend")}</span>
            </li>
          )}
        </ul>
      )}
      <p className="mt-2 text-xs text-muted-foreground">{t("time.utc_days")}</p>
      {/* DESIGN.md: a chart carries a tabular alternative. */}
      <table className="sr-only">
        <caption>{t(bucket === "week" ? "overview.chart.weekly_label" : "overview.chart.daily_label")}</caption>
        <thead>
          <tr>
            <th>{t("overview.chart.table_day")}</th>
            <th>{t("overview.spend.title")}</th>
            <th>{t("overview.spend.calls")}</th>
            <th>{t("overview.spend.errors")}</th>
          </tr>
        </thead>
        <tbody>
          {rows.map((row) => (
            <tr key={row.day.day}>
              <td>{dayText(row.day.day, locale, "long")}</td>
              <td>{row.total === null ? t("overview.amount_unknown") : formatUSD(row.total)}</td>
              <td>{formatCount(row.day.calls, locale)}</td>
              <td>{formatCount(row.day.errors, locale)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  )
}
