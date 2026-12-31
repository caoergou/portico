import * as React from "react"
import { useOpener } from "./limit-shared"
import { useDraft } from "./use-draft"
import { ChevronDown, Plus } from "lucide-react"

import { BillingGroupField, type BillingGroupWork } from "@/components/billing-group-field"
export { ServiceKeyCopyButton } from "@/components/service-key-result"
import { ServiceKeyResult } from "@/components/service-key-result"
import { copyText } from "@/components/copy-id"
import { Heading } from "@/components/heading"
import { GroupTagPicker, type GroupTagOption } from "@/components/group-tag-picker"
import { IPPlace } from "@/components/ip-place"
import { KeyLimits } from "@/components/key-limits"
import { focusWriteError, PortalEmpty, PortalErrorView, PortalLoading } from "@/components/portal"
import { neighbors, PanelFooter, SidePanel, usePanelRows, type Panel } from "@/components/side-panel"
import { StatusDot } from "@/components/status-dot"
import { UserPicker } from "@/components/user-picker"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { Time, useNow } from "@/components/time"
import { usePageLeave } from "@/lib/use-page-leave"
import { useI18n } from "@/i18n"
import { clientPart } from "@/lib/client-name"
import { useTime } from "@/lib/time-zone"
import { PortalError, portalJSON, useLastGood, usePortal } from "@/lib/portal"
import { useRefresh } from "@/lib/use-refresh"
import { cn } from "@/lib/utils"
import { capabilityLabel } from "../overview/overview-data"
import { Action } from "./actions"
import { ServiceApprovals } from "./service-approvals"
import { ServiceReviewInfo, ServiceSummary } from "./service-review"
import {
  grantPath, validBudgetPool, validServices,
  type BudgetPool, type Grant, type Group, type Key, type Person, type Service, type ServiceDirectory,
} from "./data"
import {
  activeServiceOwners, assignableMemberGroups, assignableServiceGroups,
  buildServiceCreatePayload, buildServiceKeyIssuePayload, buildServiceUpdatePayload,
  canToggleMemberGroup, deriveGroupId, formatPeopleGroupLabel, isMemberInGroup, nextGroupMembers, resolveServiceWriteOwner,
  validGroupMembersResult, validIssuedServiceKey, validServiceAccount,
  type GroupMembersResult, type IssuedServiceKey,
} from "./service-writes"

/** One permission given to one person. `listed` names the person, where several are listed. */
export function GrantRow({ grant: g, name, listed, peopleNames, reload }: { grant: Grant; name: string; listed?: boolean; peopleNames?: Map<string, string>; reload: () => void }) {
  const { t } = useI18n()
  const time = useTime()
  return <div className="flex flex-wrap items-center justify-between gap-2 py-3">
    <div className="min-w-0 wrap-anywhere">{listed && name + " · "}{capabilityLabel(g.capability)}
      <p className="text-xs text-muted-foreground">{t("people.granted", peopleNames?.get(g.by) || g.by, time.full(g.at))}</p>
    </div>
    <Action path={grantPath(g)} method="DELETE" label={t("people.remove")} destructive reload={reload} done={reload}
      prompt={t("people.removeNote", capabilityLabel(g.capability), name)} validate={(r: { revoked: boolean }) => r?.revoked === true} />
  </div>
}

export function Grants({ grants, reload, peopleNames }: { grants: Grant[]; reload: () => void; peopleNames?: Map<string, string> }) {
  const { t } = useI18n()
  if (!grants.length) return null
  return <section className="divide-y wrap-anywhere">
    <Heading level={3} className="py-3">{t("people.grants")}</Heading>
    {grants.map((g) => <GrantRow key={grantPath(g)} grant={g} name={g.name || peopleNames?.get(g.user) || g.user} listed peopleNames={peopleNames} reload={reload} />)}
  </section>
}

function linkedBudgetKey() {
  return typeof window === "undefined" ? null : new URLSearchParams(window.location.search).get("budget_key")
}

export function Keys({ keys, path, reload, now, revision, selected = linkedBudgetKey() }: {
  keys: Key[]; path: string; reload: () => void; now: number; revision?: number; selected?: string | null
}) {
  const { t } = useI18n()
  const active = React.useRef<HTMLDivElement>(null)
  React.useEffect(() => {
    if (!active.current) return
    active.current.scrollIntoView({ block: "center" })
    active.current.focus({ preventScroll: true })
  }, [selected])
  if (!keys.length) return <p className="text-xs text-muted-foreground">{t("people.noKeys")}</p>
  return keys.map((k) => <div key={k.id} {...(k.id === selected && { ref: active, tabIndex: -1, "aria-current": true })}
    className={cn("flex flex-wrap items-center justify-between gap-2 py-2", k.id === selected && "-mx-2 rounded-lg bg-primary/10 px-2")}>
    <div className="min-w-0 flex-1 wrap-anywhere">{k.service_account && t("people.service") + " · "}{k.name} · <code className="font-mono text-xs">{k.prefix}</code>
      <p className="text-xs text-muted-foreground">{[clientPart(k.last_client, t), k.last_used_ip && <span className="font-mono">{k.last_used_ip}</span>, k.last_used_at && <Time form="relative" value={k.last_used_at} />]
        .filter(Boolean).map((part, i) => <React.Fragment key={i}>{i > 0 && " · "}{part}</React.Fragment>)}<IPPlace value={k.last_used_ip_location} className="block" /></p>
      {k.service_account === false && <div className="mt-1 text-xs"><KeyLimits item={k} now={now} /></div>}
    </div>
    <Action path={path + "/" + encodeURIComponent(k.id) + (revision === undefined ? "/revoke" : "")}
      method={revision === undefined ? "POST" : "DELETE"} body={{ revision }} label={t("people.revoke")} destructive
      prompt={t("people.revokeKey", k.name + " · " + k.prefix)} reload={reload} done={reload}
      validate={(r: { revision: number; revoked: boolean; id: string }) =>
        revision === undefined ? r?.revoked === true && r.id === k.id : Number.isSafeInteger(r?.revision) && r.revision > revision} />
  </div>)
}

const noGroups: Group[] = []

type ServicesProps = {
  people?: Person[]
  /** Undefined while the groups could not be read. */
  groups?: Group[]
  selfUser?: string
  peopleNames?: Map<string, string>
  groupNames?: Map<string, string>
  servicePanel?: Panel
  createPanel?: Panel
  onCloseCreateQuietly?: () => void
  returnCreateFocus?: () => HTMLElement | null | undefined
  onCreateDirtyChange?: (dirty: boolean) => void
  discardRequest?: (() => void) | null
  onDismissDiscard?: () => void
  /** Counts up when the page is refreshed. */
  refresh?: number
  /** The account that a link asks for. */
  linked?: string
}

