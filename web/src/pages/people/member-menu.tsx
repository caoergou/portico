import * as React from "react"
import { MoreHorizontal } from "lucide-react"

import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"
import { useI18n } from "@/i18n"
import type { MessageKey } from "@/i18n/en"
import { AccountLink, Action } from "./actions"
import { validPausable, type PausableQuota, type Person, type Service } from "./data"
import { memberLimitsPath, type MemberPolicy } from "./policy"

type Act = "pause" | "resume" | "offboard" | "restore" | "reset"
export type ResetGuard = { ask: (go: () => void) => void }

/** Pauses or resumes spending. The limits stay as they are. */
export function PauseAction({ user, revision, pause, primary, done, reload }: { user: string; revision: number; pause: boolean; primary?: boolean; done: () => void; reload: () => void }) {
  const { t } = useI18n()
  return <Action key={revision} path={memberLimitsPath(user) + "/pause"} method="PUT" body={{ revision, paused: pause }}
    label={t(pause ? "people.pauseSpend" : "people.resumeSpend")} destructive={pause} primary={primary} done={done} reload={reload}
    validate={(r: PausableQuota) => validPausable(r) && r.paused === pause && r.revision > revision} />
}

/** Lets a disabled member sign in again. */
export function RestoreAction({ user, prompt, primary, done }: { user: string; prompt?: string; primary?: boolean; done: () => void }) {
  const { t } = useI18n()
  return <Action path={"/admin/api/people/" + encodeURIComponent(user) + "/restore"} label={t("people.restore")} prompt={prompt} primary={primary} done={done}
    validate={(r: { restored: boolean }) => r?.restored === true} />
}

