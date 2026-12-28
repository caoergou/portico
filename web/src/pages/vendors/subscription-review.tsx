import * as React from "react"
import { BotIcon, BoxIcon, TriangleAlertIcon, UsersIcon } from "lucide-react"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { PanelFooter } from "@/components/side-panel"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { PortalError, portalJSON } from "@/lib/portal"
import { ContractNotice, validAgreement, type AgreementReview } from "./subscription-agreement"
import { checkSubscriptionSave, pendingOperation, saveSubscription, startNewReview, type Receipt } from "./subscription-save"
import { accountPath, type Account, type Subscription } from "./contract"

type Reader = { id: string; name: string; service: boolean; owner?: string; models?: string[] }
type Target = { model: string; upstream: string; protocol: string; endpoint: string }
type RoutingChange = { model: string; before: number; after: number; limits_before?: number; limits_after?: number; paused?: boolean }
export type Preview = AgreementReview & {
  routing?: RoutingChange[]
  targets: Record<string, Target>; needs_saved_key?: boolean; restricted_target?: boolean
  automation: boolean; paid_first?: string[]; protected_names?: string[]; eligible: Reader[]; current: Reader[]
  changed_slots?: string[]; changed_targets?: string[]
  slots: string[]; models: string[]; can_approve: boolean; preview: string
}

function count(n: number) {
  return Number.isSafeInteger(n) && n >= 0
}

export function validRouting(data: Pick<Preview, "routing" | "models">) {
  const list = data.routing
  if (list === undefined) return true
  return Array.isArray(list) && Array.isArray(data.models) && data.models.length === list.length &&
    list.every((r, i) => r?.model === data.models[i] && count(r.before) && count(r.after) &&
      [r.limits_before, r.limits_after].every(n => n === undefined || count(n)) &&
      (r.paused === undefined || typeof r.paused === "boolean"))
}

export function ApprovalRouting({ rows }: { rows: RoutingChange[] }) {
  const { t } = useI18n()
  return <ul className="divide-y rounded-lg border px-3">
    {rows.map(r => <li key={r.model} className="space-y-1 py-2 wrap-anywhere">
      <p className="font-medium">{r.model}</p>
      <div className="flex flex-wrap gap-x-4 gap-y-1 text-xs tabular-nums">
        <span>{t("vendors.accountsChange", r.before, r.after)}</span>
        {r.limits_before !== undefined && r.limits_after !== undefined ?
          <span>{t("vendors.limitsChange", r.limits_before, r.limits_after)}</span> :
          <span className="text-muted-foreground">{t(r.after > 1 ? "vendors.limitsShared" : "vendors.limitsUnknown")}</span>}
      </div>
      {r.paused && <p className="text-xs text-warning">{t("vendors.keepPaused")}</p>}
    </li>)}
  </ul>
}

function valid(value: Preview) {
  return validAgreement(value) && validRouting(value) && typeof value.preview === "string" && !!value.preview && typeof value.can_approve === "boolean" &&
    [value.slots, value.models, value.changed_slots ?? [], value.changed_targets ?? [], value.paid_first ?? [], value.protected_names ?? []].every(list =>
      Array.isArray(list) && list.every(v => typeof v === "string")) &&
    !!value.targets && typeof value.targets === "object" && !Array.isArray(value.targets) &&
    Object.values(value.targets).every(row => [row?.model, row?.upstream, row?.protocol, row?.endpoint].every(v => typeof v === "string")) &&
    typeof value.automation === "boolean" && [value.eligible, value.current].every(rows =>
      Array.isArray(rows) && rows.every(r => r.id && (!r.owner || typeof r.owner === "string") && typeof r.service === "boolean" && (!r.models || Array.isArray(r.models))))
}

export function review(account: Account, sub: Subscription, signal?: AbortSignal) {
  return portalJSON<Preview>(accountPath(account.id) + "/subscription-preview", {
    method: "POST", signal, validate: valid, body: { revision: account.revision, consent_revision: sub.revision },
  })
}