export function Services({
  people,
  groups: knownGroups,
  selfUser,
  peopleNames,
  groupNames,
  servicePanel,
  createPanel,
  onCloseCreateQuietly,
  returnCreateFocus,
  onCreateDirtyChange,
  discardRequest,
  onDismissDiscard,
  linked,
  refresh,
}: ServicesProps) {
  const { t } = useI18n()
  const groups = knownGroups ?? noGroups
  const path = "/admin/api/service-accounts"
  const read = usePortal<ServiceDirectory>(path, 0, validServices)
  const { loading, error, reload } = read
  const data = useLastGood(read)
  useRefresh(refresh, reload)

  // Once per link: a list that is read again after a change stays where it is.
  const linkedKey = linkedBudgetKey()
  const target = JSON.stringify([linked, linkedKey])
  const [selection, setSelection] = React.useState({ target, id: linked })
  const now = useNow()
  const linkedRow = React.useRef<HTMLElement>(null)
  const reached = React.useRef<string>(undefined)
  React.useEffect(() => {
    if (!linked) {
      reached.current = undefined
      return
    }
    if (!linkedRow.current || reached.current === target) return
    reached.current = target
    // Only an active key of this account takes precedence over the account itself.
    if (linkedKey && data?.service_accounts.find(s => s.id === linked)?.keys.some(k => k.id === linkedKey)) return
    linkedRow.current.scrollIntoView({ block: "start" })
    linkedRow.current.focus({ preventScroll: true })
  }, [data, linked, linkedKey, target])

  const [creating, setCreating] = React.useState(false)
  const createdId = React.useRef("")
  React.useEffect(() => {
    if (!createdId.current || createPanel?.id || !servicePanel) return
    const id = createdId.current
    createdId.current = ""
    servicePanel.select(id)
  }, [createPanel, servicePanel])
  const createFormId = React.useId()
  const standaloneCreateTrigger = React.useRef<HTMLButtonElement>(null)
  const [standaloneDiscardGo, setStandaloneDiscardGo] = React.useState<(() => void) | null>(null)
  const [newName, setNewName] = React.useState("")
  const [newGroups, setNewGroups] = React.useState<string[]>([])
  const [createBusy, setCreateBusy] = React.useState(false)
  const [createErr, setCreateErr] = React.useState<unknown>()
  const isCreateOpen = createPanel ? createPanel.id !== "" : creating
  const draft = useDraft(isCreateOpen)
  const createDirty = newName.trim().length > 0 || newGroups.length > 0
  React.useLayoutEffect(() => {
    onCreateDirtyChange?.(isCreateOpen && createDirty)
  }, [isCreateOpen, createDirty, onCreateDirtyChange])

  const [busyId, setBusyId] = React.useState<string | null>(null)
  const [handover, setHandover] = React.useState<{ id: string; revision: number; user: string } | null>(null)
  const [savedId, setSavedId] = React.useState<string | null>(null)
  const [savedOwner, setSavedOwner] = React.useState<{ id: string; owner: string } | null>(null)
  const [rowErr, setRowErr] = React.useState<{ id: string; error: unknown } | null>(null)
  const [disabling, setDisabling] = React.useState<Service | null>(null)
  const [disableErr, setDisableErr] = React.useState<unknown>()
  const disableTrigger = React.useRef<HTMLButtonElement | null>(null)
  const [editingGroupsId, setEditingGroupsId] = React.useState<string | null>(null)
  const [draftGroups, setDraftGroups] = React.useState<string[]>([])

  const [issuingId, setIssuingId] = React.useState<string | null>(null)
  const [keyName, setKeyName] = React.useState("")
  const [issueBusy, setIssueBusy] = React.useState(false)
  const [issueErr, setIssueErr] = React.useState<unknown>()
  const [issuedKey, setIssuedKey] = React.useState<{ id: string; key: string; copiedAt: number; confirming?: boolean } | null>(null)
  const issuingService = issuingId ? data?.service_accounts.find((s) => s.id === issuingId) : undefined
  const editedName = issuingService && !issuedKey && keyName !== issuingService.name + "-key"
  const guardKey = issueBusy || (issuedKey && !issuedKey.copiedAt) || editedName
  usePageLeave("people", guardKey ? (go) => {
    if (window.confirm(t(issueBusy ? "keys.leave_pending" : editedName ? "people.leaveTitle" : "keys.discard"))) {
      closeIssueDialog(true)
      go()
    }
  } : undefined, "dialog")
  const issueTrigger = React.useRef<HTMLButtonElement | null>(null)
  const issueSessionRef = React.useRef(0)

  const currentService = data?.service_accounts.find(s => s.id === linked)
  const ids = data?.service_accounts.map(s => s.id) ?? []
  const dirtyGroups = editingGroupsId && currentService && JSON.stringify(currentService.groups) !== JSON.stringify(draftGroups)
  const handoverAccount = data?.service_accounts.find(s => s.id === handover?.id && s.revision === handover.revision)
  const newOwner = handoverAccount && handover
    && (handover.user !== handoverAccount.owner || handoverAccount.needs_owner || handoverAccount.needs_delegation)
    ? handover.user : ""
  const [billing, setBilling] = React.useState<BillingGroupWork>()
  // A new key gives the billing group field a new start, without its unsaved choice.
  const [billingStart, setBillingStart] = React.useState(0)
  const dirty = !!(dirtyGroups || newOwner || billing?.dirty)
  const anyBusy = !!busyId || !!billing?.busy
  const editing = useDraft(!!editingGroupsId || !!handover)
  function discardEdits() {
    if ((anyBusy || dirty) && !window.confirm(t(anyBusy ? "people.leaveSaving" : "people.leaveTitle"))) return false
    setEditingGroupsId(null)
    setHandover(null)
    if (billing?.dirty || billing?.busy) {
      // At once: the field reports that its choice is gone only after Back can have asked again.
      setBilling(undefined)
      setBillingStart((n) => n + 1)
    }
    return true
  }
  usePageLeave("people", (anyBusy || dirty) && !issuingId ? go => { if (discardEdits()) go() } : undefined, "dialog")
  const panel = {
    id: currentService?.id ?? "",
    select: (next: string) => {
      if (!anyBusy && discardEdits()) servicePanel?.select(next)
    },
  }
  const { row, find } = usePanelRows(ids, panel)
  if (selection.target !== target) {
    if (servicePanel) {
      setHandover(null)
      setEditingGroupsId(null)
      setDisabling(null)
      setIssuingId(null)
      setIssuedKey(null)
    }
    setSelection({ target, id: linked })
  }

  React.useEffect(() => {
    function clearSecrets() {
      issueSessionRef.current += 1
      setIssueBusy(false)
      setIssuedKey(null)
      setIssuingId(null)
      setKeyName("")
      setIssueErr(undefined)
    }
    window.addEventListener("pagehide", clearSecrets)
    return () => {
      issueSessionRef.current++
      window.removeEventListener("pagehide", clearSecrets)
    }
  }, [])

  const activeOwners = React.useMemo(
    () => activeServiceOwners(people ?? [], selfUser),
    [people, selfUser],
  )
  const activeOwnerIds = React.useMemo(
    () => new Set(activeOwners.map((o) => o.user)),
    [activeOwners],
  )
  const peopleById = React.useMemo(
    () => new Map((people ?? []).map((p) => [p.user, p])),
    [people],
  )
  const serviceGroups = React.useMemo(
    () => assignableServiceGroups(groups),
    [groups],
  )

  if (loading && !data) return <PortalLoading />
  if (!data) return <PortalErrorView error={error} retry={reload} />

  const adminGroup = t("overview.flow.admin_group")
  const defaultGroup = t("people.defaultGroup")
  const formatGroup = (gName: string) => formatPeopleGroupLabel(gName, adminGroup, defaultGroup, groupNames)
  const serviceGroupOptions: GroupTagOption[] = serviceGroups.map((g) => ({
    id: g.name,
    label: formatGroup(g.name),
    meta: t(g.members.length === 1 ? "people.one" : "people.count", g.members.length),
  }))
  const selfDisplay = selfUser ? (peopleNames?.get(selfUser) || selfUser) : ""
  const createPayload = buildServiceCreatePayload({ name: newName, owner: selfUser, groups: newGroups })
  const resetCreateForm = () => {
    setStandaloneDiscardGo(null)
    setCreateBusy(false)
    setNewName("")
    setNewGroups([])
    setCreateErr(undefined)
    onCreateDirtyChange?.(false)
  }
  const resolvedCreatePanel: Panel = createPanel ?? {
    id: creating ? "new-service" : "",
    select: (next) => {
      if (next) {
        setCreating(true)
        setCreateErr(undefined)
      } else if (createDirty) {
        setStandaloneDiscardGo(() => () => setCreating(false))
      } else {
        resetCreateForm()
        setCreating(false)
      }
    },
  }
  const activeDiscardGo = discardRequest ?? standaloneDiscardGo
  const dismissDiscard = () => {
    setStandaloneDiscardGo(null)
    onDismissDiscard?.()
  }

  async function handleCreate(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (createBusy || !createPayload) return
    const current = draft()
    setCreateBusy(true)
    setCreateErr(undefined)
    try {
      const created = await portalJSON<Service>(path, {
        method: "POST",
        body: createPayload,
        validate: validServiceAccount,
      })
      if (!current()) { reload(); return }
      resetCreateForm()
      if (onCloseCreateQuietly) onCloseCreateQuietly()
      else setCreating(false)
      if (servicePanel) createdId.current = created.id
      else setSelection({ target, id: created.id })
      setSavedId(created.id)
      setSavedOwner(null)
      reload()
    } catch (err) {
      if (current()) {
        setCreateErr(err)
        setCreateBusy(false)
      }
    }
  }

  async function handleOwnerChange(s: Service, nextOwner: string) {
    if (!nextOwner || (nextOwner === s.owner && !s.needs_owner && !s.needs_delegation) || busyId === s.id) return
    if (!activeOwnerIds.has(nextOwner)) return
    const current = editing()
    setBusyId(s.id)
    setSavedId(null)
    setSavedOwner(null)
    setRowErr(null)
    try {
      await portalJSON<Service>(`${path}/${encodeURIComponent(s.id)}/transfer`, {
        method: "POST",
        body: { owner: nextOwner, revision: s.revision },
        validate: (r) => validServiceAccount(r) && r.id === s.id && r.owner === nextOwner && r.revision > s.revision,
      })
      if (!current()) { reload(); return }
      setHandover(null)
      setSavedId(s.id)
      reload()
    } catch (err) {
      if (current()) setRowErr({ id: s.id, error: err })
    } finally {
      setBusyId(null)
    }
  }

  async function handleSaveGroups(s: Service, nextGroups: string[]) {
    if (busyId === s.id || s.needs_delegation) return
    const owner = resolveServiceWriteOwner(s.owner, activeOwnerIds, selfUser)
    const payload = buildServiceUpdatePayload(s, { owner, groups: nextGroups })
    if (!payload) return
    const reassigned = owner !== "" && owner !== s.owner
    const current = editing()
    setBusyId(s.id)
    setSavedId(null)
    setSavedOwner(null)
    setRowErr(null)
    try {
      await portalJSON<Service>(`${path}/${encodeURIComponent(s.id)}`, {
        method: "PUT",
        body: payload,
        validate: (r) => validServiceAccount(r) && r.revision > s.revision,
      })
      if (!current()) { reload(); return }
      setEditingGroupsId(null)
      setSavedId(s.id)
      setSavedOwner(reassigned ? { id: s.id, owner: peopleNames?.get(owner) || owner } : null)
      reload()
    } catch (err) {
      if (current()) setRowErr({ id: s.id, error: err })
    } finally {
      setBusyId(null)
    }
  }

  async function handleToggleDisabled(s: Service, fromDialog = false): Promise<boolean> {
    if (busyId === s.id) return false
    const action = s.disabled ? "enable" : "disable"
    setBusyId(s.id)
    setSavedId(null)
    setSavedOwner(null)
    setRowErr(null)
    if (fromDialog) setDisableErr(undefined)
    try {
      await portalJSON<Service>(`${path}/${encodeURIComponent(s.id)}/${action}`, {
        method: "POST",
        body: { revision: s.revision },
        validate: (r) => validServiceAccount(r) && r.revision > s.revision,
      })
      setSavedId(s.id)
      reload()
      return true
    } catch (err) {
      if (fromDialog) setDisableErr(err)
      else setRowErr({ id: s.id, error: err })
      return false
    } finally {
      setBusyId(null)
    }
  }

  const disableConflict = disableErr instanceof PortalError && disableErr.status === 409

  function closeDisableDialog() {
    if (disabling && busyId === disabling.id) return
    setDisabling(null)
    setDisableErr(undefined)
  }

  async function confirmDisable() {
    if (!disabling || disableConflict) return
    const ok = await handleToggleDisabled(disabling, true)
    if (ok) {
      setDisabling(null)
      setDisableErr(undefined)
    }
  }

  const issueConflict = issueErr instanceof PortalError && issueErr.status === 409

  const reading = loading || read.refreshing
  const issueBlocked = issueBusy || issueConflict || reading

  function closeIssueDialog(confirmed = false) {
    if (!confirmed && (issueBusy || (editedName && !window.confirm(t("people.leaveTitle"))))) return
    if (!confirmed && issuedKey && !issuedKey.copiedAt) {
      setIssuedKey({ ...issuedKey, confirming: true })
      return
    }
    if (issueBusy) setIssueBusy(false)
    if (issuedKey) reload()
    issueSessionRef.current += 1
    setIssuingId(null)
    setKeyName("")
    setIssueErr(undefined)
    setIssuedKey(null)
  }

  async function handleIssueKey(e: React.FormEvent<HTMLFormElement>, s: Service) {
    e.preventDefault()
    if (issueBlocked) return
    const payload = buildServiceKeyIssuePayload(s, keyName)
    if (!payload) return
    const session = ++issueSessionRef.current
    setIssueBusy(true)
    setSavedId(null)
    setIssueErr(undefined)
    try {
      const issued = await portalJSON<IssuedServiceKey>(`${path}/${encodeURIComponent(s.id)}/keys`, {
        method: "POST",
        body: payload,
        validate: (r) => validIssuedServiceKey(r, s.revision),
      })
      if (issueSessionRef.current !== session) { reload(); return }
      const copied = await copyText(issued.key)
      if (issueSessionRef.current !== session) { reload(); return }
      setIssuedKey(() => ({ id: s.id, key: issued.key, copiedAt: copied ? Date.now() : 0 }))
      setKeyName("")
    } catch (err) {
      if (issueSessionRef.current === session) setIssueErr(err)
    } finally {
      if (issueSessionRef.current === session) setIssueBusy(false)
    }
  }

  let selectedDetails: React.ReactNode

  return (
    <section data-state={data.service_accounts.length ? "ready" : "empty"} className="space-y-4 wrap-anywhere">
      {createPanel === undefined && (
        <div className="flex justify-end">
          <Button
            ref={standaloneCreateTrigger}
            type="button"
            variant={isCreateOpen ? "outline" : "default"}
            data-testid="service-account-new-toggle"
            aria-haspopup="dialog"
            aria-expanded={isCreateOpen}
            onClick={() => resolvedCreatePanel.select(isCreateOpen ? "" : "new-service")}
          >
            <Plus />{t("people.serviceNewToggle")}
          </Button>
        </div>
      )}

      {data.requests === null && <div role="status" className="flex flex-wrap items-center gap-2 text-sm text-warning">
        {t("people.serviceQueueUnavailable")}
        <Button type="button" variant="link" onClick={reload}>{t("shell.retry")}</Button>
      </div>}
      {!!data.requests?.length && <ServiceApprovals requests={data.requests} options={serviceGroupOptions}
        names={peopleNames} self={selfUser} reload={reload} />}

      {!data.service_accounts.length ? (
        <PortalEmpty title={t("people.servicesEmpty")} />
      ) : (
        <div className="divide-y">
          {data.service_accounts.map((s) => {
            const conflict = rowErr?.id === s.id && rowErr.error instanceof PortalError && rowErr.error.status === 409
            const isBusy = busyId === s.id || conflict
            const ownerPerson = s.owner ? peopleById.get(s.owner) : undefined
            const ownerDisabled = !!ownerPerson?.disabled
            const assignOwner = s.needs_owner || s.needs_delegation
            const recipient = handoverAccount === s ? newOwner : ""
            const ownerInOptions = s.owner !== "" && activeOwnerIds.has(s.owner)
            const nextOwner = resolveServiceWriteOwner(s.owner, activeOwnerIds, selfUser)
            const willReassignOwner = nextOwner !== "" && nextOwner !== s.owner
            const nextOwnerLabel = nextOwner ? (peopleNames?.get(nextOwner) || nextOwner) : ""

            const expanded = (servicePanel ? panel.id : selection.id) === s.id
            const isLinked = expanded && linked === s.id
            const selectedKey = isLinked && s.keys.some(k => k.id === linkedKey) ? linkedKey : null
            const ownerName = s.owner && (peopleNames?.get(s.owner) || ownerPerson?.name || s.owner)
            const panelId = "sa-details-" + encodeURIComponent(s.id)

            const facts = <>
              <StatusDot tone={s.disabled ? "muted" : "ok"} hollow={s.disabled}
                label={t(s.disabled ? "overview.state.disabled" : "people.active")} />
              <ServiceSummary review={s.review} now={now} />
              {!s.disabled && !s.groups.length && <StatusDot tone="warn" className="text-xs text-warning" label={t("people.serviceNoAccess")} />}
              {!s.disabled && (s.owner_unknown ? (
                <StatusDot tone="warn" className="text-xs text-warning" label={t("people.serviceOwnerUnknown")} />
              ) : !s.owner || (s.needs_owner && !ownerDisabled) ? (
                <StatusDot tone="warn" className="text-xs text-warning" label={t(s.owner ? "people.serviceOwnerReplace" : "people.serviceOwnerUnset")} />
              ) : ownerDisabled ? (
                <StatusDot tone="warn" className="text-xs text-warning" label={t("people.serviceOwnerDisabled")} />
              ) : null)}
            </>
            const saved = !reading && savedId === s.id && (
              <span role="status" data-testid={"sa-saved-" + s.id} className="text-xs font-medium text-muted-foreground">
                {savedOwner?.id === s.id
                  ? t("people.serviceGroupsSavedWithOwner", savedOwner.owner)
                  : t("people.saved")}
              </span>
            )
            const summary = (
              <div className="relative flex items-center justify-between gap-2">
                <div className="flex min-w-0 flex-1 flex-wrap items-center gap-x-3 gap-y-1 text-xs text-muted-foreground">
                  <Heading level={2} className="text-foreground">{s.name}</Heading>
                  {ownerName && (!expanded || servicePanel) && <span>{t("people.owner", ownerName)}</span>}
                  {facts}
                  {!(expanded && servicePanel) && saved}
                </div>
                <Button type="button" size="sm" variant="link" aria-controls={panelId} aria-expanded={expanded}
                  data-testid={"sa-manage-" + s.id} disabled={anyBusy}
                  {...(servicePanel ? row(s.id) : { onClick: () => { if (discardEdits()) setSelection({ target, id: expanded ? undefined : s.id }) } })}
                  className={servicePanel ? "after:absolute after:inset-0" : undefined}>
                  {t(expanded && !servicePanel ? "people.serviceCollapse" : "people.serviceManage")}
                  <span className="sr-only"> {s.name}</span>
                  {!servicePanel && <ChevronDown aria-hidden className={cn("transition-transform", expanded && "rotate-180")} />}
                </Button>
              </div>
            )
            const ownership = (
              <div className={cn("space-y-1 pb-3", servicePanel && "pt-3")}>
                <div className="flex flex-wrap items-center justify-between gap-2">
                  <div className="inline-flex flex-wrap items-center gap-2">
                    <span className="text-xs font-medium text-muted-foreground">{t("people.serviceOwnerLabel")}</span>
                    <UserPicker
                      testId={"sa-owner-" + s.id}
                      ariaLabel={t("people.serviceOwnerLabel")}
                      placeholder={t("people.serviceOwnerUnsetOption")}
                      searchPlaceholder={t("inbox.searchOwner")}
                      emptyText={t("inbox.noOwnerMatch")}
                      fallbackLabel={s.owner && (!ownerInOptions || assignOwner) ? (peopleNames?.get(s.owner) || s.owner) : undefined}
                      value={recipient || (assignOwner ? "" : s.owner)}
                      disabled={isBusy || !!editingGroupsId}
                      options={activeOwners.map((a) => ({
                        value: a.user,
                        label: a.label,
                        searchText: a.searchText,
                      }))}
                      onChange={(user) => setHandover({ id: s.id, revision: s.revision, user })}
                    />
                    {recipient && <div className="flex flex-wrap items-center gap-2">
                      <p className="basis-60 grow text-xs text-muted-foreground">{t("people.serviceTransfer")}</p>
                      <Button type="button" size="sm" data-testid={"sa-transfer-" + s.id}
                        disabled={isBusy || !activeOwnerIds.has(recipient)} onClick={() => handleOwnerChange(s, recipient)}>
                        {t("people.serviceConfirmTransfer")}
                      </Button>
                    </div>}
                  </div>
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    data-testid={"sa-toggle-state-" + s.id}
                    aria-haspopup={s.disabled ? undefined : "dialog"}
                    disabled={isBusy || (s.disabled && dirty)}
                    onClick={(e) => {
                      if (s.disabled) {
                        void handleToggleDisabled(s)
                      } else {
                        disableTrigger.current = e.currentTarget
                        setDisableErr(undefined)
                        setDisabling(s)
                      }
                    }}
                  >
                    {t(s.disabled ? "people.serviceEnable" : "people.serviceDisable")}
                  </Button>
                </div>
                {s.needs_delegation && <p className="text-xs text-warning">{t("people.serviceChooseManager")}</p>}
                {s.disabled && <p className="text-xs text-muted-foreground">{t("people.serviceEnableNote")}</p>}
              </div>
            )
            const groupDetails = (
              <details>
                <summary data-testid={"sa-groups-" + s.id} className="text-sm font-medium">
                  {t("people.serviceGroupsLabel")} · {s.groups.length}
                </summary>
                <div className="space-y-2 pb-2">
                  <p className="text-xs text-muted-foreground">{t("people.servicesHint")}</p>
                  <div className="flex min-w-0 flex-wrap items-center gap-1.5 text-sm">
                    {editingGroupsId === s.id && serviceGroups.length > 0 ? (
                      <div className="flex min-w-64 flex-1 flex-wrap items-start gap-2">
                        <div className="min-w-52 flex-1">
                          <GroupTagPicker
                            options={serviceGroupOptions}
                            value={draftGroups}
                            onChange={setDraftGroups}
                            disabled={isBusy}
                            placeholder={t("people.groupPlaceholder")}
                            addLabel={t("people.groupAdd")}
                            searchPlaceholder={t("people.groupSearch")}
                            emptyText={t("people.groupNoMatch")}
                            removeLabel={(label) => t("people.removeGroup", label)}
                            testId={"sa-groups-picker-" + s.id}
                          />
                        </div>
                        {willReassignOwner && (
                          <p
                            role="status"
                            data-testid={"sa-owner-reassign-notice-" + s.id}
                            className="w-full rounded-md bg-warning-soft px-3 py-2 text-xs text-warning"
                          >
                            {t("people.serviceOwnerReassignNotice", nextOwnerLabel)}
                          </p>
                        )}
                        <Button
                          type="button"
                          size="sm"
                          disabled={isBusy || s.needs_delegation}
                          data-testid={"sa-save-groups-" + s.id}
                          onClick={() => void handleSaveGroups(s, draftGroups)}
                        >
                          {t("people.serviceGroupsSave")}
                        </Button>
                        <Button
                          type="button"
                          variant="ghost"
                          size="sm"
                          disabled={isBusy}
                          onClick={discardEdits}
                        >
                          {t("overview.pending.cancel")}
                        </Button>
                      </div>
                    ) : (
                      <>
                        {s.groups.length > 0 ? (
                          s.groups.map((gName) => (
                            <span
                              key={gName}
                              data-sa-group={gName}
                              className="inline-flex items-center rounded-md border bg-muted/40 px-2 py-0.5 text-xs text-foreground"
                            >
                              {formatGroup(gName)}
                            </span>
                          ))
                        ) : (
                          <span className="text-xs text-muted-foreground">{t(serviceGroups.length === 0 ? "people.serviceNoGroups" : "people.serviceGroupsUnassigned")}</span>
                        )}
                        {serviceGroups.length > 0 && (
                          <Button
                            type="button"
                            variant="outline"
                            size="sm"
                            disabled={isBusy || s.needs_delegation}
                            data-testid={"sa-edit-groups-" + s.id}
                            onClick={() => {
                              setEditingGroupsId(s.id)
                              setDraftGroups(s.groups)
                            }}
                          >
                            {t("people.serviceGroupsEdit")}
                          </Button>
                        )}
                      </>
                    )}
                  </div>
                </div>
              </details>
            )
            const keyDetails = (
              <details open={!!selectedKey || undefined}>
                <summary data-testid={"sa-keys-" + s.id} className="text-sm font-medium">
                  {t("people.keys")} · {s.keys.length}
                </summary>
                <Keys keys={s.keys} now={now} selected={selectedKey}
                  path={path + "/" + encodeURIComponent(s.id) + "/keys"} revision={s.revision} reload={reload} />
                <div className="py-2">
                  <Button
                    type="button"
                    variant="outline"
                    size="sm"
                    data-testid={"sa-issue-toggle-" + s.id}
                    aria-haspopup="dialog"
                    disabled={isBusy || dirty}
                    onClick={(e) => {
                      issueTrigger.current = e.currentTarget
                      issueSessionRef.current += 1
                      setIssuingId(s.id)
                      setKeyName(`${s.name}-key`)
                      setIssuedKey(null)
                      setIssueErr(undefined)
                    }}
                  >
                    <Plus />{t("people.serviceIssueToggle")}
                  </Button>
                </div>
              </details>
            )

            const details = (
                <div id={panelId} hidden={!expanded} className="mt-3 divide-y">
                  {servicePanel && <div className="flex flex-wrap items-center gap-x-3 gap-y-1 pb-3 text-xs text-muted-foreground">
                    {facts}
                    {saved}
                  </div>}
                  {ownership}
                  {rowErr?.id === s.id && <PortalErrorView ref={focusWriteError} error={rowErr.error} message={conflict ? t("people.serviceConflict") : undefined}
                    retry={() => { setRowErr(null); reload() }} />}
                  <ServiceReviewInfo account={s} reload={reload} linked={isLinked && !selectedKey} detailsOnly />
                  {expanded && <div className="space-y-1.5 py-2" data-testid={"sa-billing-group-" + s.id}>
                    <p className="text-sm font-medium">{t("billing.assignLabel")}</p>
                    <BillingGroupField key={`${s.id} ${billingStart}`} callerId={s.id} groups={knownGroups} groupName={formatGroup}
                      accountRevision={s.revision} disabled={isBusy} onWork={setBilling} onSaved={() => { setSavedId(s.id); reload() }} />
                  </div>}
                  {keyDetails}
                  {groupDetails}
                </div>
            )
            if (expanded) selectedDetails = details
            return (
              <article key={s.id} data-service-account={s.id} aria-label={s.name}
                {...(isLinked && !servicePanel && { ref: linkedRow, tabIndex: -1 })}
                aria-current={expanded || undefined}
                className={cn("scroll-mt-48 py-3 md:scroll-mt-24", expanded && "-mx-3 rounded-lg bg-muted/40 px-3")}>
                {summary}
                {!servicePanel && details}
              </article>
            )
          })}
        </div>
      )}
      {servicePanel && <SidePanel panel={panel} kind="record" title={currentService?.name} description={t("people.services")}
        returnFocus={find} navigation={neighbors(ids, panel.id, t("people.previousService"), t("people.nextService"))}>
        {selectedDetails}
      </SidePanel>}
      <SidePanel panel={resolvedCreatePanel} kind="task" title={t("people.serviceNewToggle")} description={t("people.services")}
        returnFocus={() => (returnCreateFocus ? returnCreateFocus() : standaloneCreateTrigger.current)}>
        {isCreateOpen && <>
          <form id={createFormId} onSubmit={handleCreate} className="space-y-4" data-testid="service-account-create-card">
            <fieldset disabled={createBusy} className="space-y-4">
              <label className="block space-y-1 text-xs font-medium">
                <span>{t("people.serviceNameLabel")}</span>
                <Input data-testid="service-account-new-name" value={newName} maxLength={128}
                  placeholder={t("people.serviceNamePlaceholder")} onChange={(e) => setNewName(e.currentTarget.value)} required />
              </label>
              {selfDisplay && <p className="text-xs text-muted-foreground">{t("people.serviceCreateOwnerHint", selfDisplay)}</p>}
              <div className="space-y-1.5">
                <span className="block text-xs font-medium">{t("people.serviceGroupsLabel")}</span>
                {serviceGroups.length === 0 ? (
                  <p className="text-xs text-muted-foreground">{t("people.serviceNoGroups")}</p>
                ) : (
                  <GroupTagPicker options={serviceGroupOptions} value={newGroups} onChange={setNewGroups} disabled={createBusy}
                    placeholder={t("people.groupPlaceholder")} addLabel={t("people.groupAdd")} searchPlaceholder={t("people.groupSearch")}
                    emptyText={t("people.groupNoMatch")} removeLabel={(label) => t("people.removeGroup", label)} testId="sa-create-groups-picker" />
                )}
                {!newGroups.length && <p className="text-xs text-muted-foreground">{t("people.serviceNoGrant")}</p>}
              </div>
            </fieldset>
          </form>
          <PanelFooter>
            {createErr != null && <PortalErrorView ref={focusWriteError} error={createErr} />}
            <div className="flex flex-wrap gap-2">
              <Button type="submit" form={createFormId} data-testid="service-account-create-submit" disabled={!createPayload || createBusy}>{t("people.serviceCreateSubmit")}</Button>
              <Button type="button" variant="outline" disabled={createBusy} onClick={() => resolvedCreatePanel.select("")}>{t("overview.pending.cancel")}</Button>
            </div>
          </PanelFooter>
        </>}
      </SidePanel>
      <DiscardCreation saving={createBusy} title={t("people.serviceNewToggle")} activeDiscardGo={activeDiscardGo}
        dismissDiscard={dismissDiscard} reset={resetCreateForm} />
      <Dialog open={!!issuingService} onOpenChange={(open) => { if (!open) closeIssueDialog() }}>
        {issuingService && (
          <DialogContent data-testid="sa-issue-dialog" showCloseButton={!issueBusy} closeLabel={t("keys.close")}
            onEscapeKeyDown={(e) => {
              if (issueBusy || (issuedKey && !issuedKey.copiedAt)) e.preventDefault()
              if (issuedKey && !issuedKey.copiedAt) setIssuedKey({ ...issuedKey, confirming: !issuedKey.confirming })
            }}
            onInteractOutside={(e) => { if (issuedKey || issueBusy) e.preventDefault() }}
            onCloseAutoFocus={(e) => { e.preventDefault(); issueTrigger.current?.focus() }}>
            {issuedKey && issuedKey.id === issuingService.id ? (
              <ServiceKeyResult name={issuingService.name} value={issuedKey.key} copiedAt={issuedKey.copiedAt}
                testId={"sa-issued-banner-" + issuingService.id} closeId={"sa-hide-key-" + issuingId}
                failed={!issuedKey.copiedAt} close={() => closeIssueDialog()}
                onCopied={() => setIssuedKey(current => current === issuedKey ? { ...current, copiedAt: Date.now() } : current)}
                confirming={issuedKey.confirming} cancel={() => setIssuedKey({ ...issuedKey, confirming: false })}
                discard={() => closeIssueDialog(true)} />
            ) : (
              <form onSubmit={(e) => void handleIssueKey(e, issuingService)} className="space-y-4" data-testid={"sa-issue-form-" + issuingService.id}>
                <DialogHeader>
                  <DialogTitle>{t("people.serviceIssueToggle")}</DialogTitle>
                  <DialogDescription>{issuingService.name}</DialogDescription>
                </DialogHeader>
                <label className="block space-y-1 text-xs font-medium">
                  <span>{t("people.serviceKeyNameLabel")}</span>
                  <Input data-testid={"sa-key-name-" + issuingService.id} value={keyName} maxLength={128} disabled={issueBusy}
                    placeholder={t("people.serviceKeyNamePlaceholder")} onChange={(e) => setKeyName(e.currentTarget.value)} required />
                </label>
                {issueErr != null && <PortalErrorView ref={focusWriteError} error={issueErr} retry={issueConflict ? () => { setIssueErr(undefined); reload() } : undefined} />}
                <DialogFooter className="flex-row justify-end">
                  <Button type="button" variant="outline" disabled={issueBusy} onClick={() => closeIssueDialog()}>{t("overview.pending.cancel")}</Button>
                  <Button type="submit" data-testid={"sa-key-submit-" + issuingService.id}
                    disabled={issueBlocked || !buildServiceKeyIssuePayload(issuingService, keyName)}>{t("people.serviceIssueSubmit")}</Button>
                </DialogFooter>
              </form>
            )}
          </DialogContent>
        )}
      </Dialog>
      <Dialog open={!!disabling} onOpenChange={(open) => { if (!open) closeDisableDialog() }}>
        {disabling && (
          <DialogContent
            data-testid="sa-disable-dialog"
            showCloseButton={busyId !== disabling.id}
            closeLabel={t("keys.close")}
            onCloseAutoFocus={(e) => { e.preventDefault(); disableTrigger.current?.focus() }}
          >
            <DialogHeader>
              <DialogTitle>{t("people.serviceDisableTitle")}</DialogTitle>
              <DialogDescription>{t("people.serviceDisableNote", disabling.name)} {t("people.serviceEnableNote")}</DialogDescription>
              <p className="text-xs text-muted-foreground">{t("people.serviceControls")}</p>
            </DialogHeader>
            {disableErr != null && (
              <PortalErrorView
                ref={focusWriteError} error={disableErr}
                retry={disableConflict
                  ? () => { setDisabling(null); setDisableErr(undefined); reload() }
                  : undefined}
              />
            )}
            <DialogFooter className="flex-row justify-end">
              <Button
                type="button"
                variant="outline"
                disabled={busyId === disabling.id}
                onClick={closeDisableDialog}
              >
                {t("overview.pending.cancel")}
              </Button>
              <Button
                type="button"
                variant="destructive"
                data-testid="sa-disable-confirm"
                disabled={busyId === disabling.id || disableConflict}
                onClick={() => void confirmDisable()}
              >
                {t("people.serviceDisable")}
              </Button>
            </DialogFooter>
          </DialogContent>
        )}
      </Dialog>
    </section>
  )
}

