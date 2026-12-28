import * as React from "react"

import { GroupTagPicker, type GroupTagOption } from "@/components/group-tag-picker"
import { PortalEmpty } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select"
import { useI18n } from "@/i18n"
import { portalJSON } from "@/lib/portal"
import { groupLabel } from "../overview/overview-data"
import type { Changes } from "./changes"
import type { Account, Directory, Model } from "./data"
import { aliasPattern } from "./rename"
import { ProviderModel, validProviderModel } from "./supplier-settings"
import { addSupplier } from "./suppliers"
import { inheritsGrants } from "./validation"
import { policyPath, savePolicy, validPolicy, type Policy } from "./writes"

type Props = {
  d: Directory
  accounts: Account[]
  initial: string | null
  model?: Model
  changes: Changes
  groupNames?: Map<string, string>
}

// The name clients see when nobody chooses one: a name cannot hold a slash.
const suggestedName = (id: string) => id.trim().replaceAll("/", ":")

/** Adds a provider to a model, or a new model. The gateway picks the API formats. */
export function AddRoute({ d, accounts, initial, model, changes, groupNames }: Props) {
  const { t } = useI18n()
  const [owner, setOwner] = React.useState(initial ?? (accounts.length === 1 ? accounts[0].id : ""))
  const [upstream, setUpstream] = React.useState("")
  const [typedName, setTypedName] = React.useState<string>()
  const [pickedGroups, setPickedGroups] = React.useState<string[]>([])
  const [problem, setProblem] = React.useState<"badModel" | "supplied">()
  const account = accounts.find((a) => a.id === owner)
  const name = model?.key ?? (typedName ?? suggestedName(upstream)).trim()
  const existing = !model && inheritsGrants(d.channels, name)
  const adminGroup = t("overview.flow.admin_group")
  const groupOptions: GroupTagOption[] = d.groups.filter((g) => !g.admin && !(g.name === "selfhost" && g.member_count === 0)).map((g) => ({
    id: g.name,
    label: groupNames?.get(g.name) || (g.name === "selfhost" ? t("people.defaultGroup") : groupLabel(g.name, adminGroup)),
    meta: t(g.member_count === 1 ? "people.one" : "people.count", g.member_count),
  }))

  if (!accounts.length) return (
    <PortalEmpty title={t("models.empty")}>
      <Button asChild><a href="/vendors?add=1">{t("models.newAccount")}</a></Button>
    </PortalEmpty>
  )
  function submit(e: React.FormEvent<HTMLFormElement>) {
    e.preventDefault()
    if (!account) return
    const id = upstream.trim()
    if (!validProviderModel(id)) return setProblem("badModel")
    if (account.deployments.some((r) => r.public_model === name && r.upstream_model === id)) return setProblem("supplied")
    const groups = model || existing ? undefined : pickedGroups
    changes.save(async () => {
      const added = await addSupplier(account, id, name, groups)
      // Publishing grants access only when a test passed. Keep the choice for later.
      if (groups?.length && added.results[0].groups_status !== "applied") {
        const policy = await portalJSON<Policy>(policyPath(name), { validate: validPolicy })
        await savePolicy(name, policy, new Set(groups))
      }
    }, { partial: !!groups?.length, next: { model: name } })
  }
  return (
    <form onSubmit={submit} className="py-4">
      <fieldset disabled={changes.busy} className="min-w-0 space-y-4">
        <div className="space-y-1">
          <span id="add-provider" className="block text-xs text-muted-foreground">{t("models.account")}</span>
          <Select value={account?.id ?? ""} onValueChange={(id) => { setOwner(id); setProblem(undefined) }} disabled={changes.busy}>
            <SelectTrigger aria-labelledby="add-provider" className="w-full" data-add-provider=""><SelectValue placeholder={t("models.selectAccount")} /></SelectTrigger>
            <SelectContent>{accounts.map((a) => <SelectItem key={a.id} value={a.id}>{a.name}</SelectItem>)}</SelectContent>
          </Select>
        </div>
        <ProviderModel account={account} value={upstream} invalid={problem === "badModel"} onChange={(id) => { setUpstream(id); setProblem(undefined) }} />
        {!model && (
          <label className="block space-y-1">
            <span className="text-xs text-muted-foreground">{t("models.alias")}</span>
            <Input name="public_model" className="font-mono" required maxLength={128} pattern={aliasPattern} title={t("models.aliasHint")}
              value={typedName ?? suggestedName(upstream)} onChange={(e) => setTypedName(e.target.value)} />
          </label>
        )}
        {existing && <p role="status" className="text-warning">{t("models.inherits")}</p>}
        {!model && !existing && groupOptions.length > 0 && (
          <div className="space-y-1">
            <span className="block text-xs text-muted-foreground">{t("models.groups")}</span>
            <GroupTagPicker
              options={groupOptions}
              value={pickedGroups}
              onChange={setPickedGroups}
              disabled={changes.busy}
              placeholder={t("models.groupPlaceholder")}
              addLabel={t("models.groupAdd")}
              searchPlaceholder={t("models.groupSearch")}
              emptyText={t("models.groupNoMatch")}
              selectAllLabel={t("models.allGroups")}
              clearAllLabel={t("models.clearGroups")}
              removeLabel={(label) => t("models.removeGroup", label)}
              testId="model-add-groups-picker"
            />
          </div>
        )}
        {problem === "supplied" && <p role="alert" className="text-destructive">{t("models.alreadySupplies", account?.name ?? "", name)}</p>}
        <div className="space-y-2">
          <Button type="submit" data-add-supplier="" disabled={!account}>{t("models.testAndEnable")}</Button>
          <p className="text-xs text-muted-foreground">{t("models.addNote")}</p>
        </div>
      </fieldset>
    </form>
  )
}