const key = (r: Reader) => (r.service ? "service_accounts/" : "members/") + r.id
const label = (r: Reader) => r.name && r.name !== r.id ? r.name + " · " + r.id : r.id
export function difference(before: Reader[], after: Reader[]) {
  const next = new Map(after.map(r => [key(r), r.models]))
  return before.flatMap(r => {
    const models = r.models?.filter(name => !next.get(key(r))?.includes(name))
    return models?.length ? [{ ...r, models }] : []
  })
}

export function ScopeCounts({ rows }: { rows: Reader[] }) {
  const { t } = useI18n()
  const services = rows.filter(r => r.service).length
  const models = new Set(rows.flatMap(r => r.models ?? []))
  const items = [
    { Icon: UsersIcon, name: t("vendors.subPeopleCount"), count: rows.length - services },
    { Icon: BotIcon, name: t("vendors.subServicesCount"), count: services },
    { Icon: BoxIcon, name: t("vendors.subModelsCount"), count: models.size },
  ]
  return <dl className="grid grid-cols-3 divide-x text-center">
    {items.map(({ Icon, name, count }) => <div key={name} className="space-y-1 px-1">
      <dt className="flex flex-wrap items-center justify-center gap-1 text-xs text-muted-foreground"><Icon aria-hidden className="size-3.5" />{name}</dt>
      <dd className="text-page-title font-semibold tabular-nums">{count}</dd>
    </div>)}
  </dl>
}

export function Audience({ rows, title, expanded = false }: { rows: Reader[]; title: string; expanded?: boolean }) {
  const { t } = useI18n()
  return !!rows.length && <details open={expanded} className="min-w-0">
    <summary className="cursor-pointer py-3 font-medium">{title} · {rows.length}</summary>
    <ul className="divide-y border-t">
      {rows.map(r => <li key={key(r)} className="flex flex-wrap justify-between gap-x-3 py-2">
        <span>{label(r)}{r.service && <span className="ms-2 text-xs text-muted-foreground">{r.owner ? t("people.owner", r.owner) : t("vendors.subServices")}</span>}</span>
        <span className="text-muted-foreground">{r.models?.join(", ")}</span>
      </li>)}
    </ul>
  </details>
}

export function ApprovalScope({ preview }: { preview: Pick<Preview, "eligible" | "current" | "can_approve" | "slots" | "changed_slots" | "changed_targets"> & Partial<Pick<Preview, "models">> }) {
  const { t } = useI18n()
  const before = preview.current
  const partial = preview.eligible.flatMap(person => {
    const allowed = new Set(person.models)
    const models = preview.models?.filter(m => !allowed.has(m))
    return models?.length ? [{ ...person, models }] : []
  })
  return <>
    <div className="rounded-lg bg-muted/50 p-4">
      {preview.eligible.length ? <ScopeCounts rows={preview.eligible} /> :
        <p className="flex items-center gap-2 font-medium"><TriangleAlertIcon className="size-4 shrink-0 text-warning" />{t("vendors.subZero")}</p>}
    </div>
    <div className="divide-y">
      <Audience rows={preview.eligible} title={t(preview.can_approve ? "vendors.subAfter" : "vendors.subModelGrants")} expanded={false} />
      {!!before.length && <Audience rows={difference(preview.eligible, before)} title={t("vendors.subGain")} />}
      <Audience rows={difference(before, preview.eligible)} title={t("vendors.subLoss")} expanded />
      <Audience rows={partial} title={t("vendors.subPartial")} />
      {!!preview.changed_targets?.length && <p className="py-2 text-warning">{t("vendors.subChangedTargets")} · {preview.changed_targets.join(", ")}</p>}
      {!!preview.changed_slots?.length && <p className="py-2 text-warning">{t("vendors.subChangedSlots")} · {preview.changed_slots.join(", ")}</p>}
      {preview.slots.length > 0 && <details>
        <summary className="cursor-pointer py-3">{t("vendors.subSlot")} · {preview.slots.length}</summary>
        <p>{preview.slots.join(", ")}</p>
      </details>}
    </div>
    {(!!before.length || !!preview.slots.length) && <p className="text-muted-foreground">{t("vendors.subLocal")}</p>}
  </>
}

