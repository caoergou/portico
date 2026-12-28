import * as React from "react"

const media = (query: string) => {
  return {
    subscribe: (onChange: () => void) => {
      const mql = window.matchMedia(query)
      mql.addEventListener("change", onChange)
      return () => mql.removeEventListener("change", onChange)
    },
    matches: () => window.matchMedia(query).matches,
  }
}

// The two breakpoints of index.css, md and lg.
const mobile = media("(max-width: 639px)"), narrow = media("(max-width: 899px)")
// Where the whole menu of an administrator does not fit: a short window, and every phone, whose rows are higher.
const short = media("(max-height: 48rem), (max-width: 639px)")

export function useIsMobile() {
  return React.useSyncExternalStore(mobile.subscribe, mobile.matches, () => false)
}

/** A phone or a tablet, for what a class cannot say. */
export function useIsNarrow() {
  return React.useSyncExternalStore(narrow.subscribe, narrow.matches, () => false)
}

export function useIsShort() {
  return React.useSyncExternalStore(short.subscribe, short.matches, () => false)
}
