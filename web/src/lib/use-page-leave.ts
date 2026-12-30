import { useLayoutEffect, useRef } from "react"
import { pageAt, type PageId } from "@/lib/routes"

/** Goes to another address. A page with unsaved changes can stop it, ask and go on with `go`. */
export function leavePage(to: string, go: () => void) {
  if (window.dispatchEvent(new CustomEvent("tollarch:before-navigate", { cancelable: true, detail: { to, go } }))) go()
}

// A panel handles changes within its page and beforeunload in usePanelAddress.
// A dialog loses its draft on any change of address, even within the page.
export function usePageLeave(page: PageId, ask: ((go: () => void) => void) | undefined, scope: "page" | "panel" | "dialog" | ((url: URL | Location) => boolean) = "page") {
  const passing = useRef(false)
  const here = useRef("")
  useLayoutEffect(() => {
    if (!here.current || pageAt(window.location) === page) here.current = window.location.href
  })
  useLayoutEffect(() => {
    if (!ask) {
      passing.current = false
      return
    }
    const leaves = (url: URL | Location) => typeof scope === "function" ? scope(url) : scope === "dialog" ? url.href !== here.current : pageAt(url) !== page
    function navigate(event: Event) {
      const { to, go } = (event as CustomEvent<{ to: string; go: () => void }>).detail
      if (event.defaultPrevented || !leaves(new URL(to, window.location.href))) return
      event.preventDefault()
      ask?.(go)
    }
    function pop(event: Event) {
      if (passing.current) {
        passing.current = false
        return
      }
      if (event.defaultPrevented || !leaves(window.location)) return
      event.preventDefault()
      // Back already changed the address. The previous entry may no longer be
      // the list, so Close must not inherit a panel's instruction to go back.
      window.history.pushState(null, "", here.current)
      ask?.(() => {
        passing.current = true
        window.history.back()
      })
    }
    function unload(event: BeforeUnloadEvent) {
      event.preventDefault()
      event.returnValue = true
    }
    window.addEventListener("tollarch:before-navigate", navigate)
    window.addEventListener("tollarch:before-popstate", pop)
    if (scope !== "panel") window.addEventListener("beforeunload", unload)
    return () => {
      window.removeEventListener("tollarch:before-navigate", navigate)
      window.removeEventListener("tollarch:before-popstate", pop)
      window.removeEventListener("beforeunload", unload)
    }
  }, [ask, page, scope])
}
