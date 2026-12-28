import { PortalErrorView } from "@/components/portal"
import { useI18n } from "@/i18n"
import { usePortal } from "@/lib/portal"
import { memberStep, receiptOf } from "../sessions/entry"
import type { Step } from "../sessions/data"
import { validRecent, type Usage } from "./data"
import { Details } from "./requests"

/** One step of a task. The task has its cost and its result; the tokens, the key
 * and how the cost adds up are in the record of the request, which is read by its ID.
 * The time of the step spares the gateway the rest of the member's history. */
export function StepDetails({ step, admin }: { step: Step; admin?: boolean }) {
  const { t } = useI18n()
  const at = Date.parse(step.at)
  const query = new URLSearchParams({ request_id: step.request_id, from: new Date(at).toISOString(), to: new Date(at + 1000).toISOString() })
  const { data, loading, error, reload } = usePortal<Usage>("/portal/api/usage?" + query, 0, validRecent)
  return <>
    <Details embedded admin={admin} {...memberStep(step, data?.recent, t)} />
    {loading ? <p role="status" className="py-3 text-muted-foreground">{t("usage.step_reading")}</p>
      : !receiptOf(step, data?.recent) && <PortalErrorView error={error} retry={reload} message={t("usage.step_incomplete")} />}
  </>
}
