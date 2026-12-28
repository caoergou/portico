import { useI18n } from "@/i18n"
import { useTime } from "@/lib/time-zone"
import { protocols, type Capability, type Check, type Model } from "./data"

const features = ["tool_call", "vision", "structured_output", "reasoning", "streaming", "disconnect"] as const
const tone = {
  untested: "text-muted-foreground", passed: "text-success", failed: "text-destructive",
  unsupported: "text-foreground", mixed: "text-warning", partial: "text-warning",
}

export function featureCoverage(item?: Check) {
  const { total = 0, passed = 0, failed = 0, unsupported = 0 } = item ?? {}
  if (![total, passed, failed, unsupported].every(n => Number.isSafeInteger(n) && n >= 0)) return "untested"
  const tested = passed + failed + unsupported
  if (!tested || tested > total) return "untested"
  if (tested < total) return "partial"
  if (passed === total) return "passed"
  if (failed === total) return "failed"
  if (unsupported === total) return "unsupported"
  return "mixed"
}

type Props = { model: Model; capabilities?: Capability[] | null; protocol: string }

export function FeatureCoverage({ model, capabilities, protocol }: Props) {
  const { t } = useI18n()
  const time = useTime()
  // The capability name matches the public catalog ID even when its internal ID is qualified.
  const cap = capabilities?.find(c => c.kind === "model" && c.entitled && c.available &&
    c.id.startsWith("model:managed/") && c.name === model.id && c.client_protocols?.includes(protocol))
  if (!cap || !protocols.has(protocol) || !model.client_protocols?.includes(protocol)) return null
  const results = cap.model_profile?.verified_features?.[protocol]
  return <details className="space-y-2" data-fp-page={protocol}>
    <summary className="cursor-pointer py-1 font-medium">{t("connect.checks")}</summary>
    <p className="text-xs text-muted-foreground">{t("connect.check_hint", protocols.get(protocol)!)}</p>
    <ul className="divide-y">
      {features.map(feature => {
        const item = results?.[feature]
        const state = featureCoverage(item)
        const notes = []
        if (item && state !== "untested") {
          if (item.total > 1) {
            notes.push(t("connect.check_count", item.passed ?? 0, item.total))
            if (item.failed) notes.push(t("connect.check_failures", item.failed))
            if (item.unsupported) notes.push(t("connect.check_exclusions", item.unsupported))
          }
          if (typeof item.checked_at === "string" && Number.isFinite(Date.parse(item.checked_at))) {
            notes.push(t("connect.checked", time.full(item.checked_at)))
          }
        }
        return <li key={feature} data-feature={feature} data-state={state} className="space-y-1 py-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <span>{t(`connect.probe_${feature}`)}</span>
            <span className={tone[state]}>{t(`connect.check_${state}`)}</span>
          </div>
          {!!notes.length && <p className="text-xs text-muted-foreground">{notes.join(" · ")}</p>}
        </li>
      })}
    </ul>
  </details>
}
