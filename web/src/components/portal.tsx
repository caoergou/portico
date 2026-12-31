import * as React from "react"
import { ArrowLeftIcon, ChevronLeftIcon, ChevronRightIcon, SearchIcon } from "lucide-react"

import { CopyName } from "@/components/copy-id"
import { Heading } from "@/components/heading"
import { RefreshButton, type Refresh } from "@/components/refresh-button"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import { Input } from "@/components/ui/input"
import { Skeleton } from "@/components/ui/skeleton"
import { useI18n } from "@/i18n"
import { DemoReason } from "./demo-reason"
import { demoMessage, originMismatch, PortalError, requestId } from "@/lib/portal"
import { cn } from "@/lib/utils"

export const PortalMobileSlot = React.createContext<React.ReactNode>(null)

export type PageBackLink = { href: string; label: string; onClick?: () => void }

type PageProps = {
  back?: PageBackLink
  title: string
  /** Stands right behind the title and acts on it, such as the icon that copies it. */
  titleCopy?: string // the name in the title, with an icon to copy it
  status?: React.ReactNode
  /** Reads the page again. The header draws the button before the actions. */
  refresh?: Refresh | false
  actions?: React.ReactNode
  testId?: string
  description?: string
  state?: string
  children: React.ReactNode
} & Pick<React.ComponentProps<"div">, "ref" | "onFocusCapture" | "onBlurCapture">

export function PortalPage({ title, titleCopy, back, status, refresh, actions, testId, description, state, children, ...rest }: PageProps) {
  const mobileSlot = React.useContext(PortalMobileSlot)
  const heading = <Heading level={1} className="min-w-0 wrap-anywhere">{title}</Heading>
  // A page with a back link stacks its status and actions on their own phone rows; other pages keep them beside the title when they fit.
  const stackRows = !!back
  return (
    <div data-testid={testId} data-state={state} className="h-full min-w-0 overflow-auto scrollbar-gutter-stable text-sm" {...rest}>
      <header className="sticky top-0 z-20 border-b bg-background px-4 py-3 max-sm:py-2 lg:px-6">
        <div className="flex min-h-9 w-full max-w-280 flex-wrap items-center gap-3 max-md:gap-x-2 max-sm:gap-x-0.5! max-sm:gap-y-1">
          {/* On a phone the wrappers step aside: the back link is an icon and shares the first row with the title and refresh, the status follows, and the actions take the last row. */}
          <div className={cn("flex min-w-0 flex-auto items-center gap-3 max-md:gap-x-2 max-sm:contents", back && "flex-wrap")}>
            <div className="me-auto flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1 max-sm:contents">
              {mobileSlot}
              {back && <Button variant="link" className="px-0 max-sm:order-2 max-sm:w-11 max-sm:shrink-0 max-sm:justify-center" asChild>
                <a href={back.href} onClick={back.onClick ? (event => {
                  if (event.button !== 0 || event.ctrlKey || event.metaKey || event.shiftKey || event.altKey) return
                  event.preventDefault()
                  back.onClick!()
                }) : undefined}><ArrowLeftIcon /><span className="max-sm:sr-only">{back.label}</span></a>
              </Button>}
              <div className={cn("min-w-0 max-sm:order-3 max-sm:grow", stackRows && "max-sm:basis-0")}>
                {titleCopy ? <CopyName key={titleCopy} name={titleCopy} size="icon">{heading}</CopyName> : heading}
              </div>
              {status && <div className={cn("text-xs text-muted-foreground max-sm:order-5 max-sm:min-w-0", stackRows && "max-sm:basis-full")}>{status}</div>}
            </div>
            {refresh && <RefreshButton {...refresh} last={!actions} className="max-sm:order-4 max-sm:mx-0" />}
          </div>
          {actions && <div className={cn("flex min-w-0 flex-wrap items-center gap-2 max-sm:order-6", stackRows && "max-sm:basis-full", "[&>[data-variant=ghost]:last-child]:-me-2.5")}>{actions}</div>}
        </div>
      </header>
      <div className="min-w-0 px-4 py-5 lg:px-6">
        <div className="w-full max-w-280 min-w-0">
          {description && <p className="mb-4 text-muted-foreground">{description}</p>}
          {children}
        </div>
      </div>
    </div>
  )
}

