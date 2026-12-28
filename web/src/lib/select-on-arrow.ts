// A radio group selects as the arrow keys move, so the value follows the focus
// instead of waiting for Enter or Space.
export function nextRadioValue(values: readonly string[], current: string, key: string): string | null {
  const step = key === "ArrowLeft" || key === "ArrowUp" ? -1 : key === "ArrowRight" || key === "ArrowDown" ? 1 : 0
  if (step === 0 || values.length === 0) return null
  const at = values.indexOf(current)
  if (at < 0) return step > 0 ? values[0] : values[values.length - 1]
  return values[(at + step + values.length) % values.length]
}

// Arrow keys select the next item and move the focus with it, as a radio group does.
export function selectOnArrow<T extends string>(root: HTMLElement, values: readonly T[], current: string, key: string, select: (value: T) => void) {
  const items = [...root.querySelectorAll<HTMLElement>("[data-radix-collection-item]")]
  // The arrow starts from the item that has the focus, which is not always the selected one.
  const focused = items.indexOf(document.activeElement as HTMLElement)
  const next = nextRadioValue(values, focused >= 0 && focused < values.length ? values[focused] : current, key)
  if (!next) return
  const at = values.indexOf(next as T)
  select(next as T)
  items[at]?.focus()
}
