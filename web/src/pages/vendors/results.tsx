import * as React from "react"
import { ArrowUpRightIcon } from "lucide-react"
import { Heading } from "@/components/heading"
import { Pager, PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { useHeldDraft } from "@/lib/drafts"
import { useRefresh } from "@/lib/use-refresh"
import { PortalError, portalJSON, requestId, usePortal } from "@/lib/portal"
import { AccountSaveError, BlockedAddress } from "./actions"
import { GrantReview } from "./grant-review"
import { unresolvedGrants, type Grant } from "./grants"
import { RecordLink, useFailureText, useRetest } from "./outcomes"
import { PAGE_SIZE, type Account, type Directory, type Outcome } from "./contract"
import { buildSlotChangePreview, findExactSlot, targetState, type SlotChangePreview, type TargetState } from "../models/slot-binding"
import { SlotNamePicker, SlotTargetReview } from "../models/slot-review"
import { ReplacementReview } from "../models/replacement-review"
import { loadSlots, NameConflict, saveSlot, type Slot } from "../models/slot-data"
import { SlotError } from "../models/slots"
import type { Directory as Models } from "../models/data"
import { guideOpen, inFirstRun, type Step } from "../setup/data"
import { useStartup } from "../setup/steps"

// Both the full page and an interrupted batch can show provider results.
export const ResultRefresh = React.createContext({ turn: 0, locked: false })

export type Report = { name: string; account?: Account; results?: Outcome[]; error?: unknown; syncError?: unknown }
const stateKeys = ["enabled", "reenabled", "existing", "staged", "disabled", "probe_failed", "activation_conflict", "activation_unknown"] as const
const policyKeys = ["applied", "skipped", "unchanged", "review"] as const

function isEgressBlockedReport(report: Report) {
  if (!report.account || report.error || !report.results?.length) return false
  const allProbesFailed = report.results.every(r =>
    r.deployments.length > 0 && r.deployments.every(d => d.status === "probe_failed"))
  if (!allProbesFailed) return false
  const probeMarkedBlocked = report.results.some(r =>
    r.deployments.some(d => d.error?.type === "egress_address_blocked"))
  return probeMarkedBlocked || report.syncError instanceof BlockedAddress
}

// The automatic refresh after a save repeats the provider call that the test
// just made. Its failure does not explain a failed test, whose own result and
// request ID already say what happened.
function testFailed(report: Report) {
  return !!report.results?.some(r => r.deployments.some(d => d.status === "probe_failed"))
}

// The gateway returns one row per selected model. A failed test counts
// the entire model once, even when a sibling protocol passed.
function PublishSummary({ rows }: { rows: Outcome[] }) {
  const { t } = useI18n()
  let models = 0, routes = 0, failed = 0
  for (const { deployments } of rows) {
    if (!deployments.length || deployments.some(d =>
      d.status === "activation_unknown" || !stateKeys.some(key => key === d.status))) {
      return <p role="status" className="text-sm text-warning">{t("vendors.incompleteSummary")}</p>
    }
    if (deployments.some(d => d.status === "probe_failed")) {
      failed++
      continue
    }
    const count = deployments.filter(d => d.status === "enabled" || d.status === "reenabled").length
    if (count) { models++; routes += count }
  }
  return <p role="status" className="text-sm tabular-nums">{t("vendors.publishSummary", models, routes, failed)}</p>
}

// Why the last confirmation saved nothing. "changed" is a name that someone else
// changed first, "unread" the error that kept its current target from loading.
type Problem = { error: Error } | { changed: string; unread?: unknown }
type PickerState = {
  model: string
  slots: Slot[]
  subscriptionModels?: string[]
  loading: boolean
  loadError: boolean
  target?: TargetState
  preview?: SlotChangePreview
  problem?: Problem
}

const unread = (problem?: Problem) => !!problem && "changed" in problem && !!problem.unread

/** Takes the focus, so that the next confirmation follows the message. */
function BindProblem({ problem, busy, reload }: { problem: Problem; busy: boolean; reload: () => void }) {
  const { t } = useI18n()
  const box = React.useRef<HTMLDivElement>(null)
  React.useEffect(() => box.current?.focus(), [problem])
  if ("error" in problem) return <div ref={box} tabIndex={-1} className="outline-none"><SlotError error={problem.error} /></div>
  const id = requestId(problem.unread)
  return <div ref={box} tabIndex={-1} role="alert" className="space-y-2 text-warning outline-none">
    <p>{t(unread(problem) ? "vendors.slotChangedUnread" : "vendors.slotChanged", problem.changed)}</p>
    {id && <p className="font-mono text-muted-foreground">{t("shell.request_id", id)}</p>}
    {unread(problem) && <Button type="button" size="xs" variant="outline" disabled={busy} onClick={reload}>{t("shell.retry")}</Button>}
  </div>
}

type NextActions = (grants: Grant[], rows: Outcome[], ready: boolean) => React.ReactNode

function ResultRows({ rows, directory, account, actions }: { rows: Outcome[]; directory: Directory; account?: Account; actions?: (grants: Grant[]) => React.ReactNode }) {
  const { t } = useI18n()
  const failureText = useFailureText()
  const [page, setPage] = React.useState(0)
  const [grants, setGrants] = React.useState(() => unresolvedGrants(account, rows))
  const [boundSlots, setBoundSlots] = React.useState<Record<string, string>>({})
  const [bindingSlot, setBindingSlot] = React.useState<string>()
  const [picker, setPicker] = React.useState<PickerState>()
  const { turn, locked } = React.useContext(ResultRefresh)
  useRefresh(turn, () => {
    if (bindingSlot || !picker) return
    if (!picker.preview) void openPicker(picker.model)
    else if (!findExactSlot(picker.slots, picker.preview.name)?.review_supported) {
      // A live replacement reads its own review, including any rollback.
      void bind((state, preview) => reviewCurrent(state, preview, true))
    }
  })

  async function openPicker(publicModel: string) {
    if (bindingSlot) return
    const opened: PickerState = { model: publicModel, slots: [], loading: true, loadError: false }
    setPicker(opened)
    // A late answer must not replace a picker that was opened or closed since.
    const answer = (next: PickerState) => setPicker(now => now === opened ? next : now)
    // The directory of this page is from before the model was added.
    const target = portalJSON<Pick<Models, "model_summaries">>("/admin/api/channels", { validate: v => !!v?.model_summaries })
      .then(d => targetState(d.model_summaries[publicModel]), () => ({}))
    try {
      const current = await loadSlots()
      const known = await target
      answer({ model: publicModel, slots: current.slots, subscriptionModels: current.subscription_models, loading: false, loadError: false, target: known })
    } catch {
      answer({ model: publicModel, slots: [], loading: false, loadError: true })
    }
  }

  function selectSlotName(slotName: string) {
    if (!picker) return
    const existing = findExactSlot(picker.slots, slotName)
    const preview = buildSlotChangePreview({
      name: slotName,
      existing,
      nextPrimary: picker.model,
      subscriptionModels: picker.subscriptionModels,
      ...picker.target,
    })
    if (existing?.review_supported && existing.primary_model === picker.model) return bound(preview)
    setPicker({ ...picker, preview, problem: undefined })
  }

  function bound(preview: SlotChangePreview) {
    setBoundSlots(prev => ({ ...prev, [preview.name]: preview.nextPrimary }))
    setPicker(undefined)
  }

  // Someone else changed the name first. Show where it leads now and ask again.
  async function reviewCurrent(state: PickerState, preview: SlotChangePreview, refreshing = false) {
    // A conflicting review must retire the old token and every acknowledgement,
    // even when a permission change left the fixed name at the same revision.
    const reviewed = findExactSlot(state.slots, preview.name)?.review_supported
    if (reviewed) setPicker({ ...state, loading: true, problem: undefined })
    try {
      const { slots, subscription_models: subscriptionModels } = await loadSlots()
      const existing = findExactSlot(slots, preview.name)
      if (existing?.primary_model === preview.nextPrimary) return bound(preview)
      const problem = refreshing && (existing?.revision ?? 0) === preview.revision ? undefined : { changed: preview.name }
      setPicker({ ...state, slots, subscriptionModels, problem, preview: reviewed && !existing?.review_supported
        ? undefined : buildSlotChangePreview({ ...preview, existing, subscriptionModels }) })
    } catch (error) {
      setPicker({ ...state, problem: { changed: preview.name, unread: error } })
    }
  }

  async function bind(attempt: (state: PickerState, preview: SlotChangePreview) => Promise<void>) {
    const preview = picker?.preview
    if (!preview || bindingSlot) return
    setBindingSlot(`${preview.name}:${preview.nextPrimary}`)
    await attempt(picker, preview)
    setBindingSlot(undefined)
  }

  async function confirmBind(state: PickerState, preview: SlotChangePreview) {
    try {
      await saveSlot(preview.name, preview.revision, preview.nextPrimary, preview.preservedFallbacks)
      bound(preview)
    } catch (error) {
      if (error instanceof NameConflict) return setPicker({ ...state, preview: undefined, problem: { error } })
      if (error instanceof PortalError && error.status === 409) return reviewCurrent(state, preview)
      setPicker({ ...state, problem: { error: error instanceof Error ? error : new PortalError(0, "") } })
    }
  }

  return <>
    <GrantReview items={grants} change={setGrants} first={!!actions} />
    <ul className="divide-y">
      {rows.slice(page * PAGE_SIZE, (page + 1) * PAGE_SIZE).map(row => {
        const grant = grants.find(item => item.model === row.public_model)
        const settled = grant?.status === "applied" || grant?.status === "unchanged"
        const reviewingHere = actions && grant && !settled && row.groups_status === "review"
        const policy = policyKeys.find(k => k === (settled ? grant.status : row.groups_status))
        const isPickingHere = picker?.model === row.public_model
        const original = isPickingHere && picker.preview ? findExactSlot(picker.slots, picker.preview.name) : undefined
        const boundForRow = Object.entries(boundSlots).filter(([, m]) => m === row.public_model).map(([name]) => name)
        return <li key={row.upstream_model} className="space-y-2 py-3">
          <p className="font-mono font-semibold">{row.public_model}</p>
          {!row.deployments.length && <p className="text-destructive">{t("vendors.noResult")}</p>}
          {row.deployments.map((probe, index) => {
            const verdict = stateKeys.find(k => k === probe.status) || "unknown"
            return <div key={index} className="flex flex-wrap items-center gap-x-2 gap-y-1">
              {directory.protocols.find(p => p.id === probe.protocol)?.name || t("vendors.unknown")}
              <span className={verdict === "probe_failed" || verdict.startsWith("activation_") ? "text-destructive" :
                ["enabled", "reenabled", "existing"].includes(verdict) ? "text-success" : "text-muted-foreground"}>
                {t(`vendors.${verdict}`)}
              </span>
              {verdict === "probe_failed" && <>
                <span className="font-semibold text-destructive">{failureText(probe)}</span>
                <span className="text-muted-foreground">{t("vendors.savedDisabled")}</span>
                <RecordLink probe={probe} />
              </>}
              {probe.request_id && <a className="inline-flex min-h-6 items-center gap-1 font-mono text-xs text-primary underline"
                href={"/traces?id=" + encodeURIComponent(probe.request_id)}>{probe.request_id}<ArrowUpRightIcon className="size-3" /></a>}
            </div>
          })}
          <div className="flex flex-wrap items-center gap-x-2 text-xs">
            {!settled && row.groups_status === "failed" ? <span className="text-destructive">{t("vendors.grantFailure")} {row.groupRequestId}</span> :
              !reviewingHere && <span className="text-muted-foreground">{policy ? t(`vendors.${policy}`) : t("vendors.unknown")} {(settled ? grant.policy?.groups : row.groups)?.map(name => name === "selfhost" ? t("people.defaultGroup") : name).join(", ")}</span>}
            <a className="inline-flex min-h-6 items-center text-primary underline" href={"/models?model=" + encodeURIComponent(row.public_model) + "&groups=1"}>
              {t("vendors.access")}
            </a>
          </div>
          {row.deployments.some(d => ["enabled", "reenabled", "existing"].includes(d.status)) && (
            <div className="space-y-2 pt-0.5 text-xs" data-testid={`vendor-result-slots-${row.public_model}`}>
              {!original?.review_supported && <div className="flex flex-wrap items-center gap-1.5">
                <span className="text-muted-foreground">{t("vendors.bindSlotLabel")}</span>
                <Button
                  type="button"
                  size="xs"
                  variant="outline"
                  disabled={Boolean(bindingSlot)}
                  data-testid={`vendor-bind-slot-open-${row.public_model}`}
                  onClick={() => void openPicker(row.public_model)}
                >
                  {t("vendors.slotBindAction")}
                </Button>
                {boundForRow.map(name => (
                  <span key={name} className="font-mono text-success">
                    {t("vendors.boundSlot", name, row.public_model)}
                  </span>
                ))}
              </div>}
              {isPickingHere && picker.problem && (
                <BindProblem problem={picker.problem} busy={Boolean(bindingSlot)}
                  reload={() => void bind(reviewCurrent)} />
              )}
              {isPickingHere && !picker.preview && (
                <SlotNamePicker
                  slots={picker.slots}
                  targetModel={row.public_model}
                  loading={picker.loading}
                  error={picker.loadError}
                  onSelect={selectSlotName}
                  onCancel={() => setPicker(undefined)}
                />
              )}
              {isPickingHere && picker.preview && !unread(picker.problem) && (
                picker.loading ? <PortalLoading /> : original?.review_supported ? <ReplacementReview secondary turn={turn} locked={locked}
                  subscriptionModels={picker.subscriptionModels} original={original} preview={picker.preview} busy={Boolean(bindingSlot)}
                  setBusy={busy => setBindingSlot(busy ? original.name : undefined)}
                  saved={receipt => setBoundSlots(prev => ({ ...prev, [receipt.name]: receipt.primary_model }))}
                  close={() => setPicker(undefined)}
                  reload={rollback => rollback ? void openPicker(row.public_model) : void bind(reviewCurrent)}
                /> : <SlotTargetReview
                  preview={picker.preview}
                  busy={Boolean(bindingSlot) || locked}
                  onConfirm={() => void bind(confirmBind)}
                  onCancel={() => setPicker(undefined)}
                />
              )}
            </div>
          )}
        </li>
      })}
    </ul>
    <Pager page={page} onPage={setPage} total={rows.length} size={PAGE_SIZE} />
    {actions?.(grants)}
  </>
}

export function SaveFailure({ error }: { error: AccountSaveError }) {
  const { t } = useI18n()
  return <div role="alert" className="space-y-1 wrap-anywhere">
    <p className="text-destructive">{t(error.messageKey)}</p>
    {error.requestId && <p className="font-mono text-xs text-muted-foreground">{t("shell.request_id", error.requestId)}</p>}
  </div>
}

function Tested({ report, directory, actions, onRetested }: {
  report: Report; directory: Directory; actions?: NextActions; onRetested?: () => void
}) {
  const { t } = useI18n()
  // A custom address that Tollarch blocks fails the same way until the rule changes.
  const blocked = isEgressBlockedReport(report)
  const { account, rows, busy, error, run } = useRetest(
    { account: report.error ? undefined : report.account, rows: report.results! }, report.account?.default_groups ?? [], onRetested)
  const ready = !busy && !error && !testFailed({ ...report, results: rows })
  return <>
    {!report.error && !blocked && <PublishSummary rows={rows} />}
    {/* New results start their own page and access review. */}
    <ResultRows key={account?.revision} rows={rows} directory={directory} account={account ?? report.account}
      actions={actions && (grants => actions(grants, rows, ready))} />
    {error instanceof AccountSaveError && !error.rejected ? <SaveFailure error={error} /> : !!error && <PortalErrorView error={error} />}
    {run && <Button type="button" variant="outline" disabled={busy} data-testid="vendor-retest" onClick={run}>{t(busy ? "vendors.testing" : "vendors.retest")}</Button>}
  </>
}

type ResultsProps = { fullPage?: boolean; reports: Report[]; directory: Directory; added?: boolean; done: () => void; invite?: boolean }

export type AuthInfo = { password?: boolean }
export const validAuthInfo = (value: AuthInfo) =>
  !!value && typeof value === "object" && (value.password === undefined || typeof value.password === "boolean")

/** The People page only opens an invitation panel for local accounts with a non-admin group. */
export function canInviteMembers(auth: AuthInfo | undefined, groups: Pick<Directory["groups"][number], "admin">[]) {
  return auth?.password === true && groups.some(group => !group.admin)
}

export function useInviteAvailable(directory: Directory | undefined, enabled = true) {
  const auth = usePortal<AuthInfo>(enabled && directory ? "/auth/info" : null, 0, validAuthInfo)
  return canInviteMembers(auth.data, directory?.groups ?? [])
}

export function Results({ fullPage, reports, directory, added, done, invite }: ResultsProps) {
  const { t } = useI18n()
  const held = useHeldDraft()
  // In the first run, a new provider leads on to the next open step.
  const guided = !!added && inFirstRun()
  const startup = useStartup(guided)
  const next = guided && !startup.loading && startup.request && guideOpen(startup.request) ? startup.steps.find(step => step.state !== "done") : undefined
  // Keep the action alongside the live grant decisions. A successful probe alone
  // does not mean the selected groups received access.
  const only = reports.length === 1 ? reports[0] : undefined
  const handoff = invite && next?.label === "setup.useClient" && next.state === "todo" &&
    !!only?.account && !only.error && !!only.results?.length
  const actions: NextActions = (grants, rows, ready) => {
    const reviewing = grants.some(g => g.status === "ready" || g.status === "pending")
    const shared = grants.some(g => g.status === "applied" || g.status === "unchanged") ||
      rows.some(row => row.groups_status === "applied" && !!row.groups?.length &&
        row.deployments.some(d => d.status === "enabled" || d.status === "reenabled" || d.status === "existing"))
    return <ResultActions next={next} done={done} invite={invite} reviewing={reviewing}
      share={ready && !reviewing && shared} />
  }
  return <div className={fullPage ? "space-y-4 py-4 wrap-anywhere" : "space-y-4 overflow-y-auto px-4 pb-5 wrap-anywhere"} data-testid="vendor-results">
    {held.error && <PortalErrorView error={held.error} retry={held.retry} />}
    {reports.map((report, i) => {
      const savedBlockedEgress = isEgressBlockedReport(report)
      const syncBlocked = report.syncError instanceof BlockedAddress
      const failedTest = testFailed(report)
      return <section key={i} className="space-y-2">
        <Heading level={3}>{report.name}</Heading>
        {savedBlockedEgress ? (
          <p role="status" className="rounded-lg border border-warning/40 bg-warning/10 p-3 text-sm text-warning">
            {t("vendors.savedBlockedEgress")}
          </p>
        ) : (
          <>
            {report.account && <p className="text-success">{t("vendors.saved")}</p>}
            {report.account && report.error instanceof AccountSaveError && !report.error.status ?
              <p role="alert">{t("vendors.interrupted")}</p> :
              !report.account && !report.results && report.error instanceof AccountSaveError ? <SaveFailure error={report.error} /> :
              !!report.error && <><p>{t("vendors.failed")}</p><PortalErrorView error={report.error} /></>}
            {syncBlocked ? (
              <p className="text-warning">{t("vendors.egress")}</p>
            ) : (
              !!report.syncError && !failedTest && <><p>{t("vendors.syncError")}</p><PortalErrorView error={report.syncError} /></>
            )}
          </>
        )}
        {!!report.results?.length && <Tested report={report} directory={directory}
          actions={handoff ? actions : undefined} onRetested={guided ? startup.refresh : undefined} />}
      </section>
    })}
    {!handoff && <ResultActions next={next} done={done} invite={invite} reviewing={false} share={false} />}
  </div>
}

function ResultActions({ next, done, invite, reviewing, share }: Pick<ResultsProps, "done" | "invite"> & {
  next?: Step; reviewing: boolean; share: boolean
}) {
  const { t } = useI18n()
  const button = React.useRef<HTMLButtonElement>(null)
  const step = next?.label
  const invitation = React.useRef<HTMLAnchorElement>(null)
  React.useEffect(() => {
    if (step && !reviewing) (share ? invitation.current : button.current)?.focus()
  }, [step, reviewing, share])
  function proceed() {
    done()
    if (!next) return
    window.history.pushState(null, "", next.href)
    window.dispatchEvent(new PopStateEvent("popstate"))
  }
  const inviteLink = invite && <Button asChild variant={share ? "default" : "outline"} className="h-auto min-h-9 max-md:min-h-11 whitespace-normal">
    <a ref={invitation} href="/people?panel=invite" data-testid="vendor-invite">{t("vendors.inviteMember")}</a>
  </Button>
  return <div className="flex flex-wrap items-center gap-2">
    {share && inviteLink}
    <Button ref={button} type="button" variant={share || reviewing ? "outline" : "default"}
      onClick={proceed} className="h-auto min-h-9 max-md:min-h-11 whitespace-normal">
      {share || reviewing ? t("nav.member-connect") : next ? t("setup.next", t(next.label)) : t("vendors.done")}
    </Button>
    {!share && !reviewing && inviteLink}
  </div>
}