export type PortalTabItem = {
  id: string
  label: string
  count?: number | string
  badge?: React.ReactNode
}

export function PortalTabs({
  tabs,
  active,
  onChange,
  label,
  className,
  fitOnPhone,
}: {
  tabs: readonly PortalTabItem[]
  active: string
  onChange: (id: string) => void
  label: string
  className?: string
  fitOnPhone?: boolean
}) {
  const tabRefs = React.useRef<(HTMLButtonElement | null)[]>([])
  // One Tab key press leaves the list from any tab; coming back lands on the open one.
  const [focused, setFocused] = React.useState<string>()
  const stop = [focused, active].find((id) => tabs.some((tab) => tab.id === id)) ?? tabs[0]?.id
  function onKeyDown(e: React.KeyboardEvent<HTMLDivElement>) {
    if (tabs.length === 0 || e.defaultPrevented || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return
    const target = e.target as HTMLButtonElement
    const focusedIndex = tabRefs.current.indexOf(target)
    const activeIndex = tabs.findIndex((tab) => tab.id === active)
    const currentIndex = focusedIndex >= 0 ? focusedIndex : Math.max(0, activeIndex)
    let nextIndex = -1
    if (e.key === "ArrowRight") nextIndex = (currentIndex + 1) % tabs.length
    else if (e.key === "ArrowLeft") nextIndex = (currentIndex - 1 + tabs.length) % tabs.length
    else if (e.key === "Home") nextIndex = 0
    else if (e.key === "End") nextIndex = tabs.length - 1
    if (nextIndex < 0) return
    e.preventDefault()
    const nextTab = tabRefs.current[nextIndex]
    nextTab?.focus()
    nextTab?.scrollIntoView?.({ block: "nearest", inline: "nearest" })
  }
  return (
    <div className={cn("mb-5 border-b", className)}>
      <div
        role="tablist"
        aria-label={label}
        onKeyDown={onKeyDown}
        onBlur={(e) => { if (!tabRefs.current.some((tab) => tab && tab === e.relatedTarget)) setFocused(undefined) }}
        className={cn("-mb-px flex flex-nowrap items-center gap-x-5 overflow-x-auto", fitOnPhone && "max-md:gap-x-3 max-md:items-stretch")}
      >
        {tabs.map((tab, index) => {
          return (
            <button
              key={tab.id}
              ref={(el) => { tabRefs.current[index] = el }}
              type="button"
              role="tab"
              aria-selected={tab.id === active}
              tabIndex={tab.id === stop ? 0 : -1}
              onFocus={() => setFocused(tab.id)}
              data-tab={tab.id}
              onClick={() => onChange(tab.id)}
              className={cn(
                "inline-flex min-h-9 shrink-0 whitespace-nowrap cursor-pointer items-center gap-1.5 border-b-2 py-2 text-sm transition-colors duration-150 focus-visible:ring-2 focus-visible:ring-ring focus-visible:outline-hidden max-md:min-h-11",
                fitOnPhone && "max-md:min-w-0 max-md:shrink max-md:flex-wrap max-md:content-center max-md:justify-center max-md:gap-y-0.5 max-md:whitespace-normal max-md:text-balance max-md:wrap-anywhere",
                tab.id === active
                  ? "border-primary font-semibold text-foreground"
                  : "border-transparent text-muted-foreground hover:border-border hover:text-foreground",
              )}
            >
              <span>{tab.label}</span>
              {tab.count !== undefined && (
                <Badge variant={tab.id === active ? "secondary" : "outline"} className="px-1.5 py-0 text-xs tabular-nums">
                  {tab.count}
                </Badge>
              )}
              {tab.badge}
            </button>
          )
        })}
      </div>
    </div>
  )
}

export type StatStripItem = {
  label: React.ReactNode
  value: React.ReactNode
  sub?: React.ReactNode
}

/** `aboveList` keeps the figures low on a phone, so that the list below starts on the first
 * screen: three share a row and a fourth is one line of text. */
export function StatStrip({ items, className, aboveList }: { items: readonly StatStripItem[]; className?: string; aboveList?: boolean }) {
  return (
    <dl
      className={cn(
        "grid grid-cols-2 divide-border overflow-hidden rounded-lg border bg-card lg:grid-cols-4 lg:divide-x",
        items.length === 3 && "grid-cols-1 sm:grid-cols-3 lg:grid-cols-3",
        aboveList && "max-md:grid-cols-3",
        className,
      )}
    >
      {items.map((item, idx) => {
        const hasBottomBorder = items.length === 3
          ? idx < items.length - 1
          : idx < items.length - (items.length % 2 === 0 ? 2 : 1)
        return (
          <div
            key={idx}
            className={cn(
              "min-w-0 px-4 py-3.5",
              hasBottomBorder && (items.length === 3 ? "border-b md:border-b-0" : "border-b lg:border-b-0"),
              aboveList && "max-md:border-b-0 max-md:px-3 max-md:py-2.5",
              aboveList && idx > 2 && "max-md:col-span-3 max-md:flex max-md:flex-wrap max-md:items-baseline max-md:gap-x-2 max-md:border-t max-md:py-1.5 max-md:*:mt-0",
            )}
          >
            <dt className="text-xs text-muted-foreground">{item.label}</dt>
            <dd className="mt-1 text-lg font-semibold tabular-nums wrap-anywhere">{item.value}</dd>
            {item.sub && <div className={cn("mt-0.5 text-xs text-muted-foreground", aboveList && idx > 2 && "max-md:contents")}>{item.sub}</div>}
          </div>
        )
      })}
    </dl>
  )
}

/** A local, indeterminate progress bar. The containing region owns aria-busy. */
export function PortalRefreshing() {
  const { t } = useI18n()
  return (
    <div role="progressbar" aria-label={t("shell.loading")}
      className="pointer-events-none absolute inset-x-0 top-0 h-0.5 animate-pulse bg-primary" />
  )
}

export function PortalLoading() {
  const { t } = useI18n()
  return (
    <div className="space-y-3 py-3" aria-busy="true" aria-label={t("shell.loading")} data-state="loading">
      <Skeleton className="h-4 w-1/3" />
      {[1, 2, 3].map((id) => <Skeleton key={id} className="h-10" />)}
    </div>
  )
}

/** What the gateway's answer means, in one sentence. */
export function errorKey(error: unknown) {
  const status = error instanceof PortalError ? error.status : 0
  return status === 409 ? "portal.conflict" : status === 403 ? "portal.forbidden" : status === 401 ? "portal.expired" : "portal.error"
}

/** Submitting can disable the focused button. Leave any subsequent user focus alone. */
export function focusWriteError(node: HTMLDivElement | null) {
  if (!node) return
  const active = document.activeElement
  if (!active || active === document.body || active.getAttribute("role") === "dialog" || active.matches(":disabled")) node.focus()
}

function PublicAddress({ origin }: { origin?: string }) {
  const { t } = useI18n()
  return <>
    <p className="text-destructive">{t(origin ? "portal.originMismatch" : "portal.checkAddress")}</p>
    {origin && (origin.startsWith("https://")
      ? <a className="inline-flex max-w-full items-center wrap-anywhere text-primary underline underline-offset-4 max-sm:min-h-11"
          href={origin} rel="noreferrer">{origin}</a>
      : <p className="wrap-anywhere">{origin}</p>)}
  </>
}

export function PortalErrorView({ error, retry, message, ref }: { error: unknown; retry?: () => void; message?: string; ref?: React.Ref<HTMLDivElement> }) {
  const { t } = useI18n()
  const id = requestId(error)
  const reason = error instanceof PortalError ? demoMessage(error.code) : undefined
  return (
    <div ref={ref} tabIndex={ref ? -1 : undefined} role="alert" data-state="error" className="flex flex-wrap items-center gap-3 py-3 text-sm outline-none">
      <div className="min-w-0 space-y-1">
        {originMismatch(error) ? <PublicAddress origin={error.detail?.expectedOrigin} />
          : <p className="text-destructive">{reason ? <DemoReason message={reason} /> : message ?? t(errorKey(error))}</p>}
        {id && <p className="font-mono text-xs wrap-anywhere text-muted-foreground">{t("shell.request_id", id)}</p>}
      </div>
      {!reason && retry && <Button type="button" variant="outline" onClick={retry}>{t("shell.retry")}</Button>}
    </div>
  )
}

export function PortalEmpty({
  icon,
  title,
  description,
  testId,
  centered,
  className,
  children,
}: {
  icon?: React.ReactNode
  title: string
  description?: string
  testId?: string
  centered?: boolean
  className?: string
  children?: React.ReactNode
}) {
  if (centered || icon || description) {
    return (
      <div
        data-testid={testId}
        data-state="empty"
        className={cn("flex flex-col items-center gap-2 py-12 text-center", className)}
      >
        {icon}
        <p className="text-base font-semibold text-foreground">{title}</p>
        {description && <p className="max-w-md text-sm text-muted-foreground">{description}</p>}
        {children}
      </div>
    )
  }
  return (
    <div data-testid={testId} data-state="empty" className={cn("flex flex-wrap items-center gap-3 py-6 text-sm", className)}>
      <p className="text-muted-foreground">{title}</p>
      {children}
    </div>
  )
}

/** An empty list's reset button disappears. Keep keyboard users at the filters
 * without opening the on-screen keyboard after a tap. */
export function useSearchReset(reset: () => void) {
  const searchRef = React.useRef<HTMLInputElement>(null)
  function clear(event: React.MouseEvent<HTMLButtonElement>) {
    if (event.detail === 0) searchRef.current?.focus()
    reset()
  }
  return { searchRef, clear }
}

/** `fill` lets the box take the width that its row or grid column leaves. */
export function SearchBox({ value, onChange, label, fill = false, inputRef }: {
  value: string; onChange: (value: string) => void; label: string; fill?: boolean; inputRef?: React.RefObject<HTMLInputElement | null>
}) {
  const local = React.useRef<HTMLInputElement>(null)
  const ref = inputRef ?? local
  React.useEffect(() => {
    function focus(e: KeyboardEvent) {
      if (e.key !== "/" || e.defaultPrevented || e.metaKey || e.ctrlKey || e.altKey) return
      if (e.target instanceof Element && e.target.closest("input,textarea,select,[contenteditable=true]")) return
      const el = ref.current
      if (!el || !el.getClientRects().length || el.closest('[aria-hidden="true"],[inert]')) return
      const dialog = document.querySelector('[role="dialog"][data-state="open"]')
      if (dialog && !dialog.contains(el)) return
      e.preventDefault()
      el.focus()
      el.select()
    }
    document.addEventListener("keydown", focus)
    return () => document.removeEventListener("keydown", focus)
  }, [ref])
  return (
    <label className={cn("relative block min-w-0 grow", !fill && "md:max-w-sm")}>
      <SearchIcon className="pointer-events-none absolute start-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground" />
      <Input type="search" className="ps-9" aria-label={label} placeholder={label}
        ref={ref} value={value} onChange={(e) => onChange(e.currentTarget.value)} />
    </label>
  )
}

type Pages = { page: number; total: number; size: number; onPage: (page: number) => void }

export function Pager({ page, total, size, onPage }: Pages) {
  const { t } = useI18n()
  if (total <= size || size <= 0) return null
  const start = page * size
  return (
    <nav aria-label={t("portal.pager")} className="flex flex-wrap items-center justify-end gap-2 py-3 text-sm tabular-nums">
      <span className="text-muted-foreground">{t("portal.range", start + 1, Math.min(start + size, total), total)}</span>
      <Button type="button" variant="outline" size="icon" disabled={!page}
        onClick={() => onPage(page - 1)} aria-label={t("portal.previous")}><ChevronLeftIcon /></Button>
      <Button type="button" variant="outline" size="icon" disabled={start + size >= total}
        onClick={() => onPage(page + 1)} aria-label={t("portal.next")}><ChevronRightIcon /></Button>
    </nav>
  )
}
