import * as React from "react"
import { Button } from "@/components/ui/button"
import { StatusDot, type StatusTone } from "@/components/status-dot"
import { useI18n } from "@/i18n"
import { AccountSaveError, retestModels } from "./actions"
import type { Account, Directory, Outcome, Probe } from "./contract"
import { GrantReview } from "./grant-review"
import { unresolvedGrants } from "./grants"
import { failures, mergeOutcomes, needsRetest, verdict, type Verdict } from "./outcome"
import { useVendorWrite } from "./use-vendor-write"

const TONES: Record<Verdict, StatusTone> = { added: "ok", partial: "warn", failed: "danger", disabled: "muted", unknown: "warn" }

/** The request record of a test. */
export function RecordLink({ probe }: { probe: Probe }) {
  const { t } = useI18n()
  return probe.request_id ? <a className="inline-flex min-h-6 items-center text-primary underline-offset-4 hover:underline max-sm:min-h-11"
    href={"/traces?id=" + encodeURIComponent(probe.request_id)}>{t(probe.status === "probe_failed" ? "vendors.viewError" : "request.view")}</a> : null
}

export function useFailureText() {
  const { t } = useI18n()
  return (probe: Probe) => probe.http_status ? "HTTP " + probe.http_status
    : probe.error?.type === "egress_address_blocked" ? t("vendors.addressBlocked") : t("vendors.noHTTPStatus")
}

type Tested = { account?: Account; rows: Outcome[] }

/** Test only the failed models again. A lost reply stops here instead of repeating paid tests. */
export function useRetest(initial: Tested, desired: string[], saved?: (account: Account) => void) {
  const begin = useVendorWrite("/admin/api/connections")
  const [state, setState] = React.useState(initial)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const failed = needsRetest(state.rows)
  const account = state.account
  async function run() {
    if (busy || error || !account || !failed.length) return
    const write = begin(() => { setBusy(false); setError(new AccountSaveError(0, "")) })
    if (!write) return
    setBusy(true)
    try {
      const next = await retestModels(account, failed, desired, write.current)
      if (!write.current()) return
      setState({ account: next.connection, rows: mergeOutcomes(state.rows, next.results) })
      if (next.activationError) setError(next.activationError)
      else saved?.(next.connection)
    } catch (e) {
      if (write.current()) setError(e)
    } finally {
      write.finish()
      setBusy(false)
    }
  }
  return { ...state, failed, busy, error, run: account && failed.length > 0 && !error ? run : undefined }
}

/** Every tested model with its own result, failed ones first. */
export function OutcomeList({ account, rows, names, directory, desired }: Tested & {
  names?: ReadonlyMap<string, string>; directory: Directory; desired: string[]
}) {
  const { t } = useI18n()
  const failureText = useFailureText()
  const pending = React.useMemo(() => unresolvedGrants(account, rows, desired), [account, rows, desired])
  const [grants, setGrants] = React.useState({ from: pending, items: pending })
  if (grants.from !== pending) setGrants({ from: pending, items: pending })
  const verdicts = rows.map(row => ({ row, state: verdict(row) }))
  const order = ["failed", "unknown", "partial", "disabled", "added"]
  const added = verdicts.filter(v => v.state === "added" || v.state === "partial").length
  const failed = verdicts.filter(v => v.state === "failed" || v.state === "partial").length
  return <div className="space-y-2">
    <p role="status" className="font-semibold tabular-nums">{t("vendors.outcomeSummary", added, failed)}</p>
    <ul className="max-h-60 divide-y overflow-y-auto" data-testid="vendor-outcomes">
      {verdicts.sort((a, b) => order.indexOf(a.state) - order.indexOf(b.state)).map(({ row, state }) => {
        const several = row.deployments.length > 1
        const base = account?.deployments.find(d => d.upstream_model === row.upstream_model && d.public_model === row.public_model)?.base_model
        return <li key={row.upstream_model} data-outcome={row.upstream_model} className="flex flex-wrap items-center gap-x-3 gap-y-1 py-1.5 text-sm">
          <span className="min-w-36 font-semibold wrap-anywhere">{base ? t("vendors.modelPair", row.upstream_model, base) : names?.get(row.upstream_model) ?? row.upstream_model}</span>
          <StatusDot tone={TONES[state]} label={t(`vendors.outcome.${state}`)} />
          {failures(row).map((probe, i) => <span key={i} className="flex flex-wrap items-center gap-x-2 text-xs text-muted-foreground">
            {several && (directory.protocols.find(p => p.id === probe.protocol)?.name ?? probe.protocol)}
            <span className="font-semibold text-destructive">{failureText(probe)}</span>
            {t("vendors.savedDisabled")}
            <RecordLink probe={probe} />
          </span>)}
          {row.deployments.map((probe, i) => probe.status !== "probe_failed" && probe.request_id && <span key={"r" + i} className="flex items-center gap-x-2 text-xs text-muted-foreground">
            {several && (directory.protocols.find(p => p.id === probe.protocol)?.name ?? probe.protocol)}
            <RecordLink probe={probe} />
          </span>)}
          {row.deployments.filter(d => d.status.startsWith("activation_")).map((d, i) => <span key={"a" + i} className="text-xs text-destructive">
            {t(d.status === "activation_conflict" ? "vendors.activation_conflict" : "vendors.activation_unknown")}
          </span>)}
          {row.groups_status === "failed" && <span className="text-xs text-destructive">{t("vendors.grantFailure")}</span>}
        </li>
      })}
    </ul>
    {rows.some(row => failures(row).some(p => p.error?.type === "egress_address_blocked")) &&
      <p className="text-xs text-warning">{t("vendors.egress")}</p>}
    <GrantReview items={grants.items} change={items => setGrants({ from: pending, items })} />
  </div>
}

export function OutcomeActions({ run, busy, done }: { run?: () => void; busy: boolean; done: () => void }) {
  const { t } = useI18n()
  return <div className="flex flex-wrap items-center gap-2">
    <Button type="button" disabled={busy} data-testid="vendor-outcome-done" onClick={done}>{t("vendors.done")}</Button>
    {run && <Button type="button" variant="outline" disabled={busy} data-testid="vendor-retest" onClick={run}>
      {t(busy ? "vendors.testing" : "vendors.retest")}
    </Button>}
  </div>
}
