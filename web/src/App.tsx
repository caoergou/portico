import { DemoNotice, DemoRole } from "@/components/demo-notice"
import { cliAvailable, useCliManifest } from "@/lib/cli-manifest"
import { demoVersion } from "@/lib/demo-version"
import { originMismatch, SessionContext, setPortalKey, usePortal, useSessionReads } from "@/lib/portal"
import * as React from "react"
import { ChevronDownIcon, ChevronsUpDownIcon, ClockIcon, LanguagesIcon, MoonIcon, SunIcon } from "lucide-react"
import { cn } from "cn"

import { Heading } from "@/components/heading"
import { sameAddress } from "@/components/side-panel"
import { CommandButton, Commands } from "@/components/command"
import { PortalErrorView, PortalMobileSlot } from "@/components/portal"
import { RouteErrorBoundary } from "@/components/route-error"
import { Badge } from "@/components/ui/badge"
import { Button } from "@/components/ui/button"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuLabel,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/components/ui/dropdown-menu"
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarGroupContent,
  SidebarGroupLabel,
  SidebarHeader,
  SidebarInset,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarProvider,
  SidebarTrigger,
  useSidebar,
} from "@/components/ui/sidebar"
import { Skeleton } from "@/components/ui/skeleton"
import { useIsShort } from "@/hooks/use-mobile"
import { followingLocale, useI18n } from "@/i18n"
import {
  canOpen,
  canonicalPath,
  defaultPage,
  isCliLogin,
  locationToHash,
  navSections,
  pageForPath,
  pathFor,
  sidebarPage,
  type NavSection,
  type PageDef,
} from "@/lib/routes"
import { PERSONAL_NAV_KEY, readPref, writePref } from "@/lib/prefs"
import { canAdminister, consumeSignInReturn, landing, loadSession, safeReturn, SessionError, signInURL, signOut, type Me } from "@/lib/session"
import { useTheme } from "@/lib/theme"
import { UTC } from "@/lib/time"
import { useTime } from "@/lib/time-zone"
import { leavePage } from "@/lib/use-page-leave"
import { PAGE_COMPONENTS } from "@/pages"
import { formatCount, PENDING_CHANGED, PENDING_URL, pendingCount, validPending, type Pending } from "@/lib/pending"


const SignIn = React.lazy(() => import("./pages/signin"))
const CliLogin = React.lazy(() => import("./pages/cli-login"))

type Loc = { pathname: string; search: string }
function here(): Loc {
  const { pathname, search } = window.location
  const canonical = canonicalPath(pathname, search)
  if (canonical !== pathname + search) window.history.replaceState(null, "", canonical)
  return { pathname: window.location.pathname, search }
}

type State = { kind: "signin"; next: string } | { kind: "loading" } | { kind: "error"; requestId: string; denied?: boolean; unavailable?: boolean } | { kind: "ready"; me: Me }

