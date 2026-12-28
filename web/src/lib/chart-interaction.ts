import * as React from "react"

/**
 * Step the active chart index for a keyboard navigation key.
 * Returns `undefined` for unhandled keys and `null` for `Escape`.
 */
export function stepChartIndex(
  current: number | null,
  length: number,
  key: string,
): number | null | undefined {
  if (length <= 0) return key === "Escape" ? null : undefined
  switch (key) {
    case "ArrowRight":
    case "ArrowDown":
      return current === null ? 0 : Math.min(length - 1, current + 1)
    case "ArrowLeft":
    case "ArrowUp":
      return current === null ? length - 1 : Math.max(0, current - 1)
    case "Home":
      return 0
    case "End":
      return length - 1
    case "Escape":
      return null
    default:
      return undefined
  }
}

/**
 * Align the detail callout inside the plot area so it stays clear of the
 * hovered bar and remains inside narrow mobile viewports.
 */
export function calloutAlignClass(
  index: number,
  count: number,
  width: number,
  wideLeftClass: string,
): string {
  if (width > 0 && width < 420) return "left-2 right-2"
  return index > count / 2 ? wideLeftClass : "right-2"
}

export type ChartSelectionOptions<T> = {
  containerRef: React.RefObject<HTMLElement | null>
  /** Return whether a stored target is still valid for the current dataset. */
  isValid: (item: T) => boolean
  /** Return true when two targets refer to the same datum. */
  equals?: (a: T, b: T) => boolean
  /** Initial target selected when keyboard focus enters with nothing selected. */
  getInitial: () => T | null
  /** Return the next target for a key, `null` to clear, or `undefined` if unhandled. */
  step: (current: T | null, key: string) => T | null | undefined
  /** Changing this key clears pinned and hovered state so stale targets do not reappear. */
  resetKey?: string | number
}

const defaultEquals = <T,>(a: T, b: T) => a === b

/**
 * Manage hover, tap-to-pin selection, outside dismissal, and single-tab
 * keyboard navigation for interactive SVG charts.
 *
 * `selected` takes precedence over `hovered` so pinned details and keyboard
 * stepping are not overridden by a stationary pointer.
 */
