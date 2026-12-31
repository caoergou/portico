import * as React from "react"

import { Heading } from "@/components/heading"
import { GroupTagPicker, type GroupTagOption } from "@/components/group-tag-picker"
import { PortalEmpty, PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { useHeldDraft } from "@/lib/drafts"
import { usePortal } from "@/lib/portal"
import type { Directory, Model } from "./data"
import { groupDisplayName, selectableGroups } from "./data"
import { disclosure } from "./facts"
import { policyPath, savePolicy, selectedGroups, validPolicy, type Policy } from "./writes"
import type { Changes } from "./changes"

function Editor({ groups, name, changes, groupNames, hideNote = false }: {
  groups: Directory["groups"]; name: string; changes: Changes; groupNames?: Map<string, string>; hideNote?: boolean
}) {
  const { t } = useI18n()
  const adminLabel = t("overview.flow.admin_group")
  const defaultLabel = t("people.defaultGroup")
  const visibleGroups = selectableGroups(groups, { includeAdmins: true })
  const query = usePortal<Policy>(policyPath(name), 0, validPolicy)
  const [edits, setEdits] = React.useState(new Map<string, boolean>())
  const [review, setReview] = React.useState(false)
  useHeldDraft(edits.size > 0)
  if (query.error) return <PortalErrorView error={query.error} retry={query.reload} />
  const policy = query.data
  if (!policy) return <PortalLoading />
  if (!visibleGroups.length) return <PortalEmpty title={t("models.noGroups")} />
  const checked = selectedGroups(policy, edits)

  function toggle(group: string, enabled: boolean, wasEnabled: boolean) {
    const next = new Map(edits)
    if (enabled === wasEnabled) next.delete(group)
    else next.set(group, enabled)
    setEdits(next)
  }

  function replaceSelection(nextIds: string[]) {
    if (!policy) return
    const currentPolicy = policy
    const nextSet = new Set(nextIds)
    const next = new Map<string, boolean>()
    for (const { name: groupName } of visibleGroups) {
      if (currentPolicy.inherited_groups.includes(groupName)) continue
      const enabled = nextSet.has(groupName)
      const wasEnabled = currentPolicy.groups.includes(groupName)
      if (enabled !== wasEnabled) {
        next.set(groupName, enabled)
      }
    }
    setEdits(next)
  }

  function reloadPolicy() {
    setReview(true)
    query.reload()
  }

  const options: GroupTagOption[] = visibleGroups.map(({ name: groupName, member_count }) => {
    const inherited = policy.inherited_groups.includes(groupName)
    const displayName = groupDisplayName(groupName, adminLabel, defaultLabel, groupNames)
    const countLabel = t(member_count === 1 ? "people.one" : "people.count", member_count)
    return {
      id: groupName,
      label: displayName,
      meta: inherited ? t("models.inherited") : countLabel,
      locked: inherited,
      lockedHint: inherited ? t("models.groupNote") : undefined,
    }
  })

  const selectedIds = visibleGroups
    .filter(({ name: groupName }) => policy.inherited_groups.includes(groupName) || checked.has(groupName))
    .map(({ name: groupName }) => groupName)

  return (
    <fieldset disabled={changes.busy} className={hideNote ? "min-w-0 space-y-2 pb-1" : "min-w-0 space-y-2.5 pb-4"}>
      {!hideNote && <p className="text-xs text-muted-foreground">{t("models.groupNote")}</p>}
      {policy.subscription_stop_groups?.some(id => selectedIds.includes(id)) &&
        <p role="status" className="text-sm text-warning">{t("vendors.subServiceImpact")}</p>}
      {review && <p data-review-groups="" className="text-warning">{t("models.reviewGroups")}</p>}
      <div className="flex flex-col gap-2 sm:flex-row sm:items-start">
        <div className="min-w-0 flex-1">
          <GroupTagPicker
            options={options}
            value={selectedIds}
            onChange={replaceSelection}
            disabled={changes.busy}
            placeholder={t("models.groupPlaceholder")}
            addLabel={t("models.groupAdd")}
            searchPlaceholder={t("models.groupSearch")}
            emptyText={t("models.groupNoMatch")}
            selectAllLabel={t("models.allGroups")}
            clearAllLabel={t("models.clearGroups")}
            removeLabel={(label) => t("models.removeGroup", label)}
            testId="model-groups-picker"
          />
        </div>
        <div className="flex shrink-0 flex-wrap items-center gap-2">
          <Button
            variant="outline"
            data-save-groups=""
            disabled={!edits.size}
            onClick={() => changes.save(() => savePolicy(name, policy, checked), { reloadPolicy })}
          >
            {t("models.saveGroups")}
          </Button>
          {edits.size > 0 && (
            <Button type="button" variant="ghost" onClick={() => setEdits(new Map())}>
              {t("models.resetGroups")}
            </Button>
          )}
        </div>
      </div>
      {/* 保留无障碍隐藏复选框并与 Tag 输入状态双向同步，兼容现有矩阵操作契约。 */}
      <div className="sr-only">
        {visibleGroups.map(({ name: groupName }) => {
          const inherited = policy.inherited_groups.includes(groupName)
          const displayName = groupDisplayName(groupName, adminLabel, defaultLabel, groupNames)
          return (
            <label key={groupName}>
              <input
                type="checkbox"
                checked={inherited || checked.has(groupName)}
                disabled={inherited}
                onChange={(e) => toggle(groupName, e.currentTarget.checked, policy.groups.includes(groupName))}
              />
              {displayName}
            </label>
          )
        })}
      </div>
    </fieldset>
  )
}

export function Groups({ model, d, initial, changes, groupNames, flat = false }: {
  model: Model; d: Directory; initial: boolean; changes: Changes; groupNames?: Map<string, string>; flat?: boolean
}) {
  const { t } = useI18n()
  const adminLabel = t("overview.flow.admin_group")
  const defaultLabel = t("people.defaultGroup")
  const [open, setOpen] = React.useState(initial)
  // A link can open the editor. When its address goes away, the draft stays.
  const [asked, setAsked] = React.useState(initial)
  if (asked !== initial) {
    setAsked(initial)
    if (initial) setOpen(true)
  }
  const { s } = model
  const labels = s.member_groups.map((g) => groupDisplayName(g, adminLabel, defaultLabel, groupNames))
  const scopeHint = s.all_members ? t("models.allMembers") : !s.member_groups.length ? t("models.admins") : ""
  if (flat) {
    return (
      <section>
        <div className="flex flex-wrap items-center justify-between gap-2">
          <Heading level={2} data-group-editor="">{t("models.groups")}</Heading>
          <Button variant="outline" data-edit-groups="" aria-expanded={open} onClick={() => setOpen(!open)}>
            {t(open ? "models.close" : "models.edit")}
          </Button>
        </div>
        {open ? <Editor groups={d.groups} name={model.key} changes={changes} groupNames={groupNames} hideNote /> : (
          <p>
            {scopeHint || s.member_groups.map((g, i) => {
              const size = d.groups.find((x) => x.name === g)?.member_count
              return (
                <React.Fragment key={g}>
                  {i > 0 && " · "}{groupDisplayName(g, adminLabel, defaultLabel, groupNames)}
                  {size != null && <span className="text-muted-foreground"> {t(size === 1 ? "people.one" : "people.count", size)}</span>}
                </React.Fragment>
              )
            })}
          </p>
        )}
      </section>
    )
  }
  return (
    <details className="border-t" open={open} onToggle={(e) => setOpen(e.currentTarget.open)}>
      <summary className={disclosure} data-group-editor="">
        {t("models.groups")} <span className="ml-2 font-normal text-muted-foreground">
          {s.all_members ? t("models.allMembers") : labels.join(" · ") || t("models.admins")}
        </span>
      </summary>
      {open && <Editor groups={d.groups} name={model.key} changes={changes} groupNames={groupNames} />}
    </details>
  )
}
