import { Heading } from "@/components/heading"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { formatDuration } from "@/lib/time"
import { confirmedUSD, formatPercent, formatUSD } from "../overview/overview-data"
import { stateText, StateDot } from "../status/verdict"
import { providerRows } from "../models/rows"
import { accountHealth } from "./account-state"
import { aggregate, type Attempts, type Speed } from "./history-data"
import type { Account, Directory } from "./contract"

const minimumSpeedSamples = 20

// Shared wording for the provider table, model detail and compact list.
// Older gateways reported the paired count without a reason for missing data.
export function speedLabels(speed: Speed | undefined, { t, locale }: ReturnType<typeof useI18n>) {
  const count = speed?.speed_samples
  const n = count != null && Number.isSafeInteger(count) && count > 0 ? count : 0
  const state = speed?.speed_status ?? (!n ? "none" : n < minimumSpeedSamples ? "few" : "known")
  const number = (v: number) => Math.round(v).toLocaleString(locale)
  const measured = (v?: number | null): v is number => v != null && Number.isFinite(v) && v >= 0
  const total = measured(speed?.total_p50_ms) ? formatDuration(speed.total_p50_ms, locale, t) : "—"
  const reasons = {
    no_stream: t("vendors.noStream"),
    missing_usage: t("vendors.noUsage"),
    no_success: t("vendors.noSuccess"),
    stream_failed: t("vendors.streamFailed"),
    unmeasured: t("vendors.unmeasured"),
    few: t("vendors.streamingSamples", n, minimumSpeedSamples),
    known: "—", none: "—",
  }
  const reason = Object.hasOwn(reasons, state) ? reasons[state] : "—"
  const ready = state === "known" && n >= minimumSpeedSamples
  const first = ready && measured(speed?.ttft_p50_ms) ? formatDuration(speed.ttft_p50_ms, locale, t) : reason
  const output = ready && measured(speed?.output_tps_p50) ? t("models.tokensPerSecond", number(speed.output_tps_p50))
    : n < minimumSpeedSamples && measured(speed?.non_stream_tps_p50) ? t("vendors.average", number(speed.non_stream_tps_p50)) : reason
  return { state, total, first, output }
}

type Totals = { requests: number | null; success: number | null }

// Requests and success add up across API formats; each format reports its own attempts.
export function rowTotals(ids: string[], directory: Directory): Totals {
  let requests = 0, succeeded = 0, judged = 0
  for (const id of ids) {
    const stat = directory.route_stats?.[id]
    if (stat?.requests == null) return { requests: null, success: null }
    requests += stat.requests
    succeeded += stat.succeeded ?? 0
    judged += (stat.succeeded ?? 0) + (stat.failed ?? 0)
  }
  return { requests, success: judged ? succeeded / judged : null }
}

function routesOf(account: Account) { return account.deployments }
function routeModel(route: Account["deployments"][number]) { return route.public_model }
function isOn(route: Account["deployments"][number]) { return route.enabled }

type Props = { name: string; accounts: Account[]; directory: Directory; stats: Map<string, Attempts> }

export function ProviderSummary({ name, accounts, directory, stats }: Props) {
  const { t, locale } = useI18n()
  const routes = accounts.flatMap(routesOf)
  const models = new Set(routes.map(routeModel))
  const enabled = new Set(routes.filter(isOn).map(routeModel))
  // The gateway lists the account that needs a look first at the top.
  const order = directory.health_verdict?.providers.map((p) => p.connection) ?? []
  const states = accounts.map((a) => accountHealth(a, directory)).sort((a, b) => order.indexOf(a?.connection ?? "") - order.indexOf(b?.connection ?? ""))
  const worst = states.find((h) => h && h.state !== "disabled") ?? states[0]
  const summary = aggregate(accounts, stats)
  const amount = summary ? confirmedUSD(summary.cost, summary.pending) : null
  return <TableRow className="text-muted-foreground" data-testid="vendor-summary">
    <TableCell colSpan={4} className="whitespace-normal wrap-anywhere">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 py-1 text-xs tabular-nums">
        <strong className="text-foreground">{name} · {t("vendors.accounts", accounts.length)}</strong>
        {worst && <StateDot state={worst.state}>{worst.state === "working" ? undefined : `${stateText(t, worst.state)} · ${worst.name}`}</StateDot>}
        <span>{t("vendors.activeModels", enabled.size, models.size)}</span>
        <span className="ms-auto">{t("vendors.success")} {summary?.success == null ? "—" : formatPercent(summary.success, locale)}
          {summary && " · " + t("vendors.requests", summary.requests.toLocaleString(locale))}</span>
        <span>{t("vendors.cost")} {amount == null ? "—" : formatUSD(amount)} {summary?.pending ? t("vendors.waiting", summary.pending) : ""}</span>
      </div>
    </TableCell>
  </TableRow>
}

