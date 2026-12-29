import * as React from "react"
import { Section } from "@/components/facts"
import { Table, TableBody, TableCell, TableFooter, TableHead, TableHeader, TableRow } from "@/components/ui/table"
import { useI18n } from "@/i18n"
import { isCacheWrite, priced, unitPrice, type Amounts, type Dimension } from "./data"

type T = ReturnType<typeof useI18n>["t"]

/** The name of what a provider counts. */
export function dimName(dim: string, cached: boolean, t: T) {
  if (dim === "unpriced_search_fee") return t("usage.searchFee")
  if (dim === "web_search_requests") return t("people.webSearch")
  if (dim === "call") return t("usage.calls")
  if (dim === "credit") return t("usage.credits")
  if (dim === "input_tokens") return t(cached ? "usage.input_fresh" : "usage.input")
  if (dim === "output_tokens") return t("usage.output")
  if (dim === "cache_read_tokens") return t("usage.read")
  const kept = dim.match(/^cache_write_(\w+)_tokens$/)?.[1]
  return isCacheWrite(dim) ? [t("usage.write"), kept].filter(Boolean).join(" · ") : dim.replaceAll("_", " ")
}

const isCache = (d: Dimension) => d.dim === "cache_read_tokens" || isCacheWrite(d.dim)

// How the cost of one request adds up. A cache that was not used has no row.
export function CostTable({ dims: all, cost, saved: savings, recorded = false }: { dims: Dimension[]; cost: React.ReactNode; saved?: Amounts; recorded?: boolean }) {
  const { t, locale } = useI18n()
  const dims = all.filter(d => d.quantity > 0 || !isCache(d))
  const cached = dims.some(isCache)
  const perToken = (d: Dimension) => d.dim.endsWith("_tokens")
  const onlyTokens = dims.every(perToken)
  const price = (d: Dimension) => {
    if (!priced(d) || d.unit_price == null) return "—"
    if (!perToken(d)) return unitPrice(d.unit_price, d.currency, recorded)
    const million = unitPrice(d.unit_price * 1e6, d.currency, recorded)
    return onlyTokens ? million : t("usage.per_million", million)
  }
  const saved = Object.entries(savings ?? {}).map(([code, amount]) => unitPrice(amount, code, recorded)).join(" + ")
  const number = "text-right text-xs"
  if (!dims.length) return null
  return <Section title={t("usage.adds_up")}>
    <Table data-testid="request-cost" className="mt-1 max-sm:table-fixed max-sm:[&_th]:whitespace-normal max-sm:[&_td]:whitespace-normal max-sm:[&_td]:wrap-anywhere max-sm:[&_th]:wrap-anywhere max-sm:[&_td]:px-1 max-sm:[&_th]:px-1">
      <TableHeader><TableRow>
        <TableHead className="ps-0">{t("usage.kind")}</TableHead>
        <TableHead className="text-right">{t("usage.quantity")}</TableHead>
        <TableHead className="text-right">{t(onlyTokens ? "usage.price_million" : "usage.unit_price")}</TableHead>
        <TableHead className="pe-0 text-right">{t("usage.cost")}</TableHead>
      </TableRow></TableHeader>
      <TableBody>{dims.map((d, i) => <TableRow key={i}>
        <TableCell className="ps-0 whitespace-normal">{dimName(d.dim, cached, t)}</TableCell>
        <TableCell className={number}>{d.dim === "unpriced_search_fee" ? "—" : d.quantity.toLocaleString(locale)}</TableCell>
        <TableCell className={number}>{price(d)}</TableCell>
        <TableCell className={`pe-0 ${number}`}>{priced(d) ? unitPrice(d.cost, d.currency, recorded) : d.price_status === "unknown" ? t("usage.unpriced") : "—"}</TableCell>
      </TableRow>)}</TableBody>
      <TableFooter className="bg-transparent"><TableRow>
        <TableCell colSpan={2} className="ps-0">{t("usage.total")}</TableCell>
        <TableCell colSpan={2} className={`pe-0 ${number} whitespace-normal`}>{cost}</TableCell>
      </TableRow></TableFooter>
    </Table>
    {saved && <p className="mt-2 text-xs text-muted-foreground">{t("usage.cache_saved", saved)}</p>}
  </Section>
}
