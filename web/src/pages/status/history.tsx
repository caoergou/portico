import { portalFetch, responseError } from "@/lib/portal"
import * as React from "react"
import { ChevronLeft, ChevronRight } from "lucide-react"

import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { Time, ZoneNote } from "@/components/time"
import { useI18n } from "@/i18n"
import { ApiError } from "../overview/api"
import { LINK } from "../overview/overview-data"
import { tracePath } from "./data"

const color = { cooldown: "bg-warning", credential_paused: "bg-destructive", healthy: "bg-success" }
const pageSize = 10

type Change = {
  id: number
  time: string
  name: string
  model: string
  state: keyof typeof color
  request_id?: string
}

type History = { as_of: string; truncated: boolean; events: Change[] }
type Answer =
  | { key: string; state: "error"; requestId: string }
  | { key: string; state: "ready" | "empty"; history: History }

function validHistory(data: unknown): data is History {
  if (!data || typeof data !== "object") return false
  const { as_of, events, truncated } = data as Partial<History>
  const timestamp = (value: unknown) => typeof value === "string" && Number.isFinite(Date.parse(value))
  return typeof truncated === "boolean" && timestamp(as_of) && Array.isArray(events) && events.every((row) =>
    Number.isSafeInteger(row?.id) && timestamp(row.time) && typeof row.state === "string" && Object.hasOwn(color, row.state)
    && typeof row.name === "string" && typeof row.model === "string"
    && (row.request_id === undefined || typeof row.request_id === "string"))
}

async function readHistory(signal: AbortSignal) {
  const res = await portalFetch("/admin/api/stats/health-history", {
    credentials: "same-origin", signal, headers: { Accept: "application/json" },
  })
  const data: unknown = res.ok ? await res.json().catch(() => null) : null
  if (!validHistory(data)) throw responseError(res)
  return data
}

// Status changes are read with the page and shown only when there are some.
export function useHealthHistory(refresh: number) {
  const [attempt, setAttempt] = React.useState(0)
  const [result, setResult] = React.useState<Answer | null>(null)
  const key = `${refresh}:${attempt}`
  const answer = result?.key === key ? result : null

  React.useEffect(() => {
    const ctrl = new AbortController()
    readHistory(ctrl.signal).then((history) => {
      if (ctrl.signal.aborted) return
      setResult({ key, state: history.events.length ? "ready" : "empty", history })
    }).catch((err: unknown) => {
      if (!ctrl.signal.aborted) setResult({ key, state: "error", requestId: err instanceof ApiError ? err.requestId : "" })
    })
    return () => ctrl.abort()
  }, [key])

  // A refresh keeps the last list on screen until the new one arrives.
  const shown = answer ?? (result?.state === "ready" ? result : null)
  const state = shown?.state ?? "loading"
  const reload = React.useCallback(() => setAttempt((n) => n + 1), [])
  return { answer: shown, state, reload }
}

function Changes({ history, accountNames }: { history: History; accountNames?: Map<string, string> }) {
  const { t } = useI18n()
  const [offset, setStart] = React.useState(0)
  const list = React.useRef<HTMLOListElement>(null)
  const total = history.events.length
  // A refresh can leave fewer pages than the one that was open.
  const start = Math.min(offset, Math.max(0, Math.ceil(total / pageSize) - 1) * pageSize)
  const end = Math.min(start + pageSize, total)
  function showPage(offset: number) {
    setStart(offset)
    list.current?.focus()
  }
  return (
    <>
      <div className="text-muted-foreground flex flex-wrap items-center gap-x-3 gap-y-1 py-2 text-xs tabular-nums empty:hidden">
        {history.truncated && <span className="text-warning" data-testid="health-history-cut">{t("history.cut", total)}</span>}
        {total > pageSize && (
          <div className="ml-auto flex items-center gap-1">
            <span aria-live="polite">{t("history.range", start + 1, end, total)}</span>
            <Button size="icon" variant="ghost" aria-label={t("history.prev")} data-testid="prev-health-history"
              disabled={!start} onClick={() => showPage(start - pageSize)}><ChevronLeft /></Button>
            <Button size="icon" variant="ghost" aria-label={t("history.next")} data-testid="next-health-history"
              disabled={end === total} onClick={() => showPage(end)}><ChevronRight /></Button>
          </div>
        )}
      </div>
      <ol ref={list} start={start + 1} tabIndex={-1} aria-label={t("history.title")}
        className="divide-y focus-visible:outline-2 focus-visible:outline-ring">
        {history.events.slice(start, end).map((row) => (
          <li key={row.id} data-health-state={row.state} className="grid grid-cols-2 items-center gap-x-3 gap-y-1 py-2 wrap-anywhere lg:grid-cols-4">
            <span className="flex items-center gap-1.5">
              <span className={`size-1.5 shrink-0 rounded-full ${color[row.state]}`} />
              {t(`history.${row.state}`)}
            </span>
            <Time form="list" value={row.time} className="text-muted-foreground text-right text-xs tabular-nums lg:text-left" />
            <span>{row.name || accountNames?.get(String(row.id)) || accountNames?.get(row.model) || t("status.account")}<span className="block font-mono text-xs">{row.model || t("status.unknown")}</span></span>
            {row.request_id ? (
              <a className={`${LINK} max-w-full justify-self-end font-mono text-xs wrap-anywhere`} href={tracePath(row.request_id)}>
                <span className="sr-only">{t("status.trace")} </span>{row.request_id}
              </a>
            ) : <span className="text-muted-foreground text-right text-xs">{t("history.no_request")}</span>}
          </li>
        ))}
      </ol>
    </>
  )
}

export function HealthHistory({ refresh, accountNames }: { refresh: number; accountNames?: Map<string, string> }) {
  const { t } = useI18n()
  const { answer, state, reload } = useHealthHistory(refresh)
  if (!answer || answer.state === "empty") return null
  return (
    <section data-testid="health-history" data-state={state} aria-label={t("history.title")} className="text-sm">
      <div className="flex flex-wrap items-baseline gap-x-2">
        <Heading level={2}>{t("history.title")}</Heading>
        {answer.state === "ready" && <span className="text-muted-foreground tabular-nums">{answer.history.events.length}</span>}
        <span className="text-muted-foreground text-xs">{t("history.window")}</span>
        {answer.state === "ready" && <ZoneNote at={answer.history.events.map((e) => e.time)} />}
      </div>
      {answer.state === "error" ? <div role="alert" className="space-y-2 py-3">
        <p>{t("history.failed")}</p>
        {answer.requestId && <p className="font-mono text-xs wrap-anywhere select-all">{t("shell.request_id", answer.requestId)}</p>}
        <Button variant="outline" data-testid="retry-health-history" onClick={reload}>{t("shell.retry")}</Button>
      </div> : <Changes history={answer.history} accountNames={accountNames} />}
    </section>
  )
}
