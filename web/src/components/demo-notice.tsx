import * as React from "react"
import { useI18n } from "@/i18n"
import { useTime } from "@/lib/time-zone"
import { chooseRole } from "@/lib/demo"
import { originMismatch, type PortalError } from "@/lib/portal"
import { PortalErrorView } from "./portal"
import { demoVersion } from "@/lib/demo-version"
import { selectOnArrow } from "@/lib/select-on-arrow"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { DemoRefusal, LocalDemoLink } from "./demo-reason"

export const DemoRole = React.createContext<boolean | undefined>(undefined)

export function DemoSwitch({ panel = false }: { panel?: boolean }) {
  const admin = React.useContext(DemoRole)
  const { t } = useI18n()
  const { zone } = useTime()
  const [busy, setBusy] = React.useState(false)
  const [error, setError] = React.useState<PortalError | true>()
  if (!demoVersion || admin === undefined) return null
  const current = admin ? "admin" : "member"
  function select(role: string) {
    if (!role || busy || role === current) return
    setBusy(true)
    setError(undefined)
    chooseRole(role === "admin", location.pathname + location.search, zone).catch(reason => {
      setError(originMismatch(reason) ? reason : true)
      setBusy(false)
    })
  }
  return <div className={panel ? "shrink-0 px-4 pt-3" : undefined}>
    <div className="flex items-center gap-2 text-xs whitespace-nowrap">
      {t("demo.view")}
      <ToggleGroup type="single" size="sm" variant="outline" value={current} aria-label={t("demo.view")}
        onValueChange={select} onKeyDown={event => {
          if (event.key.startsWith("Arrow")) event.stopPropagation()
          selectOnArrow(event.currentTarget, ["member", "admin"], current, event.key, select)
        }}>
        <ToggleGroupItem value="member">{t("shell.member_role")}</ToggleGroupItem>
        <ToggleGroupItem value="admin">{t("demo.admin")}</ToggleGroupItem>
      </ToggleGroup>
    </div>
    {originMismatch(error) ? <PortalErrorView error={error} /> : error && <p role="alert" className="text-sm text-destructive">{t("shell.error_title")}</p>}
  </div>
}

export function DemoNotice() {
  const { t } = useI18n()
  const text = <>{t("demo.notice")} <span className="whitespace-nowrap font-mono">{demoVersion}</span>{" "}<LocalDemoLink /></>
  return <aside aria-label={t("demo.short")} className="flex shrink-0 flex-wrap items-center justify-between gap-1 border-b bg-muted px-2 py-1 text-xs md:px-4">
    <div className="hidden md:block md:flex-1">{text}</div>
    {/* Every page of a phone keeps one line; the sign-in page shows the whole text first. */}
    <details className="min-w-0 flex-1 open:basis-full md:hidden">
      <summary className="cursor-pointer py-1.5">{t("demo.brief")}</summary>
      {text}
    </details>
    <DemoSwitch />
    <DemoRefusal />
  </aside>
}
