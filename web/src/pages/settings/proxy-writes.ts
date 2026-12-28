import * as React from "react"
import { SessionContext } from "@/lib/portal"

// Navigation can unmount Settings before a write finishes. Keep only its
// status and public label for the lifetime of this sign-in.
type Write = { name: string; busy: boolean; deletion?: boolean; error?: unknown }

function createWrites() {
  let rows = new Map<string, Write>()
  const listeners = new Set<() => void>()
  return {
    snapshot: () => rows,
    subscribe(listener: () => void) {
      listeners.add(listener)
      return () => { listeners.delete(listener) }
    },
    update(id: string, write?: Write, seenError?: unknown) {
      if (seenError && rows.get(id)?.error !== seenError) return
      rows = new Map(rows)
      if (write) rows.set(id, write)
      else rows.delete(id)
      listeners.forEach(notify => notify())
    },
  }
}

const sessions = new WeakMap<object, ReturnType<typeof createWrites>>()

export function useProxyWrites() {
  const session = React.useContext(SessionContext)
  const writes = React.useMemo(() => {
    if (!session) return createWrites()
    const store = sessions.get(session) ?? createWrites()
    sessions.set(session, store)
    return store
  }, [session])
  const rows = React.useSyncExternalStore(writes.subscribe, writes.snapshot)
  return { rows, update: writes.update }
}
