import { demoVersion } from "@/lib/demo-version"
import * as React from "react"
import { ArrowRight } from "lucide-react"

import { Heading } from "@/components/heading"
import { PortalErrorView } from "@/components/portal"
import { Button } from "@/components/ui/button"
import { Card, CardContent, CardDescription, CardHeader, CardTitle } from "@/components/ui/card"
import { Skeleton } from "@/components/ui/skeleton"
import { useI18n } from "@/i18n"
import { STATUS_LINE } from "../overview/overview-data"
import { guideHidden, guideOpen, hideStartup, restoreStartup, inFirstRun, markStartup, startupExtras } from "./data"
import { stepMarks, useStartup } from "./steps"

/** finished says that this visit of the page already saw all steps done;
 * onFinish says whether there is a finished guide to keep for it. */
export function StartupGuide({ finished, onFinish }: { finished?: boolean; onFinish?: (keep: boolean) => void }) {
  const { t } = useI18n()
  const { steps, request, checking, hiddenPreference, loading, error, reload, refresh } = useStartup()
  const next = loading ? -1 : steps.findIndex(step => step.state !== "done")
  const [dismissed, setDismissed] = React.useState<boolean>()
  const hidden = dismissed ?? (!!hiddenPreference || guideHidden(request))
  const restore = !checking && !error && request?.guide_open ? hiddenPreference ?? request.preference : undefined
  const closed = !!request && !guideOpen(request)
  const complete = !loading && (closed || next === -1)
  const [opened, setOpened] = React.useState(false)
  const reopening = dismissed === false && !opened && checking
  const open = !hidden && !reopening && !loading && !error && !closed && next !== -1
  const [marked] = React.useState(() => !!finished || inFirstRun())
  if (open && !opened) setOpened(true)
  // A guide that nobody worked with does not show up only to say that all is done.
  // A client answer proves the setup worked at that moment. Current health
  // can change independently, so do not present stale step details as current.
  const answered = closed && request?.answered && (opened || finished)
  const keep = !hidden && (answered || (next === -1 && marked && request?.guide_open === undefined))
  React.useEffect(() => { if (open) markStartup(true) }, [open])
  React.useEffect(() => {
    if (hidden && (checking || restore)) return
    if (!complete && !hidden) return
    markStartup(false)
    onFinish?.(keep)
  }, [checking, complete, hidden, keep, onFinish, restore])
  // A client sends its request outside the browser; read again on the way back.
  const lastRefresh = React.useRef(0)
  React.useEffect(() => {
    if (demoVersion || !open) return
    let timer: number | undefined
    const again = () => {
      if (document.visibilityState === "hidden" || timer !== undefined) return
      const wait = lastRefresh.current + 30000 - Date.now()
      if (wait > 0) {
        timer = window.setTimeout(() => {
          timer = undefined
          again()
        }, wait)
        return
      }
      lastRefresh.current = Date.now()
      refresh()
    }
    window.addEventListener("focus", again)
    document.addEventListener("visibilitychange", again)
    return () => {
      window.clearTimeout(timer)
      window.removeEventListener("focus", again)
      document.removeEventListener("visibilitychange", again)
    }
  }, [open, refresh])
  // After a return from a step, the keyboard goes on with the next one.
  const link = React.useRef<HTMLAnchorElement>(null)
  const focused = React.useRef(false)
  React.useEffect(() => {
    if (focused.current || !open || !inFirstRun()) return
    focused.current = true
    const at = document.activeElement
    if (!at || at === document.body || at.id === "main" || (dismissed === false && at.id === STATUS_LINE)) link.current?.focus()
  }, [dismissed, next, open])
  if (hidden && restore && onFinish) return (
    <Button variant="link" className="self-start px-0" onClick={() => {
      document.getElementById(STATUS_LINE)?.focus()
      restoreStartup(restore)
      focused.current = false
      setOpened(false)
      setDismissed(false)
      refresh()
    }}>{t("setup.showGuide")}</Button>
  )
  if (hidden || reopening || (complete && !keep) || (loading && !request)) return null
  if (!request && error) return opened || dismissed === false ? <PortalErrorView error={error} retry={reload} /> : null
  return (
    <Card data-testid="startup-steps" aria-busy={loading}>
      <CardHeader>
        <div className="flex items-center justify-between gap-2">
          <CardTitle>{t("setup.firstRequest")}</CardTitle>
          {(request?.preference || complete) && <Button variant="ghost" onClick={() => {
            if (!complete && request?.preference) hideStartup(request.preference)
            document.getElementById(STATUS_LINE)?.focus()
            setDismissed(true)
          }}>{t("setup.hideGuide")}</Button>}
        </div>
        <CardDescription aria-live="polite">
          {loading ? <Skeleton className="h-4 w-24" /> : t("setup.progress", answered ? 3 : steps.filter(step => step.state === "done").length)}
        </CardDescription>
      </CardHeader>
      <CardContent className="space-y-4">
        {!answered && <ol className="grid gap-4 lg:grid-cols-3">
          {steps.map(({ label, href, state, reason }, index) => {
            const configured = reason?.key === "setup.reason.configured" || reason?.key === "setup.reason.untested"
            const { icon: Icon, color, text } = stepMarks[configured ? "configured" : state]
            return <li key={label} className="flex flex-col gap-1.5">
              {loading ? <Skeleton className="h-4 w-16" /> :
                <p className={"flex items-center gap-1.5 text-xs " + color}><Icon aria-hidden="true" className="size-4 shrink-0" />{t(text)}</p>}
              <Button asChild variant={next === index ? "default" : "outline"}
                className="h-auto min-h-11 w-full justify-start py-2 whitespace-normal wrap-anywhere">
                <a ref={next === index ? link : undefined} href={href} aria-current={next === index ? "step" : undefined}>
                  <span className="shrink-0 whitespace-nowrap">{index + 1}.</span>{t(label)}<ArrowRight className="ml-auto" />
                </a>
              </Button>
              {!loading && reason && <p className="text-xs text-muted-foreground wrap-anywhere">{t(reason.key, reason.name ?? "")}</p>}
            </li>
          })}
        </ol>}
        {!answered && error && <PortalErrorView error={error} retry={reload} />}
        <div className="space-y-1 border-t pt-3">
          <Heading level={3}>{t("setup.optional")}</Heading>
          <ul className="flex flex-wrap gap-x-4 text-sm">
            {startupExtras.map(({ label, href }) => <li key={label}>
              <a href={href} className="inline-flex min-h-6 items-center text-primary underline-offset-4 hover:underline max-md:min-h-11">{t(label)}</a>
            </li>)}
          </ul>
        </div>
      </CardContent>
    </Card>
  )
}