/** What is rarely done and cuts off access: each asks once in a dialog. */
export function MemberMenu({ person: p, policy, self, password, onResetGuard, ownedServices, servicesLoading, servicesError, reloadServices, reloadPolicy, done }: {
  person: Person
  policy?: MemberPolicy
  self?: string
  password: boolean
  onResetGuard?: (guard?: ResetGuard) => void
  ownedServices?: Service[]
  servicesLoading?: boolean
  servicesError?: Error | null
  reloadServices?: () => void
  reloadPolicy: () => void
  /** The people list reloads by itself after a write. */
  done: (act: Act) => void
}) {
  const { t } = useI18n()
  const [open, setOpen] = React.useState(false)
  const [act, setAct] = React.useState<Act>("pause")
  const [linkState, setLinkState] = React.useState<boolean | "link" | "saving">(false)
  const [discard, setDiscard] = React.useState<true | (() => void)>()
  const trigger = React.useRef<HTMLButtonElement>(null)
  const name = p.name || p.user
  const path = "/admin/api/people/" + encodeURIComponent(p.user)
  const other = !!self && self !== p.user
  const items: { act: Act; label: MessageKey; note: MessageKey; ask: string; destructive?: boolean }[] = []
  if (policy && !policy.paused) items.push({ act: "pause", label: "people.pauseSpend", note: "member.pauseNote", ask: t("people.pausePrompt") })
  // A pause without the earlier limits needs a review first, which the page asks for.
  if (policy?.paused && policy.limits) items.push({ act: "resume", label: "people.resumeSpend", note: "member.resumeNote", ask: t("member.resumeNote") })
  if (password && !p.disabled && p.source === "sign-in") items.push({ act: "reset", label: "people.reset", note: "member.resetNote", ask: t("people.resetNote", name) })
  if (other) items.push(p.disabled
    ? { act: "restore", label: "people.restore", note: "member.restoreNote", ask: t("people.restoreNote", name) }
    : { act: "offboard", label: "people.offboard", note: "member.disableNote", ask: t("people.offboardNote", name), destructive: true })
  const item = items.find((i) => i.act === act)
  const uncopied = open && item?.act === "reset" && linkState === "link"
  React.useLayoutEffect(() => {
    if (!uncopied) return
    onResetGuard?.({ ask: go => setDiscard(() => go) })
    return () => onResetGuard?.(undefined)
  }, [uncopied, onResetGuard])
  // Hiding the page clears the link even while the question is open.
  if (discard && !uncopied) setDiscard(undefined)
  const close = () => {
    setOpen(false)
    setLinkState(false)
    setDiscard(undefined)
  }
  const requestClose = () => {
    if (uncopied) setDiscard(discard ? undefined : true)
    else close()
  }
  const finish = () => { close(); done(act) }
  if (!items.length) return null
  return <>
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button ref={trigger} variant="outline" size="icon" aria-label={t("member.menu", name)}><MoreHorizontal /></Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" collisionPadding={16} className="w-72">
        {items.map((i) => <DropdownMenuItem key={i.act} data-act={i.act} variant={i.destructive ? "destructive" : "default"} onSelect={() => { setAct(i.act); setOpen(true) }}>
          <span className="py-1">
            <span className="block font-semibold">{t(i.label)}</span>
            <span className="block text-xs text-muted-foreground">{t(i.note)}</span>
          </span>
        </DropdownMenuItem>)}
      </DropdownMenuContent>
    </DropdownMenu>
    <Dialog open={open && !!item} onOpenChange={next => { if (!next) requestClose() }}>
      {item && <DialogContent closeLabel={t("status.close")} onCloseAutoFocus={(e) => { e.preventDefault(); trigger.current?.focus() }}>
        <DialogHeader>
          <DialogTitle>{t(discard ? "people.leaveLink" : item.label)}</DialogTitle>
          <DialogDescription>{discard ? t("people.uncopiedResetLink") : item.ask}</DialogDescription>
        </DialogHeader>
        {act === "offboard" && (ownedServices && ownedServices.length > 0 ? (
          <div role="alert" data-testid="offboard-owned-services" className="space-y-2 rounded-md bg-warning-soft p-3 text-xs text-warning">
            <p className="font-semibold">
              {ownedServices.length === 1 ? t("people.offboardServicesOne") : t("people.offboardServices", ownedServices.length)}
            </p>
            <ul className="list-disc space-y-1 ps-4">
              {ownedServices.map((s) => (
                <li key={s.id} className="wrap-anywhere">{s.name}</li>
              ))}
            </ul>
            <a
              href="/people?services"
              className="inline-flex items-center font-semibold text-primary underline-offset-4 hover:underline max-md:min-h-11"
            >
              {t("people.offboardServicesLink")}
            </a>
          </div>
        ) : servicesError ? (
          <PortalErrorView message={t("people.offboardServicesUnread")} error={servicesError} retry={reloadServices} />
        ) : servicesLoading ? (
          <p role="status" data-testid="offboard-services-loading" className="text-xs text-muted-foreground">
            {t("people.offboardServicesChecking")}
          </p>
        ) : null)}
        {discard && <DialogFooter className="flex-row justify-end">
          <Button type="button" autoFocus variant="outline" onClick={() => setDiscard(undefined)}>{t("keys.cancel")}</Button>
          <Button type="button" variant="destructive" onClick={() => {
            close()
            if (typeof discard === "function") discard()
          }}>{t("keys.discard_confirm")}</Button>
        </DialogFooter>}
        {act === "reset" ? open && <AccountLink reset={path + "/password-reset"} close={requestClose} onDirtyChange={setLinkState} confirming={!!discard} /> : <DialogFooter className="flex-row justify-end">
          <Button type="button" variant="outline" onClick={close}>{t("overview.pending.cancel")}</Button>
          {(act === "pause" || act === "resume") && policy && <PauseAction user={p.user} revision={policy.revision} pause={act === "pause"} primary done={finish} reload={reloadPolicy} />}
          {act === "offboard" && <Action path={path + "/offboard"} label={t("people.offboard")} destructive done={finish}
            validate={(r: { user: string; keys_deleted: number }) => r?.user === p.user && Number.isSafeInteger(r.keys_deleted)} />}
          {act === "restore" && <RestoreAction user={p.user} primary done={finish} />}
        </DialogFooter>}
      </DialogContent>}
    </Dialog>
  </>
}
