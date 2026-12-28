import * as React from "react"

import { Pager, PortalEmpty } from "@/components/portal"
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { formatDuration } from "@/lib/time"
import type { Account } from "./data"
import { count } from "./facts"

type Measurement = {
  speed_samples?: number | null
  ttft_p50_ms?: number | null
  ttft_p95_ms?: number | null
  output_tps_p50?: number | null
  output_tps_p95?: number | null
}
export type ModelMeasurement = Measurement & { upstream_model: string }
type History = { upstreams: (Measurement & { upstream_id: string; models?: ModelMeasurement[] })[] }

// Match historical account and route identifiers only to known local names.
export function accountSpeeds(h: History, accounts: Account[]) {
  const names = new Map<string, string>()
  for (const account of accounts) {
    names.set(account.id, account.name)
    for (const row of account.deployments) names.set("deployment:" + row.id, row.name)
  }
  return h.upstreams.flatMap((stats) => {
    const name = names.get(stats.upstream_id)
    return name ? [{ name, stats }] : []
  })
}

export function speedValues(row: Measurement) {
  const n = row.speed_samples
  const eligible = n != null && Number.isSafeInteger(n) && n > 0
  const rounded = (v?: number | null) => eligible && v != null && Number.isFinite(v) && v >= 0 ? Math.round(v) : null
  return [
    rounded(row.ttft_p50_ms), rounded(row.ttft_p95_ms),
    rounded(row.output_tps_p50), rounded(row.output_tps_p95), eligible ? n : null,
  ]
}

const labels = ["firstByte", "slowEnd", "outputSpeed", "fastEnd", "nSamples"] as const
const size = 50
type Translate = ReturnType<typeof useI18n>["t"]

function metric(t: Translate, locale: string, value: number | null, i: number) {
  if (value == null) return "—"
  if (i === 4) return count(value)
  return i < 2 ? formatDuration(value, locale, t) : t("models.tokensPerSecond", count(value))
}

export function ModelSpeed({ models }: { models: ModelMeasurement[] }) {
  const { t, locale } = useI18n()
  const [page, setPage] = React.useState(0)
  if (!models.length) return <PortalEmpty title={t("models.noSpeed")} />
  const selected = Math.min(page, Math.ceil(models.length / size) - 1)
  return (
    <>
      <Table data-speed-table="" className="table-fixed tabular-nums max-lg:block">
        <TableHeader className="max-lg:sr-only">
          <TableRow>
            <TableHead scope="col" className="w-1/4">{t("models.model")}</TableHead>
            {labels.map((id) => (
              <TableHead scope="col" key={id} className="text-right whitespace-normal"
                title={id === "firstByte" ? t("models.timing") : id === "nSamples" ? t("models.eligibility") : undefined}>
                {t(`models.${id}`)}
              </TableHead>
            ))}
          </TableRow>
        </TableHeader>
        <TableBody className="max-lg:block">
          {models.slice(selected * size, (selected + 1) * size).map((row) => (
            <TableRow key={row.upstream_model} className="max-lg:grid max-lg:grid-cols-2">
              <TableHead scope="row" className="col-span-2 wrap-anywhere whitespace-normal"><code>{row.upstream_model}</code></TableHead>
              {speedValues(row).map((value, i) => (
                <TableCell key={labels[i]} className="wrap-anywhere whitespace-normal lg:text-right">
                  <span aria-hidden className="block text-xs text-muted-foreground lg:hidden">{t(`models.${labels[i]}`)}</span>
                  {metric(t, locale, value, i)}
                </TableCell>
              ))}
            </TableRow>
          ))}
        </TableBody>
      </Table>
      <Pager page={selected} onPage={setPage} size={size} total={models.length} />
    </>
  )
}