// Only shown after an ambiguous save. A historical receipt cannot describe
// the latest account state if another administrator has made a change.
export function ReceiptCheck({ id, refresh }: { id: string; refresh: () => void }) {
  const { t } = useI18n()
  const [receipt, setReceipt] = React.useState<Receipt>()
  const [busy, setBusy] = React.useState(false)
  const [offline, setOffline] = React.useState(false)
  const confirmed = receipt && receipt.status !== "unconfirmed"
  async function check() {
    setBusy(true)
    try {
      const result = await checkSubscriptionSave(id)
      if (!result) return refresh()
      setReceipt(result)
      setOffline(false)
    } catch { setOffline(true) }
    finally { setBusy(false) }
  }
  return <div role="status" className="flex flex-wrap items-center gap-2">
    <p className={confirmed ? "text-foreground" : "text-warning"}>{confirmed
      ? t(receipt.status === "approved" ? "vendors.subReceiptApproved" : "vendors.subReceiptRevoked", receipt.revision)
      : t(offline ? "vendors.subReceiptOffline" : "vendors.subReceiptPending")}</p>
    <Button type="button" variant="outline" size="sm" disabled={busy} onClick={confirmed ? refresh : check}>
      {t(confirmed ? "vendors.subReadCurrent" : "shell.retry")}
    </Button>
    {(offline || receipt?.status === "unconfirmed") && <>
      <p className="text-xs text-muted-foreground">{t("vendors.subMayComplete")}</p>
      <Button type="button" variant="outline" size="sm" disabled={busy} onClick={() => { startNewReview(id); refresh() }}>
        {t("vendors.subNewReview")}
      </Button>
    </>}
  </div>
}

