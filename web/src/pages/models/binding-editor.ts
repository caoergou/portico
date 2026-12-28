import * as React from "react"

export type BindingEditorMode = "settings" | "price"
export type ActiveBindingEditor = { key: string; mode: BindingEditorMode; focusOnMount?: boolean }
export type PendingBindingAction = { key: string; mode: BindingEditorMode | "close" }

/** Stable row identity across upstream_model renames and refreshes. */
export const rowEditorKey = (row: { routes: { id: string }[] }) =>
  JSON.stringify(row.routes.map((r) => r.id).sort())

export type BindingEditorController = {
  active: ActiveBindingEditor | null
  dirty: boolean
  pendingSwitch: PendingBindingAction | null
  requestOpen: (key: string, mode: BindingEditorMode, opts?: { busy?: boolean }) => void
  confirmSwitch: () => void
  cancelSwitch: () => PendingBindingAction | null
  close: (key?: string) => boolean
  setDirty: (dirty: boolean) => void
}

/**
 * Coordinates single-row provider binding editing across a list of rows.
 * Keys must be stable route identities (use rowEditorKey) so upstream_model
 * renames during a 409 refresh do not unmount an open draft.
 */
export function useBindingEditor(): BindingEditorController {
  const [active, setActive] = React.useState<ActiveBindingEditor | null>(null)
  const [dirty, setDirtyState] = React.useState(false)
  const [pendingSwitch, setPendingSwitch] = React.useState<PendingBindingAction | null>(null)

  const activeRef = React.useRef<ActiveBindingEditor | null>(null)
  const dirtyRef = React.useRef(false)
  const pendingRef = React.useRef<PendingBindingAction | null>(null)

  const setDirty = React.useCallback((next: boolean) => {
    dirtyRef.current = next
    setDirtyState(next)
  }, [])

  const close = React.useCallback((key?: string) => {
    const current = activeRef.current
    if (key !== undefined && current?.key !== key) return false
    activeRef.current = null
    dirtyRef.current = false
    pendingRef.current = null
    setActive(null)
    setDirtyState(false)
    setPendingSwitch(null)
    return true
  }, [])

  const requestOpen = React.useCallback((key: string, mode: BindingEditorMode, opts?: { busy?: boolean }) => {
    if (opts?.busy) return
    const current = activeRef.current
    if (current?.key === key) {
      if (mode === "price") {
        // Set a price always focuses the price section without closing a dirty draft.
        const next: ActiveBindingEditor = { key, mode: "price" }
        activeRef.current = next
        pendingRef.current = null
        setActive(next)
        setPendingSwitch(null)
        return
      }
      if (dirtyRef.current) {
        const next: PendingBindingAction = { key, mode: "close" }
        pendingRef.current = next
        setPendingSwitch(next)
        return
      }
      close(key)
      return
    }
    if (current && dirtyRef.current) {
      const next: PendingBindingAction = { key, mode }
      pendingRef.current = next
      setPendingSwitch(next)
      return
    }
    const next: ActiveBindingEditor = { key, mode }
    activeRef.current = next
    dirtyRef.current = false
    pendingRef.current = null
    setActive(next)
    setDirtyState(false)
    setPendingSwitch(null)
  }, [close])

  const confirmSwitch = React.useCallback(() => {
    const pending = pendingRef.current
    if (!pending) return
    if (pending.mode === "close") {
      close()
      return
    }
    const next: ActiveBindingEditor = { key: pending.key, mode: pending.mode, focusOnMount: true }
    activeRef.current = next
    dirtyRef.current = false
    pendingRef.current = null
    setActive(next)
    setDirtyState(false)
    setPendingSwitch(null)
  }, [close])

  const cancelSwitch = React.useCallback(() => {
    const pending = pendingRef.current
    pendingRef.current = null
    setPendingSwitch(null)
    return pending
  }, [])

  return {
    active,
    dirty,
    pendingSwitch,
    requestOpen,
    confirmSwitch,
    cancelSwitch,
    close,
    setDirty,
  }
}
