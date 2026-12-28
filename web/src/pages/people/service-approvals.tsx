import * as React from "react"

import { GroupTagPicker, type GroupTagOption } from "@/components/group-tag-picker"
import { Heading } from "@/components/heading"
import { focusWriteError, PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { useI18n } from "@/i18n"
import { peopleTab } from "./tab"
import { usePageLeave } from "@/lib/use-page-leave"
import { PENDING_CHANGED } from "@/lib/pending"
import { PortalError, portalJSON } from "@/lib/portal"
import type { ServiceApplication } from "./data"

type Props = {
  requests: ServiceApplication[]
  options: GroupTagOption[]
  names?: Map<string, string>
  self?: string
  reload: () => void
}

type Decision = { id: string; status: string; revision: number; account_id?: string }

export function ServiceApprovals({ requests, options, names, self, reload }: Props) {
  const { t } = useI18n()
  const [review, setReview] = React.useState<ServiceApplication>()
  const [groups, setGroups] = React.useState<string[]>([])
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<unknown>()

  const discard = () => (!busy && !groups.length) || window.confirm(t(busy ? "people.leaveSaving" : "people.leaveTitle"))
  usePageLeave("people", busy || groups.length ? go => {
    if (!discard()) return
    setGroups([])
    setReview(undefined)
    setError(undefined)
    go()
  } : undefined, url => url.pathname !== "/people" || peopleTab(new URLSearchParams(url.search)) !== "services")

  async function decide(row: ServiceApplication, approve: boolean) {
    if (busy || row.requester === self || row.id !== review?.id || row.revision !== review.revision) return
    setBusy(true)
    setError(undefined)
    try {
      const action = approve ? "approve" : "reject"
      await portalJSON<Decision>(`/admin/api/service-account-requests/${encodeURIComponent(row.id)}/${action}`, {
        method: "POST",
        body: approve ? { revision: row.revision, groups } : { revision: row.revision },
        validate: r => r?.id === row.id && Number.isSafeInteger(r.revision) && r.revision > row.revision
          && (approve ? r.status === "approved" && !!r.account_id : r.status === "rejected"),
      })
      setGroups([])
      setReview(undefined)
      reload()
      window.dispatchEvent(new Event(PENDING_CHANGED))
    } catch (err) {
      setError(err)
    } finally {
      setBusy(false)
    }
  }

  return <section className="space-y-2" data-testid="sa-approvals">
    <Heading level={2}>{t("people.serviceApplications", requests.length)}</Heading>
    <ul className="divide-y rounded-lg border bg-card px-4">
      {requests.map(row => {
        const open = row.id === review?.id && row.revision === review.revision
        const name = names?.get(row.requester)
        return <li key={row.id} className="space-y-3 py-3">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="min-w-0">
              <p className="text-sm font-medium">{row.name}</p>
              <p className="text-xs text-muted-foreground">{name && name !== row.requester && name + " · "}{row.requester}</p>
            </div>
            {row.requester === self
              ? <p className="text-xs text-muted-foreground">{t("people.serviceSelfReview")}</p>
              : <Button type="button" variant="outline" size="sm" data-testid={"sa-review-request-" + row.id}
                disabled={busy} aria-expanded={open} onClick={() => {
                  if (!discard()) return
                  setReview(open ? undefined : row)
                  setGroups([])
                  setError(undefined)
                }}>
                {t(open ? "people.serviceCollapse" : "people.serviceReviewApplication")}
                <span className="sr-only"> {row.name}</span>
              </Button>}
          </div>
          {open && <div className="space-y-2">
            <p className="text-sm">{t("people.serviceApprovalHint")}</p>
            {options.length > 0 && <GroupTagPicker options={options} value={groups} onChange={setGroups}
              disabled={busy} ariaLabel={t("people.serviceGroupsLabel")} testId="sa-approval-groups"
              placeholder={t("people.groupPlaceholder")} addLabel={t("people.groupAdd")}
              searchPlaceholder={t("people.groupSearch")} emptyText={t("people.groupNoMatch")}
              removeLabel={label => t("people.removeGroup", label)} />}
            {!groups.length && <p className="text-xs text-muted-foreground">{t("people.serviceNoGrant")}</p>}
            {error != null && <PortalErrorView ref={focusWriteError} error={error} retry={() => { setError(undefined); reload() }}
              message={error instanceof PortalError && error.status === 409 ? t("people.serviceDecisionConflict") : undefined} />}
            <div className="flex flex-wrap justify-end gap-2">
              <Button type="button" size="sm" variant="outline" disabled={busy || error != null}
                data-testid={"sa-reject-request-" + row.id} onClick={() => decide(row, false)}>
                {t("people.serviceReject")}
              </Button>
              <Button type="button" size="sm" disabled={busy || error != null}
                data-testid={"sa-approve-request-" + row.id} onClick={() => decide(row, true)}>
                {t("people.serviceApprove")}
              </Button>
            </div>
          </div>}
        </li>
      })}
    </ul>
  </section>
}