export function App() {
  const { t, locale } = useI18n()
  const [state, setState] = React.useState<State>({ kind: "loading" })
  const [loc, setLoc] = React.useState<Loc>(here)
  const [attempt, setAttempt] = React.useState(0)

  React.useEffect(() => {
    const ctrl = new AbortController()
    loadSession(ctrl.signal).then(
      ({ state, replace }) => {
        if (ctrl.signal.aborted) return
        if (replace !== null) {
          window.history.replaceState(null, "", replace)
          setLoc(here())
        }
        setState(state)
      },
      (err: unknown) => {
        if (ctrl.signal.aborted) return
        setState({
          kind: "error",
          requestId: err instanceof SessionError ? err.requestId : "",
          unavailable: err instanceof SessionError && err.status === 503,
        })
      },
    )
    return () => ctrl.abort()
  }, [attempt])

  const navigate = React.useCallback((to: string, replace = false) => {
    // The entry and its state stay, also when only the parameter order differs.
    const at = new URL(window.location.pathname + window.location.search, window.location.origin)
    if (sameAddress(new URL(to, at).href, at.href)) return
    const go = () => {
      window.history[replace ? "replaceState" : "pushState"](null, "", to)
      setLoc(here())
    }
    // A replaced address is a step of the shell and is never held up.
    if (replace) go()
    else leavePage(to, go)
  }, [])

  React.useEffect(() => {
    const onPop = (event: PopStateEvent) => {
      // Ask before React unmounts a page with unsaved data. Programmatic
      // navigation (including session rejection) must never be blocked.
      if (event.isTrusted && !window.dispatchEvent(new Event("tollarch:before-popstate", { cancelable: true }))) return
      setLoc(here())
    }
    // Preserve in-memory authentication and browser history on internal links.
    const onClick = (event: MouseEvent) => {
      if (event.defaultPrevented || event.button !== 0 || event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return
      const link = event.target instanceof Element ? event.target.closest("a[href]") : null
      if (!(link instanceof HTMLAnchorElement) || link.target || link.hasAttribute("download") || link.hash) return
      if (link.origin !== window.location.origin || !pageForPath(link.pathname)) return
      event.preventDefault()
      navigate(link.pathname + link.search)
    }
    document.addEventListener("click", onClick)
    window.addEventListener("popstate", onPop)
    return () => {
      document.removeEventListener("click", onClick)
      window.removeEventListener("popstate", onPop)
    }
  }, [navigate])

  // Drop the entire shell, including open dialogs and private component state.
  // Retry rechecks the server verdict before mounting any privileged page.
  const rejectSession = React.useCallback((error: SessionError) => {
    if (error.status === 401) {
      setPortalKey("")
      const next = safeReturn(window.location.pathname + window.location.search)
      navigate(signInURL(next), true)
      setState({ kind: "signin", next })
    } else {
      setState({ kind: "error", requestId: error.requestId, denied: error.status === 403 })
    }
  }, [navigate])
  const reads = useSessionReads(state.kind === "ready" ? state.me : null, rejectSession)
  const admin = state.kind === "ready" && canAdminister(state.me)
  const cliLogin = isCliLogin(loc.pathname)
  const requested = pageForPath(loc.pathname)
  const page = state.kind === "ready" && requested && canOpen(requested, admin) ? requested : defaultPage(admin)

  const search = page === requested ? loc.search : ""
  // An unknown path, "/" or a page the role cannot open shows the default page.
  React.useEffect(() => {
    if (state.kind === "ready" && !cliLogin && page !== requested) window.history.replaceState(null, "", pathFor(page.id))
  }, [state.kind, cliLogin, page, requested])

  const current = sidebarPage(page)
  const title = t(`nav.${current.id}`)
  React.useEffect(() => {
    if (!cliLogin) document.title = `${title} · Tollarch`
  }, [title, state.kind, cliLogin])

  if (state.kind === "signin") {
    return (
      <React.Suspense fallback={<Skeleton className="m-6 h-8 w-48" />}>
        <SignIn next={state.next} onSignedIn={async (me, signal) => {
          const start = await landing(me, state.next, signal)
          if (signal.aborted) return
          consumeSignInReturn()
          navigate(start, true)
          setState({ kind: "ready", me })
        }} />
      </React.Suspense>
    )
  }
  if (state.kind === "loading") {
    return (
      <div className="flex h-svh flex-col gap-3 p-6" aria-busy="true" aria-label={t("shell.loading")}>
        <Skeleton className="h-6 w-40" />
        <Skeleton className="h-4 w-72" />
      </div>
    )
  }
  if (state.kind === "error") {
    return (
      <main id="main" className="flex h-svh flex-col items-start gap-3 p-6">
        <Heading level={1}>{t(state.denied ? "portal.forbidden" : "shell.error_title")}</Heading>
        {!state.denied && <p className="text-sm text-muted-foreground">{t(state.unavailable ? "shell.unavailable_next" : "shell.error_next")}</p>}
        {state.requestId && <p className="font-mono text-xs text-muted-foreground">{t("shell.request_id", state.requestId)}</p>}
        <Button
          variant="outline"
          onClick={() => {
            setState({ kind: "loading" })
            setAttempt((n) => n + 1)
          }}
        >
          {t("shell.retry")}
        </Button>
      </main>
    )
  }

  if (cliLogin) {
    return (
      <SessionContext.Provider value={reads} key={state.me.principal.user}>
        <React.Suspense fallback={<Skeleton className="m-6 h-8 w-48" />}>
          {demoVersion && <DemoRole.Provider value={admin}><DemoNotice /></DemoRole.Provider>}
          <CliLogin key={loc.search} me={state.me} code={new URLSearchParams(loc.search).get("code") ?? ""} />
        </React.Suspense>
      </SessionContext.Provider>
    )
  }

  const Page = PAGE_COMPONENTS[page.id]
  return (
    <SessionContext.Provider value={reads} key={state.me.principal.user}>
      <DemoRole.Provider value={admin}>
      <SidebarProvider className="h-svh min-h-0">
        <a
          href="#main"
          onClick={(e) => {
            // A real "#main" navigation would be read as an old bookmark and sent to the default page.
            e.preventDefault()
            document.getElementById("main")?.focus()
          }}
          className="sr-only focus:not-sr-only focus:fixed focus:top-2 focus:left-2 focus:z-50 focus:rounded-md focus:bg-background focus:px-3 focus:py-2"
        >
          {t("shell.skip_main")}
        </a>
        <Commands admin={admin} navigate={navigate} />
        <ShellSidebar me={state.me} current={current} navigate={navigate} />
        <SidebarInset className="min-h-0 overflow-hidden">
          {demoVersion && <DemoNotice />}
          <PortalMobileSlot.Provider value={<SidebarTrigger className="-ms-1 md:hidden" aria-label={t("shell.menu")} />}>
            <main id="main" tabIndex={-1} className="min-h-0 flex-1 overflow-x-hidden">
              {/* Unmount the previous page and discard one-use values even while the next chunk is pending. */}
              <RouteErrorBoundary key={page.id} page={page} locale={locale}>
                <React.Suspense fallback={<Skeleton className="m-6 h-6 w-40" />}>
                  <Page hash={locationToHash(page.id, search)} title={title} admin={admin} />
                </React.Suspense>
              </RouteErrorBoundary>
            </main>
          </PortalMobileSlot.Provider>
        </SidebarInset>
      </SidebarProvider>
      </DemoRole.Provider>
    </SessionContext.Provider>
  )
}

function Brand() {
  // Both marks load once and the theme hides one, so switching never shows a broken image.
  return (
    <span className="flex items-center gap-2 text-sm font-semibold">
      <img src="/tollarch-light.svg" alt="" className="size-6 dark:hidden" />
      <img src="/tollarch-dark.svg" alt="" className="hidden size-6 dark:block" />
      Tollarch
    </span>
  )
}

const initials = (name: string) =>
  name
    .replace(/[()[\]{}<>]/g, " ")
    .trim()
    .split(/\s+/)
    .filter(Boolean)
    .map((word) => word[0] ?? "")
    .join("")
    .slice(0, 2)
    .toUpperCase()

function ShellSidebar({ me, current, navigate }: { me: Me; current: PageDef; navigate: (to: string) => void }) {
  const { t, locale, setLocale } = useI18n()
  const theme = useTheme()
  const { isMobile, setOpenMobile } = useSidebar()
  const admin = canAdminister(me)
  const pending = usePendingCount(admin)
  const [logout, setLogout] = React.useState<"idle" | "busy" | "failed" | SessionError>("idle")
  const name = me.principal.name || me.principal.user
  const go = (to: string) => {
    navigate(to)
    if (isMobile) setOpenMobile(false)
  }
  const nextLocale = followingLocale(locale)
  const themeLabel = t(theme.effective === "dark" ? "shell.theme_to_light" : "shell.theme_to_dark")
  const showCli = cliAvailable(useCliManifest().data)
  const sections = navSections(admin, showCli)
  const personal = usePersonalNav(sections, current)
  const nav = React.useRef<HTMLElement>(null)
  // The palette, a link on a page or a bookmark can open a page whose link is out of view.
  React.useEffect(() => {
    nav.current?.querySelector('[aria-current="page"]')?.scrollIntoView({ block: "nearest" })
  }, [current.id, showCli])
  return (
    <Sidebar aria-label={t("shell.main_nav")}>
      <SidebarHeader>
        <a
          href={pathFor(defaultPage(admin).id)}
          onClick={(e) => {
            e.preventDefault()
            go(pathFor(defaultPage(admin).id))
          }}
          className="flex h-9 items-center px-2"
        >
          <Brand />
        </a>
        <CommandButton />
      </SidebarHeader>
      <SidebarContent>
        <nav ref={nav} aria-label={t("shell.main_nav")} className="contents">
        {sections.map((section) => {
          const label = sections.length > 1 && t(`shell.group_${section.key}`)
          const folds = label && section.key === "personal"
          return (
            <SidebarGroup key={section.key} className={label ? "pt-1 pb-0 last:pb-2" : undefined}>
              {folds ? (
                <SidebarGroupLabel asChild>
                  <button type="button" aria-expanded={personal.open} aria-controls={personal.id} onClick={personal.toggle}
                    className="w-full cursor-pointer justify-between hover:bg-sidebar-accent hover:text-sidebar-accent-foreground">
                    {label}
                    <ChevronDownIcon className={cn("transition-transform duration-150", !personal.open && "-rotate-90")} />
                  </button>
                </SidebarGroupLabel>
              ) : label && <SidebarGroupLabel>{label}</SidebarGroupLabel>}
              <SidebarGroupContent id={folds ? personal.id : undefined} hidden={folds ? !personal.open : undefined}>
                <SidebarMenu>
                  {section.pages.map((p) => {
                    const Icon = p.icon
                    const active = p.id === current.id
                    return (
                      <SidebarMenuItem key={p.id}>
                        <SidebarMenuButton asChild isActive={active} className={active ? "font-semibold data-[active=true]:text-primary!" : undefined}>
                          <a
                            href={p.path}
                            aria-current={active ? "page" : undefined}
                            onClick={(e) => {
                              if (e.metaKey || e.ctrlKey || e.shiftKey || e.button !== 0) return
                              e.preventDefault()
                              go(p.path)
                            }}
                          >
                            <Icon />
                            <span>{t(`nav.${p.id}`)}</span>
                            {p.id === "inbox" && pending !== null && pending > 0 && (
                              <Badge
                                variant="secondary"
                                role="img"
                                className="ml-auto tabular-nums"
                                aria-label={t("nav.pending", formatCount(pending, locale))}
                                title={t("nav.pending", formatCount(pending, locale))}
                              >
                                {formatCount(pending, locale)}
                              </Badge>
                            )}
                          </a>
                        </SidebarMenuButton>
                      </SidebarMenuItem>
                    )
                  })}
                </SidebarMenu>
              </SidebarGroupContent>
            </SidebarGroup>
          )
        })}
        </nav>
      </SidebarContent>
      <SidebarFooter>
        {originMismatch(logout) && <PortalErrorView error={logout} />}
        {logout === "failed" && <p role="alert" className="px-2 text-sm text-destructive">{t("shell.logout_failed")}</p>}
        <SidebarMenu>
          <SidebarMenuItem>
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <SidebarMenuButton size="lg" isActive={current.id === "account"} aria-label={t("shell.account_menu")}>
                  <span aria-hidden className="flex size-8 shrink-0 items-center justify-center rounded-full bg-sidebar-accent text-xs font-semibold text-sidebar-accent-foreground">
                    {initials(name)}
                  </span>
                  <span className="flex min-w-0 flex-1 flex-col text-left">
                    <span className="truncate text-sm font-semibold">{name}</span>
                    <span className="truncate text-xs text-muted-foreground">
                      {t(admin ? "shell.admin_role" : "shell.member_role")}
                    </span>
                  </span>
                  <ChevronsUpDownIcon />
                </SidebarMenuButton>
              </DropdownMenuTrigger>
              <DropdownMenuContent side="top" align="start">
                <DropdownMenuLabel className="truncate">{name}</DropdownMenuLabel>
                <DropdownMenuSeparator />
                <DropdownMenuItem aria-current={current.id === "account" ? "page" : undefined} onSelect={() => go(pathFor("account"))}>
                  {t("nav.account")}
                </DropdownMenuItem>
                <DropdownMenuItem
                  disabled={logout === "busy"}
                  onSelect={() => leavePage(signInURL("/"), async () => {
                    setLogout("busy")
                    try {
                      window.location.replace(signInURL("/", await signOut()))
                    } catch (error) {
                      setLogout(originMismatch(error) ? error : "failed")
                    }
                  })}
                >
                  {t("shell.signout")}
                </DropdownMenuItem>
              </DropdownMenuContent>
            </DropdownMenu>
          </SidebarMenuItem>
        </SidebarMenu>
        <div className="flex gap-1 ps-2">
          <Button variant="ghost" size="icon" aria-label={themeLabel} title={themeLabel} onClick={theme.toggle}>
            {theme.effective === "dark" ? <SunIcon /> : <MoonIcon />}
          </Button>
          <Button
            variant="ghost"
            size="icon"
            aria-label={t("shell.language_to", t("shell.language_name"))}
            title={t("shell.language_to", t("shell.language_name"))}
            onClick={() => setLocale(nextLocale)}
          >
            <LanguagesIcon />
          </Button>
          <ZoneSwitch />
        </div>
      </SidebarFooter>
    </Sidebar>
  )
}

// An administrator can fold the personal pages away. They start folded where the
// whole menu does not fit, and a page among them always opens them.
function usePersonalNav(sections: NavSection[], current: PageDef) {
  const id = React.useId()
  const short = useIsShort()
  const [choice, setChoice] = React.useState(() => readPref(PERSONAL_NAV_KEY))
  const [page, setPage] = React.useState(current.id)
  const [closedHere, setClosedHere] = React.useState(false)
  if (page !== current.id) {
    setPage(current.id)
    setClosedHere(false)
  }
  const inside = sections.some((s) => s.key === "personal" && s.pages.includes(current))
  const open = inside ? !closedHere : choice ? choice === "open" : !short
  const pressed = React.useRef(false)
  React.useEffect(() => {
    // What a click opened may lie below the edge.
    if (pressed.current && open) document.getElementById(id)?.scrollIntoView({ block: "nearest" })
    pressed.current = false
  }, [open, id])
  function toggle() {
    const next = open ? "closed" : "open"
    pressed.current = true
    setClosedHere(open)
    setChoice(next)
    writePref(PERSONAL_NAV_KEY, next)
  }
  return { id, open, toggle }
}

// Local time or UTC, for every page. It shows the offset in use; its name also
// says which clock that is and what a click does.
export function ZoneSwitch() {
  const { t } = useI18n()
  const { utc, local, localName, zoneName, toggle } = useTime()
  // A browser in UTC has nothing to switch to.
  if (local === UTC) return <p className="flex items-center gap-1 px-1.5 text-xs"><ClockIcon className="size-4" />{UTC}</p>
  const label = t(utc ? "shell.time_to_local" : "shell.time_to_utc", localName())
  return (
    <Button variant="ghost" className="gap-1 px-1.5 text-xs font-normal tabular-nums has-[>svg]:px-1.5" aria-label={label} title={label} onClick={toggle}>
      <ClockIcon />
      {zoneName()}
    </Button>
  )
}

// The gateway decides what the badge counts.
function usePendingCount(admin: boolean) {
  const { data, reload } = usePortal<Pending>(admin ? PENDING_URL : null, 0, validPending)
  React.useEffect(() => {
    if (!admin) return
    window.addEventListener(PENDING_CHANGED, reload)
    return () => window.removeEventListener(PENDING_CHANGED, reload)
  }, [admin, reload])
  return pendingCount(data)
}
