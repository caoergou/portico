import { lazy, StrictMode, Suspense } from "react"
import { createRoot } from "react-dom/client"

import "./index.css"
import { I18nProvider } from "@/i18n"
import { ThemeProvider } from "@/lib/theme"
import { TimeZoneProvider } from "@/lib/time-zone"
import { notePreloadError, RouteErrorBoundary } from "@/components/route-error"
import { TooltipProvider } from "@/components/ui/tooltip"

import { setPortalKey } from "@/lib/portal"

// Capture account fragments once, before React renders or normalizes old
// bookmarks. The token never appears in the router or persistent storage.
const path = window.location.pathname
const invite = path === "/invite/accept" || path === "/invite/reset"
const token = { current: invite ? window.location.hash.slice(1) : "" }
if (invite) window.history.replaceState(null, "", path)
window.addEventListener("vite:preloadError", notePreloadError)
window.addEventListener("pagehide", () => {
  token.current = ""
  setPortalKey("")
})
window.addEventListener("pageshow", event => {
  if (event.persisted) window.location.reload()
})

const App = lazy(() => import("./App").then(({ App }) => ({ default: App })))
const Setup = lazy(() => import("./pages/setup"))
const Invite = lazy(() => import("./pages/invite"))

createRoot(document.getElementById("root")!, {
  // React's default reporter prints raw exceptions, including URLs. A failed
  // account page also has no further use for the captured one-time token.
  onCaughtError: () => { token.current = "" },
}).render(
  <StrictMode>
    <RouteErrorBoundary invite={invite}>
      <ThemeProvider>
        <I18nProvider>
          <TimeZoneProvider>
            <TooltipProvider delayDuration={200}>
              <Suspense fallback={<div className="m-6 h-8 animate-pulse bg-muted" aria-busy="true" />}>
                {invite ? <Invite token={token} /> : path === "/setup" ? <Setup /> : <App />}
              </Suspense>
            </TooltipProvider>
          </TimeZoneProvider>
        </I18nProvider>
      </ThemeProvider>
    </RouteErrorBoundary>
  </StrictMode>,
)
