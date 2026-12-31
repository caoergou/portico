import * as React from "react"

/** Below 640 px, controls focused in the page keep this room above the sticky footer.
 * The editor sets `--vendor-footer-space` on its form to the measured footer height plus a gap. */
export const FOOTER_SCROLL_CLASS = [
  "max-sm:[&_input]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_button]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_select]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_textarea]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_summary]:scroll-mb-(--vendor-footer-space)",
  "max-sm:[&_a]:scroll-mb-(--vendor-footer-space)",
].join(" ")

/** Measures the sticky footer and page header so focused controls and family headers clear them on a phone. */
export function useStickySpace(active: boolean, formRef: React.RefObject<HTMLElement | null>, footerRef: React.RefObject<HTMLElement | null>) {
  React.useEffect(() => {
    const form = formRef.current
    const footer = footerRef.current
    if (!active || !form || !footer) return
    const header = form.closest<HTMLElement>('[data-testid="vendors-page"]')?.querySelector<HTMLElement>("header")
    const measure = () => {
      const height = Math.ceil(footer.getBoundingClientRect().height)
      form.style.setProperty("--vendor-footer-space", `calc(${height}px + 0.5rem)`)
      if (header) form.style.setProperty("--vendor-page-header", `${Math.ceil(header.getBoundingClientRect().height)}px`)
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
    }
  }, [active, formRef, footerRef])
}