export function groupSource(t: ReturnType<typeof useI18n>["t"], person: Person, id: string) {
  return person.group_sources?.[id]?.map(source => t(source === "sign_in" ? "people.sourceSignIn" : "people.sourceManual")).join(" · ")
}

export function MemberGroups({
  person,
  self,
  groups,
  groupNames,
  onChanged,
  onSaving,
}: {
  onSaving?: (busy: boolean) => void
  person: Person
  self?: string
  groups: Group[]
  groupNames?: Map<string, string>
  onChanged: () => void
}) {
  const { t } = useI18n()
  const [removing, setRemoving] = React.useState<string>()
  const add = React.useRef<HTMLButtonElement>(null)
  const focusAfterRemoval = React.useRef<HTMLButtonElement | null>(null)
  const [busyGroup, setBusyGroup] = React.useState<string | null>(null)
  React.useLayoutEffect(() => {
    onSaving?.(!!busyGroup)
    return () => onSaving?.(false)
  }, [busyGroup, onSaving])
  const [saved, setSaved] = React.useState(false)
  const [validationKey, setValidationKey] = React.useState<"people.groupInvalid" | "people.groupExists">()
  const [err, setErr] = React.useState<unknown>()

  const visibleGroups = React.useMemo(() => assignableMemberGroups(groups, person), [groups, person])

  const adminGroup = t("overview.flow.admin_group")
  const defaultGroup = t("people.defaultGroup")
  const adminRole = t("people.admin")
  const labelFor = (g: Group) => {
    const raw = formatPeopleGroupLabel(g.name, adminGroup, defaultGroup, groupNames)
    return g.admin && raw !== adminGroup && raw !== adminRole && !raw.includes(adminRole)
      ? `${raw} · ${adminRole}`
      : raw
  }

  const hasSelfAdminLock = visibleGroups.some(
    (g) => g.admin && isMemberInGroup(g, person) && self === person.user,
  )

  async function toggleGroup(g: Group, inGroup: boolean) {
    if (busyGroup !== null) return
    const body = nextGroupMembers(g, person.user, self, inGroup)
    if (!body) return
    setBusyGroup(g.name)
    setSaved(false)
    setValidationKey(undefined)
    setErr(undefined)
    try {
      await portalJSON<GroupMembersResult>(`/admin/api/groups/${encodeURIComponent(g.name)}/members`, {
        method: "PUT",
        body,
        validate: (r) => validGroupMembersResult(r, g.name),
      })
      setSaved(true)
      onChanged()
    } catch (e) {
      setErr(e)
    } finally {
      setBusyGroup(null)
    }
  }

  async function createAndAssignGroup(rawName: string) {
    if (busyGroup !== null) return
    const trimmed = rawName.trim()
    const id = deriveGroupId(trimmed)
    if (!id) {
      setValidationKey("people.groupInvalid")
      return
    }
    const existing = groups.find((g) => g.name.toLowerCase() === id.toLowerCase())
    if (existing) {
      if (!isMemberInGroup(existing, person)) {
        await toggleGroup(existing, false)
      }
      return
    }
    setBusyGroup(id)
    setSaved(false)
    setValidationKey(undefined)
    setErr(undefined)
    try {
      await portalJSON<BudgetPool>(`/admin/api/budget-pools/${encodeURIComponent(id)}`, {
        method: "PUT",
        body: { name: trimmed },
        validate: (r) => validBudgetPool(r) && r.group_id === id,
      })
      await portalJSON<GroupMembersResult>(`/admin/api/groups/${encodeURIComponent(id)}/members`, {
        method: "PUT",
        body: { members: [person.user] },
        validate: (r) => validGroupMembersResult(r, id),
      })
      setSaved(true)
      onChanged()
    } catch (e) {
      setErr(e)
    } finally {
      setBusyGroup(null)
    }
  }

  const joined = visibleGroups.filter((g) => isMemberInGroup(g, person))
  const selectedGroupIds = joined.map((g) => g.name)
  const anySynced = joined.some((g) => person.group_sources?.[g.name]?.includes("sign_in"))
  const memberGroupOptions: GroupTagOption[] = visibleGroups.map((g) => {
    const inGroup = isMemberInGroup(g, person)
    const synced = person.group_sources?.[g.name]?.includes("sign_in") ?? false
    const allowed = !synced && canToggleMemberGroup(g, person.user, self, inGroup)
    return {
      id: g.name,
      label: labelFor(g),
      source: groupSource(t, person, g.name),
      meta: t(g.members.length === 1 ? "people.one" : "people.count", g.members.length),
      locked: !allowed,
      lockedHint: allowed ? undefined : t(synced ? "people.groupSyncedLock" : "people.memberSelfAdminLock"),
    }
  })

  // The picker is disabled until the write finishes. On cancel the chip still exists.
  React.useLayoutEffect(() => {
    if (removing || busyGroup || !focusAfterRemoval.current) return
    focusAfterRemoval.current.focus()
    focusAfterRemoval.current = null
  }, [removing, busyGroup])

  const removal = joined.find(g => g.name === removing && memberGroupOptions.some(o => o.id === g.name && !o.locked))

  return (
    <section className="space-y-2.5">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <Heading level={3}>{t("people.memberGroupsTitle")}</Heading>
        {saved && <span role="status" className="text-xs font-medium text-muted-foreground">{t("people.saved")}</span>}
      </div>
      <p className="text-xs text-muted-foreground">{t("people.memberGroupsHint")}</p>
      <GroupTagPicker
        options={memberGroupOptions}
        value={selectedGroupIds}
        disabled={busyGroup !== null}
        allowCustom
        customLabel={(v) => t("people.groupCreateInline", v)}
        placeholder={t("people.groupPlaceholder")}
        addLabel={t("people.groupAdd")}
        searchPlaceholder={t("people.groupSearch")}
        emptyText={t("people.groupNoMatch")}
        removeLabel={(label) => t("people.removeGroup", label)}
        testId="member-groups-picker"
        addRef={add}
        onRemove={(id, button) => {
          focusAfterRemoval.current = button
          setRemoving(id)
        }}
        onChange={(nextIds) => {
          const knownIds = new Set(visibleGroups.map((g) => g.name))
          const created = nextIds.find((id) => !knownIds.has(id))
          if (created) {
            void createAndAssignGroup(created)
            return
          }
          const nextSet = new Set(nextIds)
          const changed = visibleGroups.find((g) => isMemberInGroup(g, person) !== nextSet.has(g.name))
          if (changed) {
            if (isMemberInGroup(changed, person)) {
              focusAfterRemoval.current = add.current
              setRemoving(changed.name)
            } else void toggleGroup(changed, false)
          }
        }}
      />
      {person.groups_unknown && <p role="alert" className="text-xs text-warning">{t("people.groupsUnknownHint")}</p>}
      <Dialog open={!!removal} onOpenChange={open => { if (!open) setRemoving(undefined) }}>
        {removal && <DialogContent closeLabel={t("keys.close")} onCloseAutoFocus={e => e.preventDefault()}>
          <DialogHeader>
            <DialogTitle className="wrap-anywhere">{t("people.removeMember", person.name || person.user, labelFor(removal))}</DialogTitle>
            <DialogDescription>{t("people.memberGroupsHint")}</DialogDescription>
          </DialogHeader>
          <DialogFooter className="flex-row justify-end">
            <Button variant="outline" onClick={() => setRemoving(undefined)}>{t("keys.cancel")}</Button>
            <Button variant="destructive" data-testid="confirm-remove-group" onClick={() => {
              focusAfterRemoval.current = add.current
              setRemoving(undefined)
              void toggleGroup(removal, true)
            }}>{t("people.confirmRemove")}</Button>
          </DialogFooter>
        </DialogContent>}
      </Dialog>
      {anySynced && <p className="text-xs text-muted-foreground">{t("people.groupSyncedLock")}</p>}
      {validationKey && <p role="alert" className="text-xs text-destructive">{t(validationKey)}</p>}
      {hasSelfAdminLock && (
        <p className="text-xs text-muted-foreground">{t("people.memberSelfAdminLock")}</p>
      )}
      {err != null && <PortalErrorView error={err} />}
    </section>
  )
}

