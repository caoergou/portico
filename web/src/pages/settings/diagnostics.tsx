import * as React from "react"
import { NativeSelect } from "@/components/ui/native-select"
import { Button } from "@/components/ui/button"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Time } from "@/components/time"
import { useI18n } from "@/i18n"
import { portalJSON, usePortal } from "@/lib/portal"
import { formatDuration } from "@/lib/time"
import { accounts, endpoint, type Account, type Inventory, type ProxyRow } from "./proxy"

const targetsPath = "/admin/api/connections"
type Targets = { connections: Account[] }
type Result = { state: string; ip?: string; country?: string; city?: string; asn?: string; network?: string; is_hosting?: boolean }
type Echo = { state: string; proxy?: Result; direct?: Result }
export type Probe = { connection: string; auth: string; upstream: string; tls: string; upstream_http_status?: number; elapsed_ms: number; at: string }

function validTargets(value: Targets) {
  return accounts(value?.connections)
}

const stages = ["ok", "failed", "unconfirmed", "not_checked", "proxy_tls_failed", "not_applicable",
  "unconfigured", "rate_limited", "echo_unconfigured"] as const

export function stageTone(value?: string): string {
  switch (value) {
    case "ok":
      return "text-success"
    case "failed":
    case "proxy_tls_failed":
      return "text-destructive"
    case "rate_limited":
    case "unconfirmed":
    case "unconfigured":
      return "text-warning"
    default:
      return "text-muted-foreground"
  }
}

export function Stage({ value }: { value?: string }) {
  const { t } = useI18n()
  const stage = stages.find(s => s === value)
  return <span className={stageTone(stage)}>{t(`settings.${stage ?? "unknown"}`)}</span>
}

export function ProbeSummary({ probe }: { probe: Probe }) {
  const { t, locale } = useI18n()
  const httpStatus = typeof probe.upstream_http_status === "number" && Number.isInteger(probe.upstream_http_status) && probe.upstream_http_status > 0
    ? probe.upstream_http_status
    : undefined
  return (
    <div role="status" className="grid grid-cols-2 gap-1 tabular-nums">
      <p>{t("settings.link")} · <Stage value={probe.connection} /></p>
      <p>{t("settings.auth")} · <Stage value={probe.auth} /></p>
      <p>{t("settings.destination")} · <Stage value={probe.upstream} />{httpStatus !== undefined ? ` ${httpStatus}` : ""}</p>
      <p>TLS · <Stage value={probe.tls} /></p>
      <p className="col-span-full text-muted-foreground"><Time value={probe.at} /> · {formatDuration(probe.elapsed_ms, locale, t)}</p>
    </div>
  )
}

function Exit({ result }: { result?: Result }) {
  const { t } = useI18n()
  if (result?.state !== "ok") return <Stage value={result?.state} />
  return (
    <span className="wrap-anywhere">
      <code>{result.ip || t("settings.unknown")}</code>
      {" "}{[result.country, result.city, result.asn, result.network,
        typeof result.is_hosting === "boolean" && t(result.is_hosting ? "settings.hosting" : "settings.residential")].filter(Boolean).join(" · ")}
    </span>
  )
}

export function Diagnostics({ row, source }: { row: ProxyRow; source: Inventory }) {
  const { t } = useI18n()
  const targets = usePortal<Targets>(targetsPath, 0, validTargets)
  const [target, setTarget] = React.useState("")
  const [probe, setProbe] = React.useState<Probe>()
  const [echo, setEcho] = React.useState<Echo>()
  const [error, setError] = React.useState<unknown>()
  const [busy, setBusy] = React.useState(false)
  async function run(action: "probe" | "ip" | "compare") {
    if (busy) return
    setBusy(true)
    setError(undefined)
    const url = endpoint(row) + "/" + action
    try {
      if (action === "probe") {
        setProbe(undefined)
        setProbe(await portalJSON<Probe>(url, {
          method: "POST", body: { connection_id: target },
          validate: p => Number.isFinite(p?.elapsed_ms) && Number.isFinite(Date.parse(p.at)),
        }))
      } else {
        setEcho(undefined)
        setEcho(await portalJSON<Echo>(url, {
          method: "POST", body: {}, validate: e => e?.state === "echo_unconfigured" ||
            (e?.state === "checked" && !!e.proxy && (action === "ip" || !!e.direct)),
        }))
      }
    } catch (e) {
      setError(e)
    } finally {
      setBusy(false)
    }
  }
  return (
    <div className="space-y-3">
      {targets.loading && <PortalLoading />}
      {targets.error && <PortalErrorView error={targets.error} retry={targets.reload} />}
      {targets.data && (
        <div className="flex flex-wrap items-end gap-2">
          <label className="min-w-0 grow space-y-2">{t("settings.target")}
            <NativeSelect className="block" disabled={!targets.data.connections.length || busy}
              value={target} onChange={e => { setProbe(undefined); setTarget(e.target.value) }}>
              <option value="">{t(targets.data.connections.length ? "settings.choose" : "settings.noAccounts")}</option>
              {targets.data.connections.map(c => <option key={c.id} value={c.id}>{c.name}</option>)}
            </NativeSelect>
          </label>
          <Button variant="outline" disabled={busy || !target} onClick={() => run("probe")}>{t("settings.test")}</Button>
        </div>
      )}
      {probe && <ProbeSummary probe={probe} />}
      {source.echo_configured && row.configured ? <>
        <p className="text-muted-foreground">{t("settings.source", source.echo_source === "custom" ? t("settings.custom") : "ipquery.io")}</p>
        <div className="flex flex-wrap gap-2">
          <Button variant="outline" disabled={busy} onClick={() => run("ip")}>{t("settings.ip")}</Button>
          <Button variant="outline" disabled={busy} onClick={() => run("compare")}>{t("settings.compare")}</Button>
        </div>
      </> : <p>{t(!row.configured ? "settings.proxyUnavailableCheck" : "settings.echo_unconfigured")}</p>}
      {echo && <div role="status">
        {echo.state === "checked" ? <>
          <p>{t("settings.via")} · <Exit result={echo.proxy} /></p>
          {echo.direct && <p>{t("settings.direct")} · <Exit result={echo.direct} /></p>}
        </> : <Stage value={echo.state} />}
      </div>}
      {!!error && <PortalErrorView error={error} />}
    </div>
  )
}
