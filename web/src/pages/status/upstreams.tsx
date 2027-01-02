import { ScrollText } from "lucide-react"

import { Heading } from "@/components/heading"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { opensRow, plainClick } from "@/lib/rows"
import { formatDuration } from "@/lib/time"
import { formatCount, formatPercent, LINK } from "../overview/overview-data"
import { failuresPath, type HealthVerdict } from "./health"
import { ProviderDot, ProviderFailures } from "./verdict"

// 单页内跳转并通知外壳更新当前视图，避免整页刷新丢失内存态。
function navigate(path: string) {
  window.history.pushState(null, "", path)
  window.dispatchEvent(new PopStateEvent("popstate"))
}

/** Every provider, also one that is turned off, as the gateway judges and orders them. */
export function ProviderHealth({ verdict }: { verdict?: HealthVerdict }) {
  const { t, locale } = useI18n()
  const rows = verdict?.providers
  if (!verdict || !rows?.length) return null
  const { from, to } = verdict
  return (
    <section data-testid="status-upstreams" aria-label={t("status.providers.title")} className="space-y-2 text-sm">
      <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
        <div className="flex flex-wrap items-baseline gap-x-2">
          <Heading level={2}>{t("status.providers.title")}</Heading>
          <span className="text-muted-foreground tabular-nums">{rows.length}</span>
          <span className="text-muted-foreground text-xs">{t("status.recent_window_24h")}</span>
        </div>
        <a href="/vendors" className={`${LINK} text-xs`}>{t("status.providers.manage")}</a>
      </div>

      <Table className="table-fixed">
        <TableHeader>
          <TableRow>
            <TableHead className="w-2/5 sm:w-3/12">{t("status.providers.col_provider")}</TableHead>
            <TableHead className="w-1/3 sm:w-4/12">{t("status.providers.col_state")}</TableHead>
            <TableHead className="hidden text-end sm:table-cell sm:w-2/12">{t("status.providers.col_requests")}</TableHead>
            <TableHead className="w-1/4 text-end max-sm:pr-0 sm:w-2/12">{t("status.providers.col_failed")}</TableHead>
            <TableHead className="hidden text-end lg:table-cell lg:w-2/12">{t("status.providers.col_latency")}</TableHead>
            <TableHead className="hidden w-10 sm:table-cell"><span className="sr-only">{t("status.providers.col_records")}</span></TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((p) => {
            const page = p.from_config ? undefined : `/vendors/${encodeURIComponent(p.connection)}`
            const recordsHref = "/traces?" + new URLSearchParams({ type: "model", account: p.connection, from, to })
            const requests = formatCount(p.requests, locale)
            const records = t("status.providers.open_traces", p.name)
            const latency = p.p50_latency_ms !== null && p.p95_latency_ms !== null && [p.p50_latency_ms, p.p95_latency_ms].map((ms) => formatDuration(ms, locale, t))
            const openRecords = (e: React.MouseEvent) => {
              e.stopPropagation()
              if (!plainClick(e)) return
              e.preventDefault()
              navigate(recordsHref)
            }
            return (
              <TableRow key={p.connection} data-testid="status-upstream-row" data-state={p.state}
                className="tabular-nums" onClick={page ? (e) => { if (!plainClick(e) || !opensRow(e)) return; navigate(page) } : undefined}>
                <TableCell className="py-2.5 whitespace-normal wrap-anywhere">
                  {page ? <a href={page} data-row-main="" data-row-title="" className="block w-fit font-semibold text-foreground underline-offset-4 hover:underline max-sm:min-h-0!"
                    onClick={(e) => {
                      e.stopPropagation()
                      if (!plainClick(e)) return
                      e.preventDefault()
                      navigate(page)
                    }}>{p.name}</a>
                    : <span className="block font-semibold">{p.name}</span>}
                  {!p.from_config && <span className="mt-0.5 block text-xs text-muted-foreground">{t("status.providers.models", formatCount(p.models, locale))}</span>}
                  {/* What has no column of its own at this width. */}
                  <a href={recordsHref} className={`${LINK} mt-0.5 flex w-fit text-xs sm:hidden`} onClick={openRecords}>{t("status.providers.requests_short", requests)}</a>
                  {p.requests > 0 && <span className="mt-0.5 flex flex-wrap gap-x-2 text-xs text-muted-foreground lg:hidden">
                    {t("status.providers.latency")}
                    {latency ? latency.map((ms, i) => <span key={i} className="whitespace-nowrap">{i ? "P95" : "P50"} {ms}</span>) : <span>{t("vendors.fewSamples")}</span>}
                  </span>}
                </TableCell>
                <TableCell className="py-2.5 text-xs whitespace-normal wrap-anywhere">
                  <div className="flex flex-col items-start gap-0.5">
                    <ProviderDot health={p} />
                    {/* The figures of the whole provider stand in their own columns. */}
                    {p.worst_model && <ProviderFailures period={verdict} health={p} />}
                  </div>
                </TableCell>
                <TableCell className="hidden py-2.5 text-end sm:table-cell">{requests}</TableCell>
                <TableCell className="max-sm:pr-0 py-2.5 text-end whitespace-normal">
                  {p.failures ? <a href={failuresPath(verdict, { account: p.connection })} className={LINK} onClick={(e) => e.stopPropagation()}>
                    {t("status.providers.failed_rate", formatCount(p.failures, locale), formatPercent(p.failure_rate, locale))}
                  </a> : p.requests ? "0" : "—"}
                </TableCell>
                <TableCell className="hidden py-2.5 text-end text-xs text-muted-foreground lg:table-cell">
                  {latency ? latency.join(" / ") : (p.requests ? t("vendors.fewSamples") : "—")}
                </TableCell>
                <TableCell className="hidden py-2.5 text-end sm:table-cell">
                  <a href={recordsHref} aria-label={records} title={records}
                    className="inline-flex size-6 items-center justify-center rounded-sm text-muted-foreground hover:text-foreground"
                    onClick={openRecords}>
                    <ScrollText aria-hidden className="size-4" />
                  </a>
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </section>
  )
}
