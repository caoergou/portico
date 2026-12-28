import * as React from "react"

import { hasPortalKey, PortalError } from "@/lib/portal"
import { PortalErrorView, PortalLoading } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog"
import { Input } from "@/components/ui/input"
import { useI18n } from "@/i18n"
import { groupLabel } from "../overview/overview-data"
import { navigate } from "./changes"
import type { Directory, Model, Route } from "./data"
import type { Slot } from "./slot-data"
import { FixedNamesChanged, renameModel } from "./suppliers"

export const aliasPattern = "[A-Za-z0-9][A-Za-z0-9._:\\-]{0,127}"

type Props = { d: Directory; model: Model; models: Model[]; slots?: Slot[]; slotsLoading?: boolean; slotsError?: unknown; reloadSlots: () => void; groupNames: Map<string, string>; refresh: () => void; disabled?: boolean }

export function RenameModel(props: Props) {
  const { t } = useI18n()
  const [open, setOpen] = React.useState(false)
  return (
    <Dialog open={open} onOpenChange={setOpen}>
      <DialogTrigger asChild><Button variant="outline" data-rename="" disabled={props.disabled}>{t("models.renameAction")}</Button></DialogTrigger>
      <DialogContent closeLabel={t("models.close")}>
        <DialogHeader>
          <DialogTitle>{t("models.renameTitle", props.model.key)}</DialogTitle>
          <DialogDescription>{t("models.renameEffect", props.model.key)}</DialogDescription>
        </DialogHeader>
        {open && <RenameForm {...props} close={() => setOpen(false)} />}
      </DialogContent>
    </Dialog>
  )
}

export function RenameForm({ d, model, models, slots, slotsLoading, slotsError, reloadSlots, groupNames, refresh, disabled, close }: Props & { close: () => void }) {
  const { t } = useI18n()
  const [name, setName] = React.useState(model.key)
  const [repoint, setRepoint] = React.useState(true)
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()
  const [review, setReview] = React.useState<string[]>()
  const active = React.useRef(false)
  React.useLayoutEffect(() => {
    active.current = true
    return () => { active.current = false }
  }, [])
  const next = name.trim()
  const target = next === model.key ? undefined : models.find((m) => m.key === next)
  const keyOnly = hasPortalKey()
  const unknownNames = keyOnly || (!review && (slotsLoading || !!slotsError || !slots))
  const fixed = review ?? (slots ?? []).filter((s) => s.primary_model === model.key || s.fallback_models?.includes(model.key)).map((s) => s.name)
  const taken = review?.includes(next) || slots?.some((s) => s.name === next)
  // One account cannot supply the same provider model twice under one name.
  const supplier = (r: Route) => d.channel_status[r.id]?.connection_id + "\u0000" + r.upstream_model
  const twice = target?.routes.some((r) => model.routes.some((m) => supplier(m) === supplier(r))) ?? false
  const admins = t("overview.flow.admin_group")
  const groups = target && (target.s.all_members ? t("models.allMembers")
    : target.s.member_groups.map((g) => groupNames.get(g) || groupLabel(g, admins)).join(" · ") || t("models.admins"))
  const inherited = target ? [] : model.s.inherited_groups ?? []

  async function submit(e: React.FormEvent) {
    e.preventDefault()
    if (busy || disabled || unknownNames || !next || next === model.key || taken || twice) return
    setBusy(true)
    setError(undefined)
    try {
      await renameModel(model, next, !!target, fixed.length > 0 && repoint, fixed)
      if (!active.current) return refresh()
      close()
      refresh()
      navigate({ model: next }, true)
    } catch (e) {
      // A shared read may already be in flight with an older answer.
      if (e instanceof FixedNamesChanged) setReview(e.names)
      if (e instanceof PortalError && e.status === 409) reloadSlots()
      setError(e)
      setBusy(false)
    }
  }
  return (
    <form onSubmit={submit} className="space-y-4 text-sm">
      <fieldset disabled={busy || disabled} className="min-w-0 space-y-4">
        <label className="block space-y-1">
          <span className="text-xs text-muted-foreground">{t("models.newName")}</span>
          <Input name="name" className="font-mono" required maxLength={128} pattern={aliasPattern} title={t("models.aliasHint")}
            value={name} onChange={(e) => { setName(e.target.value); setError(undefined) }} />
        </label>
        {taken && <p role="alert" className="text-destructive">{t("models.nameIsFixed", next)}</p>}
        {target && !twice && <p role="status" data-merge="" className="text-warning">{t("models.mergeEffect", target.key, groups!)}</p>}
        {twice && <p role="alert" className="text-destructive">{t("models.mergeTwice")}</p>}
        {inherited.length > 0 && <p className="text-warning">{t("models.renameInherited", inherited.map((g) => groupNames.get(g) || groupLabel(g, admins)).join(" · "))}</p>}
        {keyOnly ? <p role="alert">{t("models.referencingSlotsKey")}</p>
          : !review && slotsError ? <PortalErrorView error={slotsError} retry={reloadSlots} message={t("models.fixedReadFailed")} />
          : unknownNames ? <PortalLoading />
          : !fixed.length ? <p role="status">{t("models.referencingSlotsEmpty")}</p> : (
          <label className="flex items-start gap-2 max-md:min-h-11">
            <input type="checkbox" name="repoint" className="mt-0.5 size-4 shrink-0 accent-primary" checked={repoint} onChange={(e) => setRepoint(e.target.checked)} />
            <span className="wrap-anywhere">{t("models.repointFixed", fixed.join(", "))}</span>
          </label>
        )}
        {!unknownNames && fixed.length > 0 && !repoint && <p className="text-warning">{t("models.removeSlotWarning", fixed.join(", "))}</p>}
        {!!error && <PortalErrorView error={error} message={error instanceof FixedNamesChanged ? t("models.fixedChanged") : undefined} />}
        <DialogFooter>
          <Button type="button" variant="outline" onClick={close}>{t("models.cancel")}</Button>
          <Button type="submit" variant={target ? "destructive" : "default"} disabled={unknownNames || !next || next === model.key || taken || twice}>
            {t(target ? "models.mergeAction" : "models.renameAction")}
          </Button>
        </DialogFooter>
      </fieldset>
    </form>
  )
}
