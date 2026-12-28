import * as React from "react"
import { Check, Circle, CircleCheck, CircleHelp, CircleX } from "lucide-react"

import { SessionContext, useLastGood, usePortal } from "@/lib/portal"
import { validVerdict, type HealthVerdict } from "../status/health"
import {
  firstRequestPath, guideHidden, guideOpen, startupState, validFirstRequest, type FirstRequest, type Step,
} from "./data"

type Health = { health_verdict?: HealthVerdict }
type Models = { price_block_reason?: string; price_blocked?: boolean; models: { availability: string }[] }
const validHealth = (data: Health) => !!data
const validModels = (data: Models) => Array.isArray(data?.models) && (data.price_blocked === undefined || typeof data.price_blocked === "boolean") && data.models.every(m => typeof m?.availability === "string")

/** The three steps of the first run, read once for every page that shows them. */
export function useStartup(active = true) {
  // The shell already knows whose preference to read. A hidden guide
  // only needs the opening check, never provider or model details.
  const session = React.useContext(SessionContext)
  const me = session?.snapshot("/portal/api/me")?.data?.value as { guide_preference?: string } | undefined
  const preference = me?.guide_preference
  const skipped = guideHidden({ preference })
  const first = usePortal<FirstRequest>(active ? firstRequestPath : null, 0, validFirstRequest)
  const request = useLastGood(first)
  const details = active && !skipped && !!request && (request.guide_open === undefined || guideOpen(request))
  const health = usePortal<Health>(details ? "/admin/api/channels" : null, 0, validHealth)
  const catalog = usePortal<Models>(details ? "/portal/api/models" : null, 0, validModels)
  // A repeated read keeps what it showed until the new answer is here.
  const answers = [useLastGood(health), useLastGood(catalog), request] as const
  const reads = [health, catalog, first]
  const verdict = answers[0]?.health_verdict
  const steps: Step[] = startupState(validVerdict(verdict) ? verdict!.providers : undefined, answers[1]?.models, request, answers[1]?.price_block_reason ?? answers[1]?.price_blocked)
  const { reload: a } = health, { reload: b } = catalog, { reload: c } = first
  return {
    steps, request, checking: first.loading, hiddenPreference: skipped ? preference : undefined,
    loading: active && reads.some((read, i) => read.loading && !answers[i]),
    error: reads.find(read => read.error)?.error ?? null,
    reload: () => reads.forEach(read => read.error && read.reload()),
    refresh: React.useCallback(() => { a(); b(); c() }, [a, b, c]),
  }
}

/** A shape and a word for each state, so that it does not depend on color. */
export const stepMarks = {
  configured: { icon: CircleCheck, text: "setup.configured", color: "text-muted-foreground" },
  done: { icon: Check, text: "setup.state.done", color: "text-success" },
  todo: { icon: Circle, text: "setup.state.todo", color: "text-muted-foreground" },
  failed: { icon: CircleX, text: "setup.state.failed", color: "text-destructive" },
  unchecked: { icon: CircleHelp, text: "setup.state.unchecked", color: "text-warning" },
} as const
