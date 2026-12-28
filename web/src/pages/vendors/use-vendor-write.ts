import * as React from "react"

import { hasPortalKey, SessionContext } from "@/lib/portal"

// A cookie recheck can finish before a pending request returns. Cancel the
// chain when the check starts, even if the original administrator comes back.
// The subscribed directory is cleared synchronously on session revocation.
export function useVendorWrite(directory: string) {
  const session = React.useContext(SessionContext)
  const running = React.useRef<(() => void) | null>(null)
  const unavailable = () => document.hidden || document.body.inert || (session && !session.snapshot(directory)?.data)
  React.useLayoutEffect(() => {
    const stop = () => running.current?.()
    const recheck = () => {
      if (document.hidden || document.body.inert || (session && !hasPortalKey())) stop()
    }
    window.addEventListener("pagehide", stop)
    window.addEventListener("popstate", stop)
    // A visible sibling window can replace the cookie before focus returns.
    window.addEventListener("blur", recheck)
    window.addEventListener("focus", recheck)
    document.addEventListener("visibilitychange", recheck)
    return () => {
      running.current = null
      window.removeEventListener("pagehide", stop)
      window.removeEventListener("popstate", stop)
      window.removeEventListener("blur", recheck)
      window.removeEventListener("focus", recheck)
      document.removeEventListener("visibilitychange", recheck)
    }
  }, [session])

  return (interrupted: () => void) => {
    if (running.current || unavailable()) return
    const stop = () => {
      running.current = null
      interrupted()
    }
    running.current = stop
    return {
      current() {
        if (running.current !== stop) return false
        if (unavailable()) { stop(); return false }
        return true
      },
      finish() { if (running.current === stop) running.current = null },
    }
  }
}
