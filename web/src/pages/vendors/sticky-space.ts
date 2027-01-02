import * as React from "react"

/** Below 640 px, controls focused in the full-page editor stay clear of the sticky footer and of the
 * sticky page header (and the family header pinned beneath it).
 * The editor sets `--vendor-footer-space` and `--vendor-focus-top` on its form from the measured chrome. */
export const CONTROL_SCROLL_CLASS = [
  "max-sm:[&_input]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_button]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_select]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_textarea]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_summary]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_a]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_input]:scroll-mt-(--vendor-focus-top)",
  "max-sm:[&_button]:scroll-mt-(--vendor-focus-top)",
  "max-sm:[&_select]:scroll-mt-(--vendor-focus-top)",
  "max-sm:[&_textarea]:scroll-mt-(--vendor-focus-top)",
  "max-sm:[&_summary]:scroll-mt-(--vendor-focus-top)",
  "max-sm:[&_a]:scroll-mt-(--vendor-focus-top)",
].join(" ")

/** Measures the sticky footer and page header so focused controls and family headers clear them on a phone. */
export function syncStickySpace(form: HTMLElement, footer: HTMLElement) {
  const header = form.closest<HTMLElement>('[data-testid="vendors-page"]')?.querySelector<HTMLElement>("header")
  const measure = () => {
    const height = Math.ceil(footer.getBoundingClientRect().height)
    form.style.setProperty("--vendor-footer-space", `calc(${height}px + 0.5rem)`)
    if (header) {
      const headerHeight = Math.ceil(header.getBoundingClientRect().height)
      form.style.setProperty("--vendor-page-header", `${headerHeight}px`)
      // The family header (2.75rem) stays pinned under the page header, so upward focus clears both.
      form.style.setProperty("--vendor-focus-top", `calc(${headerHeight}px + 2.75rem + 0.5rem)`)
    }
  }
  measure()
  const observer = typeof ResizeObserver === "undefined" ? undefined : new ResizeObserver(measure)
  observer?.observe(footer)
  if (header) observer?.observe(header)
  window.addEventListener("resize", measure)
  return () => {
    observer?.disconnect()
    window.removeEventListener("resize", measure)
    form.style.removeProperty?.("--vendor-footer-space")
    form.style.removeProperty?.("--vendor-page-header")
    form.style.removeProperty?.("--vendor-focus-top")
  }
}

export function useStickySpace(active: boolean, formRef: React.RefObject<HTMLElement | null>, footerRef: React.RefObject<HTMLElement | null>) {
  React.useEffect(() => {
    const form = formRef.current
    const footer = footerRef.current
    if (!active || !form || !footer) return
    return syncStickySpace(form, footer)
  }, [active, formRef, footerRef])
}