export function useChartSelection<T>({
  containerRef,
  isValid,
  equals = defaultEquals,
  getInitial,
  step,
  resetKey,
}: ChartSelectionOptions<T>) {
  const [hovered, setHovered] = React.useState<T | null>(null)
  const [selected, setSelected] = React.useState<T | null>(null)
  const [kbdFocused, setKbdFocused] = React.useState(false)
  const [prevResetKey, setPrevResetKey] = React.useState(resetKey)
  const kbdFocusedRef = React.useRef(false)
  const pointerDownRef = React.useRef(false)
  const suppressFocusSelectRef = React.useRef(false)
  const pointerCleanupRef = React.useRef<(() => void) | null>(null)
  const pointerTimerRef = React.useRef<ReturnType<typeof setTimeout> | null>(null)

  const keyChanged = resetKey !== undefined && prevResetKey !== resetKey
  if (keyChanged) {
    setPrevResetKey(resetKey)
    setSelected(null)
    setHovered(null)
  }

  const effectiveHovered = !keyChanged && hovered !== null && isValid(hovered) ? hovered : null
  const effectiveSelected = !keyChanged && selected !== null && isValid(selected) ? selected : null
  const active = effectiveSelected ?? effectiveHovered

  const setKeyboardFocus = React.useCallback((next: boolean) => {
    kbdFocusedRef.current = next
    setKbdFocused(next)
  }, [])

  React.useEffect(() => () => {
    pointerCleanupRef.current?.()
    if (pointerTimerRef.current !== null) clearTimeout(pointerTimerRef.current)
  }, [])

  React.useEffect(() => {
    if (effectiveSelected === null) return
    const onPointerDown = (event: PointerEvent) => {
      const el = containerRef.current
      if (el && !el.contains(event.target as Node)) {
        setSelected(null)
        setHovered(null)
      }
    }
    document.addEventListener("pointerdown", onPointerDown)
    return () => document.removeEventListener("pointerdown", onPointerDown)
  }, [effectiveSelected, containerRef])

  const clearSelect = React.useCallback(() => {
    setSelected(null)
    setHovered(null)
    const el = containerRef.current
    if (
      el &&
      typeof document !== "undefined" &&
      document.activeElement &&
      document.activeElement !== el &&
      el.contains(document.activeElement)
    ) {
      suppressFocusSelectRef.current = true
      el.focus()
    }
  }, [containerRef])

  const toggleSelect = React.useCallback(
    (target: T) => {
      // Clear both selected and hovered so synthesized mobile hover events do
      // not keep the callout open after a second tap on the same target.
      if (effectiveSelected !== null && equals(effectiveSelected, target)) {
        setSelected(null)
        setHovered(null)
      } else {
        setSelected(target)
      }
    },
    [effectiveSelected, equals],
  )

  const onPointerDownCapture = React.useCallback(() => {
    pointerCleanupRef.current?.()
    if (pointerTimerRef.current !== null) {
      clearTimeout(pointerTimerRef.current)
      pointerTimerRef.current = null
    }
    pointerDownRef.current = true
    setKeyboardFocus(false)
    if (typeof window !== "undefined") {
      const reset = () => {
        pointerCleanupRef.current?.()
        pointerCleanupRef.current = null
        pointerTimerRef.current = setTimeout(() => {
          pointerDownRef.current = false
          pointerTimerRef.current = null
        }, 0)
      }
      window.addEventListener("pointerup", reset, { once: true })
      window.addEventListener("pointercancel", reset, { once: true })
      pointerCleanupRef.current = () => {
        window.removeEventListener("pointerup", reset)
        window.removeEventListener("pointercancel", reset)
      }
    }
  }, [setKeyboardFocus])

  const onFocus = React.useCallback(
    (event: React.FocusEvent<HTMLElement>) => {
      if (event.target !== event.currentTarget) return
      const fromPointer = pointerDownRef.current
      const suppressed = suppressFocusSelectRef.current
      pointerDownRef.current = false
      suppressFocusSelectRef.current = false
      if (fromPointer || suppressed) return
      setKeyboardFocus(true)
      if (effectiveSelected === null) {
        const initial = getInitial()
        if (initial !== null) setSelected(initial)
      }
    },
    [effectiveSelected, getInitial, setKeyboardFocus],
  )

  const onBlur = React.useCallback(
    (event: React.FocusEvent<HTMLElement>) => {
      if (event.relatedTarget && event.currentTarget.contains(event.relatedTarget as Node)) {
        return
      }
      if (kbdFocusedRef.current) {
        setSelected(null)
        setHovered(null)
        setKeyboardFocus(false)
      }
    },
    [setKeyboardFocus],
  )

  const onKeyDown = React.useCallback(
    (event: React.KeyboardEvent<HTMLElement>) => {
      const next = step(effectiveSelected ?? effectiveHovered, event.key)
      if (next === undefined) return
      if (next === null) {
        if (effectiveSelected === null && effectiveHovered === null) return
        event.preventDefault()
        clearSelect()
        return
      }
      event.preventDefault()
      setKeyboardFocus(true)
      setSelected(next)
    },
    [effectiveSelected, effectiveHovered, step, clearSelect, setKeyboardFocus],
  )

  return {
    hovered: effectiveHovered,
    setHovered,
    selected: effectiveSelected,
    setSelected,
    active,
    kbdFocused,
    toggleSelect,
    clearSelect,
    containerProps: {
      onPointerDownCapture,
      onFocus,
      onBlur,
      onKeyDown,
    },
  }
}

export type ChartInteractionOptions = {
  count: number
  containerRef: React.RefObject<HTMLElement | null>
  /** Optional extra key (e.g., bucket or metric) that clears selection when changed. */
  resetKey?: string | number
}

/**
 * Convenience wrapper around `useChartSelection` for linear indexed bar charts.
 */
export function useChartInteraction({ count, containerRef, resetKey }: ChartInteractionOptions) {
  const combinedResetKey = resetKey === undefined ? count : `${count}:${resetKey}`
  const isValid = React.useCallback((index: number) => index >= 0 && index < count, [count])
  const getInitial = React.useCallback(() => (count > 0 ? count - 1 : null), [count])
  const step = React.useCallback(
    (current: number | null, key: string) => stepChartIndex(current, count, key),
    [count],
  )
  const selection = useChartSelection<number>({
    containerRef,
    isValid,
    getInitial,
    step,
    resetKey: combinedResetKey,
  })
  return {
    ...selection,
    activeIdx: selection.active,
  }
}
