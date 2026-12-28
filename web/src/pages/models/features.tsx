import * as React from "react"

import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { Time } from "@/components/time"
import { useI18n } from "@/i18n"
import { en } from "@/i18n/en"
import { featureKey, features, type Feature } from "@/lib/features"
import { portalJSON, usePortal } from "@/lib/portal"
import { tracePath } from "../status/data"
import { strings, type Route } from "./data"
import { routePath } from "./writes"

type Identity = { channel_id: string; revision: number }
type Evidence = Identity & {
  feature: Feature
  protocol: string
  status: "passed" | "failed" | "unsupported"
  detail?: string
  current: boolean
  request_ids: string[]
  checked_at: string
}
type History = Identity & { results: Evidence[] }

function validEvidence(entry: Evidence, row: Route) {
  return entry?.channel_id === row.id && Number.isSafeInteger(entry.revision)
    && features.includes(entry.feature) && typeof entry.protocol === "string"
    && typeof entry.current === "boolean" && (!entry.current || entry.revision === row.revision)
    && ["passed", "failed", "unsupported"].includes(entry.status)
    && strings(entry.request_ids) && Number.isFinite(Date.parse(entry.checked_at))
}

function FeatureResult({ entry, name }: { entry: Evidence; name: string }) {
  const { t } = useI18n()
  const detail = `models.f_${entry.detail}`
  return (
    <div data-feature-result={entry.status} className="py-2 text-sm">
      <p>
        <span className="font-semibold">{t(featureKey(entry.feature))}</span>{" · "}
        <span className={entry.status === "passed" ? "text-success" : entry.status === "failed" ? "text-destructive" : "text-muted-foreground"}>{t(`models.${entry.status}`)}</span>
        {entry.status !== "passed" && detail in en && " · " + t(detail as keyof typeof en)}
      </p>
      <p className="flex flex-wrap gap-x-3 text-xs text-muted-foreground">
        <span>{name} · <Time form="relative" value={entry.checked_at} /></span>
        {!entry.current && <span className="text-warning">{t("models.previousConfig")}</span>}
        {entry.request_ids.map((id) => <a key={id} className="font-mono text-primary hover:underline max-md:min-h-11" href={tracePath(id)}>{t("models.trace", id)}</a>)}
      </p>
    </div>
  )
}

function FormatHistory({ route, name, version }: { route: Route; name: (id: string) => string; version: number }) {
  const valid = React.useCallback((h: History) => h?.channel_id === route.id && Array.isArray(h.results) && h.results.every((e) => validEvidence(e, route)), [route])
  const history = usePortal<History>(routePath(route.id) + "/feature-probes", 0, valid)
  const { reload } = history
  React.useEffect(() => { if (version) reload() }, [version, reload])
  if (history.loading) return <PortalLoading />
  if (history.error) return <PortalErrorView error={history.error} retry={reload} />
  return history.data?.results.map((entry, i) => <FeatureResult key={i} entry={entry} name={name(entry.protocol)} />)
}

/** Feature tests of one supplier, sent in each API format it uses. */
export function FeatureTests({ routes, name, close }: { routes: Route[]; name: (id: string) => string; close: () => void }) {
  const { t } = useI18n()
  const [feature, setFeature] = React.useState<Feature>("tool_call")
  const [busy, setBusy] = React.useState(false)
  const [errors, setErrors] = React.useState<unknown[]>([])
  const [version, setVersion] = React.useState(0)
  const flight = React.useRef<AbortController | null>(null)
  React.useEffect(() => () => flight.current?.abort(), [])
  async function run() {
    const control = new AbortController()
    flight.current = control
    setBusy(true)
    setErrors([])
    const results = await Promise.allSettled(routes.map((route) => portalJSON<{ result: Evidence }>(routePath(route.id) + "/feature-probes", {
      method: "POST", signal: control.signal, body: { revision: route.revision, protocol: route.protocol, feature },
      validate: (p) => validEvidence(p.result, route) && p.result.feature === feature,
    })))
    if (control.signal.aborted) return
    setErrors(results.flatMap((r) => r.status === "rejected" ? [r.reason] : []))
    setVersion(version + 1)
    setBusy(false)
  }
  return (
    <div data-feature-tests="" className="mt-3 space-y-3 rounded-lg bg-muted p-4">
      <div className="flex flex-wrap items-center gap-2">
        <Select value={feature} onValueChange={(v) => setFeature(v as Feature)} disabled={busy}>
          <SelectTrigger aria-label={t("models.feature")}><SelectValue /></SelectTrigger>
          <SelectContent>{features.map((id) => <SelectItem key={id} value={id}>{t(featureKey(id))}</SelectItem>)}</SelectContent>
        </Select>
        <Button variant="outline" data-run-feature="" disabled={busy} onClick={run}>{t(busy ? "models.testing" : "models.testFeature")}</Button>
        <Button variant="ghost" onClick={close}>{t("models.close")}</Button>
      </div>
      <p className="text-xs text-muted-foreground">{t(feature === "video" ? "models.videoChargeNote" : "models.featureNote")}</p>
      {errors.map((error, i) => <PortalErrorView key={i} error={error} />)}
      <div role="status">{routes.map((route) => <FormatHistory key={route.id} route={route} name={name} version={version} />)}</div>
    </div>
  )
}