type Props = {
  account: Account; sub: Subscription; initial?: Preview; withdraw: boolean
  blocked: boolean; close: () => void; refresh: () => void
}
export function Review({ account, sub, initial: preview, withdraw, blocked, close, refresh }: Props) {
  const { t } = useI18n()
  const [accepted, setAccepted] = React.useState(false)
  const [error, setError] = React.useState<Error>()
  const [busy, setBusy] = React.useState(false)
  const summary = React.useRef<HTMLDivElement>(null)
  const conflict = error instanceof PortalError && error.status === 409
  const locked = busy || blocked || conflict
  const before = preview?.current ?? []
  const targets = Object.entries(preview?.targets ?? {})
  function finish() { close(); refresh() }
  async function run(action: "approve" | "revoke") {
    setError(undefined)
    setBusy(true)
    try {
      const scope = action === "approve" ? { preview: preview?.preview, automation: preview?.automation,
        provider_authorized: accepted, stops_at_limit: accepted,
        acknowledge_risk: accepted, notice_sha256: sub.current_notice_sha256 } : {}
      await saveSubscription(account, { action, revision: sub.revision, ...scope })
      finish()
    } catch (e) {
      setAccepted(false)
      setError(e instanceof Error ? e : new PortalError(0, ""))
    } finally { setBusy(false) }
  }
  React.useEffect(() => {
    if (preview || error) summary.current?.focus()
  }, [preview, error])
  return <div className="space-y-3 text-sm wrap-anywhere">
    <div ref={summary} tabIndex={-1} className="space-y-2 focus:outline-none">
      <div className="flex flex-wrap items-baseline gap-x-2">
        <p className="font-medium">{account.name}</p>
        <span className="text-xs text-muted-foreground">{[sub.plan.provider, sub.plan.plan, account.name !== account.id && (withdraw ? account.id : sub.subscription_id?.slice(4, 12))].filter(Boolean).join(" · ")}</span>
      </div>
      {error && (pendingOperation(account.id) ? <ReceiptCheck id={account.id} refresh={finish} /> :
        <PortalErrorView error={error} retry={finish} />)}
    </div>
    {busy && <PortalLoading />}
    {withdraw ? <>
      <p>{t("vendors.subWithdraw")}</p>
      {preview ? <Audience rows={before} title={t("vendors.subCurrent")} expanded /> : <p className="text-warning">{t("vendors.subMissing")}</p>}
      <p className="text-muted-foreground">{t("vendors.subLocal")}</p>
    </> : preview && <>
      <ContractNotice preview={preview} terms={sub.terms_url} />
      <div className="space-y-1">
        <details>
          <summary className="cursor-pointer font-medium">{t("vendors.subTargets")} · {preview.models.join(", ") || "—"}</summary>
          <ul className="divide-y text-muted-foreground">
            {targets.map(([id, target]) => <li key={id} className="py-2">
              <span className="text-foreground">{target.model === target.upstream ? target.model : target.model + " → " + target.upstream}</span> · {target.protocol}
              {targets.length !== 1 && <p className="text-xs">{target.endpoint}</p>}
            </li>)}
          </ul>
        </details>
        {targets.length === 1 && <p className="text-xs text-muted-foreground">{targets[0][1].endpoint}</p>}
        <p>{preview.can_approve && t("vendors.subBound")} <a className="whitespace-nowrap text-primary underline" href="/models">{t("vendors.subManage")}</a></p>
      </div>
      {preview.can_approve && !!preview.routing?.length && <ApprovalRouting rows={preview.routing} />}
      <ApprovalScope preview={preview} />
      {preview.restricted_target ? <p className="text-warning">{t("vendors.subEndpointBlocked")}</p>
        : preview.needs_saved_key ? <p className="text-warning">{t("vendors.subKeyRequired")}</p>
        : !preview.blocked && !preview.can_approve && <Remedy hasModels={!!preview.models.length} />}
      {preview.can_approve && <div className="space-y-2 border-t pt-3">
        <div className="flex items-start gap-2">
          <TriangleAlertIcon aria-hidden className="mt-0.5 size-4 shrink-0 text-warning" />
          <div className="space-y-1">
            {!!preview.paid_first?.length && <p className="font-medium text-warning">{t("vendors.subPaid")} · {preview.paid_first.join(", ")}</p>}
            {!!preview.protected_names?.length && <p className="font-medium">{t("vendors.subStop")} · {preview.protected_names.join(", ")}</p>}
            <p>{t("vendors.subRisk")}</p>
          </div>
        </div>
        <details><summary className="cursor-pointer py-2 text-muted-foreground">{t("vendors.subOriginal")}</summary>
          <p lang="en" className="text-muted-foreground">{sub.notice}</p>
        </details>
        <label className="flex min-h-11 items-start gap-2">
          <input type="checkbox" className="mt-1 size-4 shrink-0 accent-primary" checked={accepted} disabled={locked} onChange={e => setAccepted(e.target.checked)} />
          {t(preview.automation ? "vendors.subReviewedServices" : "vendors.subReviewed")}
        </label>
      </div>}
    </>}
    <PanelFooter>
      <div className="flex flex-wrap justify-between gap-2">
        <Button type="button" variant="outline" disabled={busy} onClick={close}>{t("vendors.cancel")}</Button>
        {withdraw ? <Button variant="destructive" disabled={locked || !!error} onClick={() => run("revoke")}>{t("vendors.subRevoke")}</Button> :
          preview?.can_approve && <Button disabled={locked || !accepted || !!error} onClick={() => run("approve")}>{t("vendors.subApprove")}</Button>}
      </div>
    </PanelFooter>
  </div>
}

export function Remedy({ hasModels }: { hasModels: boolean }) {
  const { t } = useI18n()
  return <div className="space-y-1">
    <p>{t(hasModels ? "vendors.subGrantFirst" : "vendors.subEnable")}</p>
    <a className="inline-flex min-h-11 items-center text-primary underline" href="/models">{t("vendors.subManage")}</a>
  </div>
}