// One line per provider model, with all API formats combined by the gateway.
export function ModelMetrics({ account, directory, stats }: { account: Account; directory: Directory; stats?: Attempts }) {
  const i18n = useI18n()
  const { t, locale } = i18n
  const rows = providerRows(account.deployments, () => account.id)
    .sort((a, b) => a.routes[0].public_model.localeCompare(b.routes[0].public_model) || a.upstream.localeCompare(b.upstream))
    .map(row => ({
      row, totals: rowTotals(row.routes.map(r => r.id), directory),
      speed: speedLabels(stats?.models?.find(m => m.upstream_model === row.upstream), i18n),
    }))
  const measured = rows.some(({ speed }) => speed.state !== "none")
  if (!rows.some(({ totals }) => totals.requests) && !measured) return null
  const labels = [t("vendors.requestsHead"), t("vendors.success")]
  if (measured) labels.push(t("vendors.totalTime"), t("vendors.firstToken"), t("vendors.outputSpeed"))
  return <section className="@container space-y-2" data-testid="vendor-model-metrics">
    <Heading level={3}>{t("vendors.byModel")}</Heading>
    <Table role="table" className="tabular-nums @max-4xl:block">
      <TableHeader role="rowgroup" className="@max-4xl:sr-only">
        <TableRow role="row">
          <TableHead role="columnheader">{t("vendors.models")}</TableHead>
          {labels.map(label => <TableHead role="columnheader" key={label} className="text-end"
            title={label === t("vendors.firstToken") ? t("models.timing") : undefined}>{label}</TableHead>)}
        </TableRow>
      </TableHeader>
      <TableBody role="rowgroup" className="@max-4xl:block">
        {rows.map(({ row, totals, speed }) => {
          const values = [totals.requests == null ? "—" : totals.requests.toLocaleString(locale),
            totals.success == null ? "—" : formatPercent(totals.success, locale), speed.total, speed.first, speed.output]
          return <TableRow role="row" key={row.key} className="@max-4xl:block @max-4xl:py-2">
            <TableCell role="cell" className="whitespace-normal wrap-anywhere @max-4xl:block @max-4xl:p-0 @max-4xl:pb-1">
              <span className="font-mono">{row.routes[0].public_model}</span>
              {row.upstream !== row.routes[0].public_model && <span className="block font-mono text-xs text-muted-foreground">{row.upstream}</span>}
            </TableCell>
            {labels.map((label, i) => <TableCell role="cell" key={label}
              className="text-end whitespace-normal @max-4xl:flex @max-4xl:items-baseline @max-4xl:justify-between @max-4xl:gap-3 @max-4xl:px-0 @max-4xl:py-0.5">
              <span aria-hidden className="shrink-0 text-xs text-muted-foreground @4xl:hidden">{label}</span>
              <span className="wrap-anywhere">{values[i]}</span>
            </TableCell>)}
          </TableRow>
        })}
      </TableBody>
    </Table>
    {measured && <p className="text-xs text-muted-foreground">{t("vendors.speedScope", minimumSpeedSamples)}</p>}
  </section>
}
