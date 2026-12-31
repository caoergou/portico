import * as React from "react"
import { X } from "lucide-react"

import { Button } from "@/components/ui/button"
import { useIsMobile } from "@/hooks/use-mobile"
import { useI18n } from "@/i18n"
import { stepChartIndex, useChartSelection } from "@/lib/chart-interaction"
import { INLINE_LINK } from "@/lib/inline-link"
import { cn } from "@/lib/utils"
import { testsPath } from "../status/data"
import { modelColors, orderedModelColors, OTHER_COLOR } from "./model-colors"
import { causeKey, fitLabel, formatCount, formatUSD, LINK, recordsPath, type Measure, type Sankey, type SankeyNode } from "./overview-data"
import { useWidth } from "./use-width"

const HEIGHT = 380
const NODE_WIDTH = 10
const NODE_GAP = 14
const MARGIN_Y = { top: 12, bottom: 12 }

function sideMargins(width: number) {
  if (!width) return { left: 150, right: 200 }
  return {
    left: Math.min(176, Math.max(96, Math.floor(width * 0.2))),
    right: Math.min(236, Math.max(120, Math.floor(width * 0.26))),
  }
}

type Placed = SankeyNode & { index: number; x: number; y: number; height: number; color: string }
type Band = { source: number; target: number; value: number; path: string; width: number; color: string }

// Three fixed columns; a node's height follows its share of the column.
function place(model: Sankey, width: number, models?: readonly string[]): { nodes: Placed[]; bands: Band[] } {
  const { left, right } = sideMargins(width)
  const plotH = HEIGHT - MARGIN_Y.top - MARGIN_Y.bottom
  const total = model.nodes.filter((node) => node.column === 1).reduce((sum, node) => sum + node.value, 0) || 1
  const scale = (value: number) => (value / total) * plotH
  const palette = models?.length ? orderedModelColors(models) : modelColors(model.nodes.filter((node) => node.column === 1 && !node.other).map((node) => node.key))
  const placed: Placed[] = new Array(model.nodes.length)
  for (const column of [0, 1, 2] as const) {
    const entries = model.nodes.map((node, index) => ({ node, index })).filter((entry) => entry.node.column === column)
    const gap = entries.length > 1 ? Math.min(NODE_GAP, plotH / (entries.length * 4)) : 0
    const avail = Math.max(1, plotH - gap * (entries.length - 1))
    const x = column === 0 ? left : column === 2 ? width - right - NODE_WIDTH : (width - NODE_WIDTH) / 2
    let y = MARGIN_Y.top
    for (const { node, index } of entries) {
      const height = Math.max(2, (node.value / total) * avail)
      const color = node.column === 1
        ? (node.other ? OTHER_COLOR : palette.get(node.key)?.color ?? OTHER_COLOR)
        : "var(--foreground)"
      placed[index] = { ...node, index, x, y, height, color }
      y += height + gap
    }
  }

  const outgoing = new Map<number, number>()
  const incoming = new Map<number, number>()
  const bands: Band[] = model.links.map((link) => {
    const source = placed[link.source]
    const target = placed[link.target]
    const thickness = Math.max(1, scale(link.value))
    const from = source.y + (outgoing.get(link.source) ?? 0) + thickness / 2
    const to = target.y + (incoming.get(link.target) ?? 0) + thickness / 2
    outgoing.set(link.source, (outgoing.get(link.source) ?? 0) + thickness)
    incoming.set(link.target, (incoming.get(link.target) ?? 0) + thickness)
    const x0 = source.x + NODE_WIDTH
    const x1 = target.x
    const middle = (x0 + x1) / 2
    const owner = source.column === 1 ? source : target
    return {
      source: link.source,
      target: link.target,
      value: link.value,
      width: thickness,
      color: owner.color,
      path: `M${x0},${from} C${middle},${from} ${middle},${to} ${x1},${to}`,
    }
  })
  return { nodes: placed, bands }
}

// Requests that reached no provider, counted by the gateway's cause.
export function Unsent({ unsent, period }: { unsent: Sankey["unsent"]; period?: { from: string; to: string } }) {
  const { t, locale } = useI18n()
  if (!unsent.length) return null
  const href = recordsPath({
    status: "unsent",
    type: "model",
    ...(period ? { from: period.from, to: period.to } : {}),
  })
  return (
    <p>
      {t("overview.flow.unsent", formatCount(unsent.reduce((n, c) => n + c.calls, 0), locale),
        unsent.map(({ cause, calls }) => t("cause.count", t(causeKey(cause, true)), formatCount(calls, locale))).join(t("cause.join")))}
      <a className={`${LINK} ml-1`} data-testid="overview-unsent-drilldown" href={href}>{t("overview.flow.view")}</a>
    </p>
  )
}

