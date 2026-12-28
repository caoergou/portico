import { Component, type ReactNode } from "react"

import { Heading } from "@/components/heading"
import { Button } from "@/components/ui/button"
import { pickLocale, translate, type Locale } from "@/i18n"
import { pageForPath, type PageDef } from "@/lib/routes"

// Vite also reports failed dictionary loads. Let each import reject normally
// and only show the update hint if that very error reaches a boundary.
const preloadErrors = new WeakSet<Error>()
export function notePreloadError(event: VitePreloadErrorEvent) {
  if (event.payload instanceof Error) preloadErrors.add(event.payload)
}

function reloadPage(page?: PageDef) {
  // React.lazy caches rejected imports. Fetch a fresh document, dropping
  // private search parameters and fragments before it becomes the referrer.
  const { pathname } = window.location
  const path = pathname === "/setup" || pathname === "/signin" ? pathname : pageForPath(pathname)?.path ?? "/"
  window.history.replaceState(null, "", page?.path ?? path)
  window.location.reload()
}

type Props = { children: ReactNode; page?: PageDef; locale?: Locale; invite?: boolean }

export class RouteErrorBoundary extends Component<Props> {
  state = { failed: false, preload: false }

  static getDerivedStateFromError(error: unknown) {
    return { failed: true, preload: error instanceof Error && preloadErrors.has(error) }
  }

  render() {
    if (!this.state.failed) return this.props.children
    // The outer boundary must work even when a provider failed to render.
    const { page, invite, locale = pickLocale([document.documentElement.lang]) } = this.props
    const Container = page ? "div" : "main"
    return (
      <Container className="flex flex-col items-start gap-4 p-6">
        <div role="alert" data-state="error" className="space-y-1">
          <Heading level={1}>{translate(locale, "portal.page_error")}</Heading>
          {invite ? (
            <p className="text-sm text-muted-foreground">{translate(locale, "portal.reopen_link")}</p>
          ) : this.state.preload && (
            <p className="text-sm text-muted-foreground">{translate(locale, "portal.page_update")}</p>
          )}
        </div>
        {!invite && (
          <Button type="button" size="lg" onClick={() => reloadPage(page)}>
            {translate(locale, "portal.reload_page")}
          </Button>
        )}
      </Container>
    )
  }
}