export function DiscardCreation({ title, saving, inviting, uncopiedLink, activeDiscardGo, dismissDiscard, reset }: {
  title: string
  saving?: boolean
  inviting?: boolean
  uncopiedLink?: boolean
  activeDiscardGo?: (() => void) | null
  dismissDiscard: () => void
  reset: () => void
}) {
  const { t } = useI18n()
  const { keep, restore } = useOpener()
  return (
    <Dialog open={!!activeDiscardGo} onOpenChange={(open) => { if (!open) dismissDiscard() }}>
      {activeDiscardGo && (
        <DialogContent data-testid="sa-create-discard-dialog" closeLabel={t("keys.close")}
          onOpenAutoFocus={keep} onCloseAutoFocus={restore}>
          <DialogHeader>
            <DialogTitle>{t(saving ? inviting ? "people.leaveInviting" : "people.leaveSaving" : uncopiedLink ? "people.leaveLink" : "people.leaveTitle")}</DialogTitle>
            <DialogDescription>{saving ? t(inviting ? "people.inviteSaving" : "people.savingNote") : uncopiedLink ? t("people.uncopiedLink") : t("people.leaveNote", title)}</DialogDescription>
          </DialogHeader>
          <DialogFooter className="flex-row justify-end">
            <Button type="button" variant="outline" onClick={dismissDiscard}>{t(saving ? "people.stay" : uncopiedLink ? "keys.cancel" : "people.keepEditing")}</Button>
            <Button type="button" variant="destructive" data-testid="sa-create-discard-confirm"
              onClick={() => { const go = activeDiscardGo; reset(); dismissDiscard(); go() }}>{t(saving ? "people.leave" : uncopiedLink ? "keys.discard_confirm" : "people.discard")}</Button>
          </DialogFooter>
        </DialogContent>
      )}
    </Dialog>
  )
}
