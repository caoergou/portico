import { useCallback, useState } from "react"
import { hasPortalKey, portalJSON, PortalError } from "@/lib/portal"
import { validPause, type Pause, type Scope, type Summary } from "./data"

export function writable(row: Summary): row is Summary & { pause: Pause } {
  return !hasPortalKey() && row.source !== "inferred" && !!row.pause && validPause(row.pause)
}

export async function changePause(scope: Scope, row: Summary, signal: AbortSignal) {
  if (!writable(row)) throw new PortalError(403, "")
  const { revision, paused_until } = row.pause
  return portalJSON<Pause>(`/${scope}/api/sessions/${encodeURIComponent(row.id)}/pause`, {
    method: paused_until ? "DELETE" : "POST",
    body: paused_until ? { revision } : { revision, minutes: 15 },
    validate: p => validPause(p) && p.revision > revision && !!p.paused_until !== !!paused_until,
    signal,
  })
}

// A list or detail read started before a write can finish after its receipt.
// Only supersede an older revision and never grant a missing control.
export function withPause<T extends Summary>(row: T, saved?: Pause): T {
  return saved && row.pause && saved.revision > row.pause.revision ? { ...row, pause: saved } : row
}

export function usePauseChanges() {
  const [changes, update] = useState(new Map<string, Pause>())
  const save = useCallback((id: string, next: Pause) => {
    update(previous => (previous.get(id)?.revision ?? -1) >= next.revision ? previous : new Map(previous).set(id, next))
  }, [])
  return { save, latest: <T extends Summary>(row: T) => withPause(row, changes.get(row.id)) }
}