/** Requests without an answer yet, which are in neither of the other numbers. */
export function Running({ count, period }: { count: number; period?: { from: string; to: string } }) {
  const { t, locale } = useI18n()
  if (!count) return null
  return <p>
    {count === 1 ? t("overview.flow.running_one") : t("overview.flow.running", formatCount(count, locale))}
    {" "}<a className={LINK} href={recordsPath({ status: "pending", type: "model", ...(period && { from: period.from, to: period.to }) })}>{t("overview.flow.view")}</a>
  </p>
}

export type Tests = { count: number; from: string; to: string }

/** The number of administrators' tests in the period, as a link to them. */
export function TestsLink({ tests: { count, from, to } }: { tests: Tests }) {
  const { t, locale } = useI18n()
  return <a data-testid="overview-tests" className={cn(INLINE_LINK, "whitespace-nowrap max-md:after:-inset-y-3.5")} href={testsPath({ from, to })}>
    {count === 1 ? t("overview.flow.test_one") : t("overview.flow.tests", formatCount(count, locale))}
  </a>
}

type Selection = { kind: "node"; index: number } | { kind: "band"; index: number }

const sameSel = (a: Selection, b: Selection) => a.kind === b.kind && a.index === b.index

export function FlowSankey({ model, measure, outside, tests, period, models }: { model: Sankey; measure: Measure; outside: number; tests?: Tests; period?: { from: string; to: string }; models?: readonly string[] }) {
  const { t, locale } = useI18n()
  const [ref, width] = useWidth()
  const plotRef = React.useRef<HTMLDivElement>(null)
  const mobile = useIsMobile()
  const value = (amount: number) => (measure === "calls" ? amount === 1 ? t("overview.flow.call_one") : t("overview.flow.calls", formatCount(amount, locale)) : formatUSD(amount))
  const { nodes, bands } = React.useMemo(() => place(model, width, models), [model, width, models])
  const hasFailure = nodes.some((node) => node.failed > 0)
  const range = period ?? (tests ? { from: tests.from, to: tests.to } : undefined)
  const isValidSel = React.useCallback(
    (sel: Selection) =>
      sel.index >= 0 && (sel.kind === "node" ? sel.index < nodes.length : sel.index < bands.length),
    [nodes.length, bands.length],
  )
  const getInitialSel = React.useCallback(
    (): Selection | null => (nodes.length > 0 ? { kind: "node", index: 0 } : null),
    [nodes.length],
  )
  const stepSel = React.useCallback(
    (current: Selection | null, key: string): Selection | null | undefined => {
      const currentNodeIdx = current?.kind === "node" ? current.index : null
      const next = stepChartIndex(currentNodeIdx, nodes.length, key)
      if (next === undefined || next === null) return next
      return { kind: "node", index: next }
    },
    [nodes.length],
  )
  const {
    setHovered,
    selected: effectiveSelected,
    active: activeSel,
    kbdFocused,
    toggleSelect: toggleSel,
    clearSelect: clearSel,
    containerProps,
  } = useChartSelection<Selection>({
    containerRef: plotRef,
    isValid: isValidSel,
    equals: sameSel,
    getInitial: getInitialSel,
    step: stepSel,
    resetKey: `${measure}:${nodes.length}:${bands.length}:${model.rows.length}:${model.served}`,
  })
  const activeNode = activeSel?.kind === "node" ? nodes[activeSel.index] : null
  const activeBand = activeSel?.kind === "band" ? bands[activeSel.index] : null
  const touched = (index: number) => {
    if (!activeSel) return true
    if (activeSel.kind === "band") {
      const band = bands[activeSel.index]
      return index === band.source || index === band.target
    }
    const nodeIdx = activeSel.index
    return nodeIdx === index || model.links.some((l) => (l.source === nodeIdx && l.target === index) || (l.target === nodeIdx && l.source === index))
  }
  const bandLit = (band: Band, i: number) => {
    if (!activeSel) return true
    if (activeSel.kind === "band") return activeSel.index === i
    return band.source === activeSel.index || band.target === activeSel.index
  }

  const onRightCol = activeNode ? activeNode.column === 2 : activeBand ? nodes[activeBand.target].column === 2 : false
  const calloutSide = onRightCol ? "left-2" : "right-2"

  const footer = (
    <div className="text-muted-foreground mt-2 space-y-1 text-xs">
      <p>{t("overview.flow.served", formatCount(model.served, locale))}</p>
      <Running count={model.running} period={range} />
      <Unsent unsent={model.unsent} period={range} />
      {(outside > 0 || !!tests?.count) && <p>{outside > 0 && t("overview.flow.scope", formatCount(outside, locale))}
        {!!tests?.count && <> <TestsLink tests={tests} /></>}</p>}
      <p>{t("overview.flow.merged")}</p>
    </div>
  )

  // DESIGN.md: a chart carries a tabular alternative. The rows are the map
  // read as a table: who asked, which model, who answered.
  const table = (
    <table className="sr-only">
      <caption>{t("overview.flow.label")}</caption>
      <thead>
        <tr>
          <th>{t("overview.flow.requester_label")}</th>
          <th>{t("overview.flow.model")}</th>
          <th>{t("overview.flow.supplier")}</th>
          <th>{t("overview.flow.value")}</th>
        </tr>
      </thead>
      <tbody>
        {model.rows.map((row) => (
          <tr key={row.key}>
            <td>{row.source}</td>
            <td>{row.model}</td>
            <td>{row.target}</td>
            <td>{value(row.value)}</td>
          </tr>
        ))}
      </tbody>
    </table>
  )

  // Nothing to draw: a range without served requests, or a spend measure with
  // no priced row in it.
  if (model.links.length === 0) {
    return (
      <div ref={ref}>
        <p className="text-muted-foreground py-12 text-center text-sm">{t("overview.flow.empty")}</p>
        {footer}
        {table}
      </div>
    )
  }

  if (mobile || (width > 0 && width < 760)) {
    return (
      <div ref={ref}>
        <div className="flex flex-col divide-y">
          {/* One line per route, so the list follows the requester the way the map does. */}
          {model.rows.map((row) => (
            <div key={row.key} className="py-2">
              <div className="flex justify-between gap-3 text-sm">
                <span className="min-w-0 font-semibold wrap-anywhere">{row.source}</span>
                <span className="shrink-0 whitespace-nowrap tabular-nums">{value(row.value)}</span>
              </div>
              <div className="text-muted-foreground text-xs">{`${row.model} → ${row.target}`}</div>
            </div>
          ))}
        </div>
        {footer}
        {table}
      </div>
    )
  }

  return (
    <div ref={ref}>
      <div className="w-full">
        <div
          ref={plotRef}
          tabIndex={0}
          role="group"
          aria-label={t("overview.flow.label")}
          className="relative w-full rounded-md outline-none focus-visible:outline-2 focus-visible:outline-ring focus-visible:outline-offset-2"
          {...containerProps}
        >
          {width > 0 && (
            <svg width={width} height={HEIGHT} role="img" aria-label={t("overview.flow.label")} className="block">
              {bands.map((band, i) => {
                const bandSel: Selection = { kind: "band", index: i }
                const lit = bandLit(band, i)
                return (
                  <g
                    key={i}
                    className="cursor-pointer"
                    onMouseEnter={() => setHovered(bandSel)}
                    onMouseLeave={() => setHovered((prev) => (prev && sameSel(prev, bandSel) ? null : prev))}
                    onClick={() => toggleSel(bandSel)}
                  >
                    <title>{`${nodes[band.source].label} → ${nodes[band.target].label} · ${value(band.value)}`}</title>
                    <path d={band.path} fill="none" stroke="transparent" strokeWidth={Math.max(10, band.width)} />
                    <path
                      d={band.path}
                      fill="none"
                      stroke={band.color}
                      strokeWidth={band.width}
                      strokeOpacity={activeSel === null ? 0.8 : lit ? 1 : 0.05}
                    />
                  </g>
                )
              })}
              {nodes.map((node, index) => {
                const nodeSel: Selection = { kind: "node", index }
                const left = node.column === 0
                const tx = left ? node.x - 8 : node.x + NODE_WIDTH + 8
                const margins = sideMargins(width)
                const budgetPx = node.column === 0 ? margins.left - 56 : node.column === 2 ? margins.right - 56 : 180
                const shortLabel = fitLabel(node.label, Math.floor(budgetPx / 6.8), node.short)
                const dim = !touched(index)
                const ring = kbdFocused && activeSel?.kind === "node" && activeSel.index === index
                return (
                  <g
                    key={`${node.column}:${node.key}`}
                    className="cursor-pointer"
                    onMouseEnter={() => setHovered(nodeSel)}
                    onMouseLeave={() => setHovered((prev) => (prev && sameSel(prev, nodeSel) ? null : prev))}
                    onClick={() => toggleSel(nodeSel)}
                    opacity={dim ? 0.35 : 1}
                  >
                    <title>{`${node.label} · ${value(node.value)}`}</title>
                    {ring && (
                      <rect
                        x={node.x - 3}
                        y={node.y - 3}
                        width={NODE_WIDTH + 6}
                        height={node.height + 6}
                        rx={3}
                        fill="none"
                        stroke="var(--ring)"
                        strokeWidth={2}
                      />
                    )}
                    <rect x={node.x} y={node.y} width={NODE_WIDTH} height={node.height} rx={2} fill={node.color} fillOpacity={node.column === 1 ? 1 : 0.75} />
                    <text
                      x={tx}
                      y={node.y + node.height / 2}
                      dy="0.35em"
                      textAnchor={left ? "end" : "start"}
                      paintOrder="stroke"
                      className="fill-foreground stroke-background text-xs"
                      strokeWidth={4}
                      strokeLinejoin="round"
                    >
                      <tspan className="font-semibold">{shortLabel}</tspan>
                      <tspan className="fill-muted-foreground" dx={6}>
                        {value(node.value)}
                      </tspan>
                    </text>
                    {node.failed > 0 && (
                      <circle cx={left ? node.x - 4 : node.x + NODE_WIDTH + 4} cy={node.y - 4} r={3.5} className="fill-destructive">
                        <title>{t("overview.flow.failed", formatCount(node.failed, locale))}</title>
                      </circle>
                    )}
                  </g>
                )
              })}
            </svg>
          )}
          {(activeNode || activeBand) && (
            <div
              className={`bg-popover text-popover-foreground border-(--overlay-border) shadow-(--shadow-overlay) absolute top-1 z-10 rounded-md border px-2.5 py-1.5 text-xs ${
                effectiveSelected !== null ? "pointer-events-auto" : "pointer-events-none"
              } ${calloutSide}`}
            >
              <div className={effectiveSelected !== null ? "min-w-0 pr-7 font-semibold max-md:pr-11" : "min-w-0 font-semibold"}>
                {activeNode
                  ? activeNode.label
                  : `${nodes[activeBand!.source].label} → ${nodes[activeBand!.target].label}`}
              </div>
              {effectiveSelected !== null && (
                <Button
                  type="button"
                  variant="ghost"
                  size="icon-xs"
                  aria-label={t("status.close")}
                  onClick={(e) => {
                    e.stopPropagation()
                    clearSel()
                  }}
                  className="absolute top-0.5 right-0.5"
                >
                  <X />
                </Button>
              )}
              {activeNode && (
                <>
                  <div className="text-muted-foreground tabular-nums">{value(activeNode.value)}</div>
                  {activeNode.failed > 0 && <div className="text-destructive">{t("overview.flow.failed", formatCount(activeNode.failed, locale))}</div>}
                  {activeNode.parts.length > 0 && (
                    <>
                      <div className="text-muted-foreground mt-1">{t("overview.flow.includes")}</div>
                      {activeNode.parts.map((part, i) => (
                        <div key={i} className="flex justify-between gap-4 tabular-nums">
                          <span className="text-muted-foreground">{part.label}</span>
                          <span>{value(part.value)}</span>
                        </div>
                      ))}
                    </>
                  )}
                </>
              )}
              {activeBand && (
                <div className="text-muted-foreground tabular-nums">{value(activeBand.value)}</div>
              )}
            </div>
          )}
        </div>
        <p className="sr-only" aria-live="polite" aria-atomic="true">
          {effectiveSelected !== null && (activeNode || activeBand)
            ? activeNode
              ? `${activeNode.label} · ${value(activeNode.value)}${activeNode.failed > 0 ? ` · ${t("overview.flow.failed", formatCount(activeNode.failed, locale))}` : ""}`
              : `${nodes[activeBand!.source].label} → ${nodes[activeBand!.target].label} · ${value(activeBand!.value)}`
            : ""}
        </p>
      </div>
      {hasFailure && (
        <ul aria-label={t("overview.flow.legend")} className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1.5 border-t pt-2.5 text-xs text-muted-foreground">
          <li className="inline-flex items-center gap-1.5">
            <span aria-hidden="true" className="size-2.5 shrink-0 rounded-full bg-destructive" />
            <span>{t("overview.flow.failed_legend")}</span>
          </li>
        </ul>
      )}
      {footer}
      {table}
    </div>
  )
}
