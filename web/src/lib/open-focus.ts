/** A record is read first: a field further down must not take the focus or open the keyboard of a phone. */
export function focusPanel(event: Event) {
  event.preventDefault()
  ;(event.target as HTMLElement | null)?.focus({ preventScroll: true })
}

/** Radix would otherwise pick the first header button, usually Close. */
export function focusOnOpen(event: Event) {
  const panel = event.target as HTMLElement | null
  if (!panel) return
  const field = panel.querySelector<HTMLElement>(
    'input:not([type="hidden"], :disabled, [readonly]), textarea:not(:disabled, [readonly]), select:not(:disabled), form [role="combobox"]:not(:disabled)',
  )
  event.preventDefault()
  const target = field ?? panel
  target.focus({ preventScroll: true })
}
