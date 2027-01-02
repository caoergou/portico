import * as React from "react"
import { Download, Plus } from "lucide-react"

import { PortalErrorView, PortalLoading, PortalPage, PortalTabs, type PortalTabItem } from "@/components/portal"
import { SidePanel, usePanelAddress } from "@/components/side-panel"
import { namedZone } from "@/lib/time"
import { Button } from "@/components/ui/button"
import { leavePage, usePageLeave } from "@/lib/use-page-leave"
import { useI18n } from "@/i18n"
import { inboxReturnFrom, keepInboxReturn, withoutInboxReturn } from "@/lib/inbox-return"
import { useAddressValue } from "@/lib/list-query"
import { useLastGood, usePortal } from "@/lib/portal"
import type { PageProps } from "./index"
import { directoryPath, validDirectory, type Directory } from "./models/data"
import { DiscardCreation, Services } from "./people/access"
import { AccountLink, CreateGroupForm, LIMITS_CHANGED } from "./people/actions"
import { leftList, listPath, memberIn, openPath, useAddress } from "./people/address"
import { EveryoneLimit } from "./people/everyone"
import type { ModelAccess } from "./people/group-models"
import { GroupPanel, GroupsSection, isGroupTarget, type BudgetMode, type GroupTarget } from "./people/groups"
import { Members } from "./people/list"
import { MemberPage } from "./people/member"
import { isVisibleBuiltInGroup, useGroupNames } from "./people/service-writes"
import {
  membersCSV, validBudgetPools, validEntitlements, validPeople,
  type BudgetPool, type Entitlements, type Group, type People as PeopleList,
} from "./people/data"

import { allTabs, peopleTab, type TabKey } from "./people/tab"
type Detail = GroupTarget

type Session = { principal: { user: string; admin: boolean } }
const validAuth = (a: { password?: boolean; oidc?: boolean }) => !!a && typeof a === "object" && (a.password === undefined || typeof a.password === "boolean") && (a.oidc === undefined || typeof a.oidc === "boolean")
const validSelf = (s: Session) => s?.principal?.admin === true && typeof s.principal.user === "string"

export default function People(props: Partial<PageProps>) {
  const member = memberIn(useAddress().pathname)
  return member === null ? <PeopleTabs {...props} /> : <MemberPage user={member} />
}

