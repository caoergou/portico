import { FlaskConical, SquarePlay } from "lucide-react"

import { Button } from "@/components/ui/button"
import { callerText } from "@/components/service-account"
import { useI18n } from "@/i18n"
import { featureKey, isFeature } from "@/lib/features"
import { INLINE_LINK } from "@/lib/inline-link"
import { cn } from "@/lib/utils"
import { testsPath } from "../status/data"
import { isTest, type RequestList, type Trace } from "./data"

/** Requests of the console itself: a trial or a test. Any other request has a client to name. */
export const fromConsole = (row: Trace) => row.origin === "trial" || isTest(row)

/** What takes the place of the client in the list. The icon only repeats the word. */
export function Origin({ row }: { row: Trace }) {
  const { t } = useI18n()
  const [Icon, name] = isTest(row) ? [FlaskConical, t("request.admin_test")] : [SquarePlay, t("request.trial")]
  return <span className="text-foreground"><Icon aria-hidden className="me-1 inline size-3.5 align-text-bottom" />{name}</span>
}

/** The feature that a test was about. */
export function useTested() {
  const { t } = useI18n()
  return (row: Trace) => isTest(row) && isFeature(row.tested) ? t(featureKey(row.tested)) : ""
}

/** Says below the headline that a record is a trial or a test, and who ran a test. */
export function OriginLine({ row, names }: { row: Trace; names: Map<string, string> }) {
  const { t } = useI18n()
  const feature = useTested()(row)
  if (!fromConsole(row)) return null
  const kind = feature ? t("request.test_of_feature", feature) : t(row.tested === "route" ? "request.test_of_route" : "request.admin_test")
  return <p data-testid="request-kind" className="mt-1">
    {isTest(row) ? <>{kind} · {t("request.run_by", callerText(row, names, t))}</> : <Origin row={row} />}
  </p>
}

/** What a reader of a test needs to know, and the way to the other tests. */
export function TestNote({ row }: { row: Trace }) {
  const { t } = useI18n()
  if (!isTest(row)) return null
  return <p className="text-muted-foreground">{t("request.fixed_prompt")}{row.requested_model && <> <a href={testsPath({ model: row.requested_model })}
    className={cn(INLINE_LINK, "whitespace-nowrap")}>{t("request.all_tests")}</a></>}</p>
}

/** What the selection leaves out, with a way to show it. The gateway counts. */
export function LeftOut({ origin, data, bar, show }: {
  origin: string; data?: Pick<RequestList, "hidden_tests" | "unknown_origin">; bar?: boolean; show: (origin: string) => void
}) {
  const { t } = useI18n()
  const hidden = data?.hidden_tests ?? 0, unknown = data?.unknown_origin ?? 0
  // The button stays in place, so it keeps the focus.
  if (origin === "all" || (!origin && hidden)) {
    return <p data-testid="hidden-tests" className="flex flex-wrap items-center gap-x-2 text-muted-foreground tabular-nums">
      <span role="status">{origin ? t("traces.testsShown") : hidden === 1 ? t(bar ? "traces.testHiddenBar" : "traces.testHidden")
        : t(bar ? "traces.testsHiddenBar" : "traces.testsHidden", hidden.toLocaleString("en-US"))}</span>
      <Button type="button" variant="link" className="px-0" onClick={() => show(origin ? "" : "all")}>{t(origin ? "traces.hideTests" : "traces.showTests")}</Button>
    </p>
  }
  return unknown > 0 ? <p data-testid="unknown-origin" role="status" className="text-muted-foreground tabular-nums">
    {unknown === 1 ? t("traces.originUnknownOne") : t("traces.originUnknown", unknown.toLocaleString("en-US"))}
  </p> : null
}
