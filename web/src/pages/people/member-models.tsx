import * as React from "react"

import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { usePortal } from "@/lib/portal"
import { directoryPath, validDirectory, type Directory } from "../models/data"
import { FamilyCount, ModelNames, SummaryHead } from "../models/model-list"
import type { Entitlements, MemberAccess, Person } from "./data"
import { groupModels } from "./group-models"
import { SidePanel } from "./panel"
import type { GroupName } from "./service-writes"

/** The models a member can use, as the gateway answers: how many, of which families
 * and through what, with the names one step away. */
export function MemberModels({ person, access, entitlements, groupName }: {
  person: Person; access: MemberAccess; entitlements: Entitlements; groupName: GroupName
}) {
  const { t } = useI18n()
  const [open, setOpen] = React.useState(false)
  const dir = usePortal<Directory>(directoryPath, 0, validDirectory)
  const reach = React.useMemo(() => new Map(access.models.map((m) => [m.id, m])), [access])
  const { listed, allowed } = React.useMemo(() => groupModels({ access: entitlements, dir: dir.data }, { models: [...reach.keys()], configured: [] }), [entitlements, dir.data, reach])
  const sourcesOf = (m: MemberAccess["models"][number]) =>
    [...m.groups.map(groupName), m.administrator && t("member.admin"), m.grant && t("member.fromGrant")].filter((v): v is string => !!v)
  const total = access.models.length
  const counts = new Map<string, number>()
  for (const m of access.models) for (const name of sourcesOf(m)) counts.set(name, (counts.get(name) ?? 0) + 1)
  // One source that gives every model is enough to know; otherwise each says how many.
  const ranked = [...counts].sort((a, b) => b[1] - a[1])
  const complete = ranked.filter(([, n]) => n === total).map(([name]) => name)
  const count = total === 1 ? t("member.modelCountOne") : t("member.modelCount", total)
  return <>
    <div className="min-w-0 flex-1 wrap-anywhere" data-testid="member-models">
      {total ? <>
        <p className="font-semibold tabular-nums">{count}</p>
        {dir.data && <FamilyCount models={allowed} all={listed} />}
        <p className="text-xs text-muted-foreground tabular-nums">
          {complete.length ? t("member.allFrom", complete.join(" · ")) : t("member.fromSeveral", ranked.map(([name, n]) => name + " " + n).join(" · "))}
        </p>
      </> : access.groups_unknown ? <p className="text-warning">{t("member.notKnown")}</p> : <p className="text-muted-foreground">{t(access.disabled ? "member.noModelsDisabled" : "member.noModelsYet")}</p>}
      {access.groups_unknown && <p className="text-xs text-warning">{t("member.modelsIncomplete")}</p>}
      {!!dir.error && <PortalErrorView message={t("member.modelNamesUnread")} error={dir.error} retry={dir.reload} />}
    </div>
    {total > 0 && dir.data && <Button variant="link" className="-my-2 px-0" aria-haspopup="dialog" aria-label={t("member.viewModels")} onClick={() => setOpen(true)}>{t("member.view")}</Button>}
    <SidePanel wide open={open} close={() => setOpen(false)} title={t("member.modelsOf", person.name || person.user)} description={count}>
      <SummaryHead className="px-6.5 pt-3 pb-1" />
      <div className="min-h-0 overflow-y-auto px-4 pb-4 wrap-anywhere max-sm:pt-4">
        <ModelNames models={allowed} all={listed} details={(m) => <span className="block text-xs text-muted-foreground">{t("member.from", sourcesOf(reach.get(m.access_id)!).join(" · "))}</span>} />
      </div>
    </SidePanel>
  </>
}
