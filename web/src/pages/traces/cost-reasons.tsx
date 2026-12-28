import * as React from "react"
import { Check } from "lucide-react"

import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { Toggle } from "@/components/ui/toggle"
import { useI18n } from "@/i18n"
import { LINK } from "../overview/overview-data"
import { toolLabel, type CostReason } from "./data"
import { costReasonName } from "./filters"

const SHOWN = 3
const count = (n: number) => n.toLocaleString("en-US")

/** Why costs are unknown, above the list of these requests. Choosing a reason
 * narrows the list. The gateway decides the reason of each request. For the
 * requests missing beside a limit the reasons are only named: the filter of a
 * reason also has requests that no limit counts. */
export function CostReasons({ reasons = [], cost, busy, choose }: { reasons?: CostReason[]; cost: string; busy: boolean; choose: (cost: string) => void }) {
  const { t } = useI18n()
  const title = React.useId()
  const one = costReasonName(cost, t), named = cost === "uncounted"
  if (!reasons.length || (cost !== "unknown" && !one && !named)) return null
  const total = reasons.reduce((sum, r) => sum + r.requests, 0)
  return <section aria-labelledby={title} aria-busy={busy} className={busy ? "mt-4 mb-3 opacity-60" : "mt-4 mb-3"}>
    <div className="flex min-h-9 flex-wrap items-center justify-between gap-x-3 max-md:min-h-11">
      <Heading level={2} id={title}>{t("traces.whyUnknown")}</Heading>
      {one && <Button variant="link" className="px-0" onClick={() => choose("unknown")}>{t("traces.allUnknown", count(total))}</Button>}
    </div>
    <ul className="divide-y border-y">
      {reasons.map((r) => <li key={r.reason} data-reason={r.reason} className="flex flex-wrap items-center gap-x-4 gap-y-2 py-2">
        {named ? <p className="flex w-full justify-between gap-4 md:w-52"><span className="truncate">{costReasonName(r.reason, t) || r.reason}</span><span className="tabular-nums">{count(r.requests)}</span></p>
          : <Toggle variant="outline" className="w-full justify-start md:w-52" pressed={cost === r.reason}
            onPressedChange={(on) => choose(on ? r.reason : "unknown")}>
            {cost === r.reason && <Check aria-hidden />}
            <span className="truncate">{costReasonName(r.reason, t) || r.reason}</span>
            <span className="ms-auto font-normal tabular-nums">{count(r.requests)}</span>
          </Toggle>}
        <div className="min-w-0 flex-1 text-xs text-muted-foreground max-md:basis-full"><Next reason={r} /></div>
      </li>)}
    </ul>
  </section>
}

// What can be done about a reason, or whom it concerns.
function Next({ reason: { reason, items, held } }: { reason: CostReason }) {
  const { t } = useI18n()
  const [open, setOpen] = React.useState(false)
  if (reason === "running") return t("traces.runningNote")
  if (reason === "ended") return <>
    <p>{t("traces.endedNote")}</p>
    <p>{held === undefined ? t("traces.heldUnknown") : held === 1 ? t("traces.heldOne") : held ? t("traces.heldSome", count(held)) : t("traces.heldNone")}</p>
  </>
  const more = items.length - SHOWN
  // Every entry is as high as a link, so that the lines keep one distance.
  const line = items.some((item) => item.can_set_price) ? LINK_LINE : TEXT_LINE
  return <>
    <ul className="flex flex-wrap items-center gap-x-4 max-md:flex-col max-md:items-start">
      {(open ? items : items.slice(0, SHOWN)).map((item) => <li key={`${item.type} ${item.account} ${item.model}`} className={line}><span>
        {item.can_set_price
          ? <a href={"/models?" + new URLSearchParams({ model: item.model })} className={LINK}>{t("traces.setPrice", item.model)}</a>
          : [item.account, toolLabel(item, t) || item.model || t("request.model_unrecorded")].filter(Boolean).join(" · ")} <span className="tabular-nums">({count(item.requests)})</span>
      </span></li>)}
      {more > 0 && <li><Button variant="link" size="sm" className="px-0" aria-expanded={open} onClick={() => setOpen(!open)}>
        {open ? t("traces.fewerReasons") : t("traces.moreReasons", count(more))}
      </Button></li>}
    </ul>
    {reason === "unpriced" && items.some((item) => !item.type || item.type === "model") && <p>{t("traces.priceLater")}</p>}
  </>
}

const TEXT_LINE = "flex min-h-6 items-center wrap-anywhere"
const LINK_LINE = TEXT_LINE + " max-md:min-h-11"