function PeopleTabs({ hash = "" }: Partial<PageProps>) {
  const { t } = useI18n()
  const query = new URLSearchParams((hash || window.location.search).split("?")[1])
  const rawSearch = (typeof window === "undefined" || !window.location.search) && hash.includes("?")
    ? hash.split("?")[1]
    : undefined
  const inboxBack = inboxReturnFrom(query.toString())
  const [tab, setTab] = useAddressValue<TabKey>(peopleTab(query))
  const members = tab === "members"
  const [panel, show] = React.useState<Detail>()
  const [previousTab, setPreviousTab] = React.useState(tab)
  const deepBudget = query.get("budget")
  const deepMode: BudgetMode = query.get("mode") === "limits" ? "limits" : "pool"
  const deepKey = deepBudget ? `${deepBudget}:${deepMode}` : ""
  const [dismissedDeep, setDismissedDeep] = React.useState("")
  const [toEveryone, goToEveryone] = React.useState(false)
  const [draftDirty, setDraftDirty] = React.useState<boolean | "link" | "saving">(false)
  const [discardGo, setDiscardGo] = React.useState<(() => void) | null>(null)
  const askDiscard = (go: () => void) => setDiscardGo(() => go)
  const arrived = React.useCallback(() => goToEveryone(false), [])
  if (previousTab !== tab) {
    setPreviousTab(tab)
    show(undefined)
    if (tab !== "groups") goToEveryone(false)
    setDraftDirty(false)
    if (deepKey) setDismissedDeep(deepKey)
  }
  const opener = React.useRef<HTMLElement | null>(null)
  const inviteTrigger = React.useRef<HTMLButtonElement>(null)
  const groupTrigger = React.useRef<HTMLButtonElement>(null)
  const serviceTrigger = React.useRef<HTMLButtonElement>(null)
  function open(target: Detail) { opener.current = document.activeElement as HTMLElement; show(target) }
  function closePanel() {
    show(undefined)
    if (deepKey) setDismissedDeep(deepKey)
  }
  function performSwitchTab(nextId: string) {
    const next = (allTabs.find((k) => k === nextId) ?? "members") as TabKey
    setDraftDirty(false)
    setTab(next)
    if (members) {
      const current = new URL(withoutInboxReturn(window.location.pathname + window.location.search), window.location.origin)
      current.searchParams.delete("panel")
      leftList.path = current.pathname + current.search
    }
    const target = new URL(next === "members" ? leftList.path : "/people?" + next, window.location.origin)
    target.searchParams.delete("panel")
    openPath(keepInboxReturn(target.pathname + target.search))
  }

  const [withPeople, keepPeople] = React.useState(false)
  const [withGroups, keepGroups] = React.useState(false)
  const [withAuth, keepAuth] = React.useState(false)
  const peopleNeeded = members || tab === "groups" || tab === "services"
  const groupsNeeded = members || tab === "groups" || tab === "services"
  if (peopleNeeded && !withPeople) keepPeople(true)
  if (groupsNeeded && !withGroups) keepGroups(true)
  if (members && !withAuth) keepAuth(true)
  // What was read stays on the page while it is read again.
  const peopleRead = usePortal<PeopleList>(withPeople || peopleNeeded ? "/admin/api/people" : null, 0, validPeople)
  const people = { ...peopleRead, data: useLastGood(peopleRead) }
  const limitsZone = people.data?.limits_timezone && namedZone(people.data.limits_timezone)
  const reloadPeopleList = people.reload
  React.useEffect(() => {
    const onLimits = () => reloadPeopleList()
    window.addEventListener(LIMITS_CHANGED, onLimits)
    return () => window.removeEventListener(LIMITS_CHANGED, onLimits)
  }, [reloadPeopleList])
  const accessRead = usePortal<Entitlements>(withGroups || groupsNeeded ? "/admin/api/entitlements" : null, 0, validEntitlements)
  const access = { ...accessRead, data: useLastGood(accessRead) }
  const reloadAccess = access.reload
  const dir = usePortal<Directory>(tab === "groups" ? directoryPath : null, 0, validDirectory)
  // Counts, families and locks come from both answers, so they are shown together once both have settled.
  // Other tabs do not read the directory, so what they have is not kept.
  const [modelAccess, keepModelAccess] = React.useState<ModelAccess>()
  const next = tab === "groups" && !access.loading && !access.refreshing && !dir.loading && !dir.refreshing && { access: access.data ?? modelAccess?.access, dir: dir.data ?? modelAccess?.dir }
  if (next && next.access && (next.access !== modelAccess?.access || next.dir !== modelAccess.dir)) keepModelAccess({ access: next.access, dir: next.dir })
  const readError = access.error ?? dir.error
  const reloadModels = () => { access.reload(); dir.reload() }
  const [turn, refreshLists] = React.useReducer((n: number) => n + 1, 0)
  React.useEffect(() => {
    window.addEventListener(LIMITS_CHANGED, reloadAccess)
    return () => window.removeEventListener(LIMITS_CHANGED, reloadAccess)
  }, [reloadAccess])
  const poolsRead = usePortal<{ pools: BudgetPool[] }>(peopleNeeded ? "/admin/api/budget-pools" : null, 0, validBudgetPools)
  // The lists and the drafts on them stay while the shared limits are read again, also after a failed read.
  const poolsKept = useLastGood(poolsRead)
  const [poolsError, keepPoolsError] = React.useState<Error | null>(null)
  if (!poolsRead.loading && poolsRead.error !== poolsError) keepPoolsError(poolsRead.error)
  const pools = { ...poolsRead, data: poolsKept, error: poolsRead.loading ? poolsError : poolsRead.error }
  const self = usePortal<Session>(members || tab === "services" ? "/portal/api/me" : null, 0, validSelf)
  const auth = usePortal<{ password?: boolean; oidc?: boolean }>(withAuth || members ? "/auth/info" : null, 0, validAuth)
  const page = React.useRef<HTMLDivElement>(null)
  const ask = draftDirty ? askDiscard : undefined
  usePageLeave("people", ask, "panel")
  const taskPanel = usePanelAddress("panel", {
    listField: tab === "members" ? undefined : tab,
    search: rawSearch,
    scroller: page,
    ready: !people.loading && !access.loading && !pools.loading,
    ask,
  })
  if (!taskPanel.id && (draftDirty || discardGo)) {
    setDraftDirty(false)
    setDiscardGo(null)
  }
  const creatingService = tab === "services" && taskPanel.id === "new-service"
  const servicePanel = usePanelAddress("services", {
    search: creatingService ? "" : rawSearch,
    keepField: true,
    scroller: page,
    ready: !people.loading && !access.loading && !pools.loading,
  })
  function switchTab(nextId: string) {
    const next = (allTabs.find((k) => k === nextId) ?? "members") as TabKey
    if (next === tab) return
    const go = () => performSwitchTab(nextId)
    const to = next === "members" ? leftList.path : "/people?" + next
    leavePage(to, go)
  }
  const password = auth.data?.password === true
  const groups = access.data?.groups ?? []
  const deepTarget = !panel && !taskPanel.id && deepBudget && dismissedDeep !== deepKey
    ? groups.find((g) => g.name === deepBudget)
    : undefined
  const activePanel: Detail | undefined = panel ?? (deepTarget ? { kind: "budget", group: deepTarget, mode: deepMode } : undefined)
  const peopleNames = React.useMemo(() => {
    const map = new Map<string, string>()
    for (const p of people.data?.people ?? []) {
      map.set(p.user, p.name || p.email || p.user)
    }
    return map
  }, [people.data])
  const { names: groupNames, groupName: formatGroupId } = useGroupNames(pools.data?.pools)
  const name = (g: Group) => formatGroupId(g.name)
  function download() {
    if (!people.data) return
    const csv = membersCSV(people.data.people, t("overview.flow.admin_group"))
    const a = document.createElement("a")
    a.href = URL.createObjectURL(new Blob([csv], { type: "text/csv;charset=utf-8" }))
    a.download = "tollarch-members.csv"
    a.click()
    window.setTimeout(() => URL.revokeObjectURL(a.href), 1000)
  }

  const visibleGroupsCount = groups.filter((g) => isVisibleBuiltInGroup(g, groups)).length
  const ssoAutoJoinNotice = auth.data?.oidc === true && !password
    ? (access.data?.default_groups?.length
      ? t("people.ssoAutoJoinGroup", access.data.default_groups.map(formatGroupId).join(" · "))
      : t("people.ssoAutoJoin"))
    : undefined
  const tabItems: PortalTabItem[] = [
    { id: "members", label: t("people.members"), count: people.data?.people.length },
    { id: "groups", label: t("people.groups"), count: access.data ? visibleGroupsCount : undefined },
    { id: "services", label: t("people.services") },
  ]

  const groupTarget = isGroupTarget(activePanel) ? activePanel : undefined
  const memberOrGroupPanelId = (members && taskPanel.id === "invite" && password && groups.some((g) => !g.admin))
    || (tab === "groups" && taskPanel.id === "create-group")
    ? taskPanel.id
    : ""

  return <PortalPage ref={page} testId="people-page" title={t("nav.people")}
    back={inboxBack ? { href: inboxBack, label: t("inbox.back") } : undefined}
    refresh={{ busy: people.loading || access.loading || !!access.refreshing || poolsRead.loading, onClick: () => { people.reload(); reloadModels(); poolsRead.reload(); refreshLists() } }}
    actions={members ? <>
    <Button variant="outline" onClick={download} disabled={!people.data}><Download />{t("people.csv")}</Button>
    {password && groups.some((g) => !g.admin) && (
      <Button variant={memberOrGroupPanelId ? "outline" : "default"} ref={inviteTrigger} aria-haspopup="dialog" aria-expanded={memberOrGroupPanelId === "invite"} onClick={() => taskPanel.select("invite")}>
        <Plus />{t("people.invite")}
      </Button>
    )}
  </> : tab === "groups" ? (
    <Button
      ref={groupTrigger}
      variant={memberOrGroupPanelId ? "outline" : "default"}
      type="button"
      aria-haspopup="dialog"
      aria-expanded={memberOrGroupPanelId === "create-group"}
      data-testid="group-new-button"
      onClick={() => taskPanel.select("create-group")}
    >
      <Plus />{t("people.groupNew")}
    </Button>
  ) : tab === "services" ? (
    <Button
      ref={serviceTrigger}
      type="button"
      variant={creatingService ? "outline" : "default"}
      data-testid="service-account-new-toggle"
      aria-haspopup="dialog"
      aria-expanded={creatingService}
      onClick={() => taskPanel.select(creatingService ? "" : "new-service")}
    >
      <Plus />{t("people.serviceNewToggle")}
    </Button>
  ) : undefined}>
    <PortalTabs fitOnPhone tabs={tabItems} active={tab} onChange={switchTab} label={t("nav.people")} />
    {access.error && <PortalErrorView error={access.error} retry={access.reload} />}
    {tab === "services" ? (
      <Services
        refresh={turn}
        people={people.data?.people}
        groups={access.data?.groups}
        selfUser={self.data?.principal.user}
        peopleNames={peopleNames}
        groupNames={groupNames}
        createPanel={{ ...taskPanel, id: creatingService ? "new-service" : "" }}
        onCloseCreateQuietly={taskPanel.close}
        returnCreateFocus={() => serviceTrigger.current}
        onCreateDirtyChange={setDraftDirty}
        discardRequest={discardGo}
        onDismissDiscard={() => setDiscardGo(null)}
        servicePanel={servicePanel}
        linked={servicePanel.id || undefined}
      />
    ) : tab === "groups" ? (
      (!modelAccess && !access.error) || (pools.loading && !pools.data && !pools.error) ? <PortalLoading /> : modelAccess && <div className="space-y-7">
        <EveryoneLimit refresh={turn} limitsZone={limitsZone} arriving={toEveryone} arrived={arrived} />
        <GroupsSection
          groups={modelAccess.access.groups}
          read={modelAccess}
          readError={dir.error}
          reloadRead={reloadModels}
          grants={modelAccess.access.grants}
          pools={pools}
          groupNames={groupNames}
          peopleNames={peopleNames}
          limitsZone={limitsZone}
          open={open}
          showMembers={(group) => { leftList.path = listPath({ group }); switchTab("members") }}
          reloadAccess={access.reload}
        />
      </div>
    ) : <>
      {self.error && <PortalErrorView error={self.error} retry={self.reload} />}
      {auth.error && <PortalErrorView error={auth.error} retry={auth.reload} />}
      {people.data ? (
        <Members
          people={people.data.people}
          groups={groups}
          monthZone={people.data.limits_timezone}
          monthStart={people.data.month_start}
          everyoneLimitSet={people.data.everyone_limit_set}
          groupName={formatGroupId}
          ssoAutoJoinNotice={ssoAutoJoinNotice}
          page={page}
          openGroups={() => { goToEveryone(true); switchTab("groups") }}
        />
      ) : people.loading ? <PortalLoading /> : <PortalErrorView error={people.error} retry={people.reload} />}
    </>}

    <GroupPanel
      target={groupTarget}
      name={name}
      groupName={formatGroupId}
      read={modelAccess}
      readError={readError}
      reloadRead={reloadModels}
      pools={pools}
      people={people.data}
      limitsZone={people.data?.limits_timezone}
      show={show}
      close={closePanel}
      restoreFocus={() => opener.current?.focus()}
      reloadAccess={access.reload}
      reloadPools={() => { pools.reload(); people.reload() }}
    />
    <SidePanel
      panel={{ ...taskPanel, id: memberOrGroupPanelId }}
      kind="task"
      title={t(memberOrGroupPanelId === "create-group" ? "people.groupNew" : "people.invite")}
      description={t(memberOrGroupPanelId === "create-group" ? "people.groups" : "nav.people")}
      returnFocus={(id) => (id === "create-group" ? groupTrigger.current : inviteTrigger.current)}
    >
      <div className="space-y-4">
        {memberOrGroupPanelId === "invite" ? (
          <AccountLink onDirtyChange={setDraftDirty} groups={groups} groupNames={groupNames} limitsZone={limitsZone} reloadAccess={access.reload} close={() => taskPanel.select("")} />
        ) : memberOrGroupPanelId === "create-group" ? (
          <CreateGroupForm
            groups={groups}
            onCreated={here => { access.reload(); pools.reload(); if (here) taskPanel.close() }}
            onDirtyChange={setDraftDirty}
            cancel={() => taskPanel.select("")}
          />
        ) : null}
      </div>
    </SidePanel>
    {memberOrGroupPanelId && <DiscardCreation title={t(memberOrGroupPanelId === "create-group" ? "people.groupNew" : "people.invite")}
      inviting={memberOrGroupPanelId === "invite"} saving={draftDirty === "saving"} uncopiedLink={draftDirty === "link"} activeDiscardGo={discardGo} dismissDiscard={() => setDiscardGo(null)} reset={() => setDraftDirty(false)} />}
  </PortalPage>
}
