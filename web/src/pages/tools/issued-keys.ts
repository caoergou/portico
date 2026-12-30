import { useLayoutEffect, useState } from "react"
import { flushSync } from "react-dom"
import { dropHandedKey, peekHandedKey } from "@/lib/key-handoff"
import type { SetupClient } from "../reference/clients"
import { useWrite } from "./use-write"

type Issued = { key: string; meta?: { id?: string } }
type Held = { text: string; id?: string }

// The new keys that this page holds: one per client created here, and the one that
// the dialog of a new key handed over, which fits any client. They live above the
// parts that start afresh for another client, system, model or tab, so none of
// these can put a template without the key in its place. A key goes when the page
// does, or when the person says that it is saved.
export function useIssuedKeys(recipient?: { user?: string }) {
  const request = useWrite<Issued>()
  const [asked, setAsked] = useState<SetupClient>()
  const [keys, setKeys] = useState<Partial<Record<SetupClient, Held>>>({})
  const receiving = recipient !== undefined
  const [handed, setHanded] = useState(() => receiving ? peekHandedKey() : undefined)
  const [used, setUsed] = useState<readonly string[]>([])
  const user = recipient?.user
  if (handed && user && handed.user !== user) setHanded(undefined)
  const brought = user && handed?.user === user ? handed : undefined
  const keyFor = (client: SetupClient) => keys[client] ?? brought
  useLayoutEffect(() => {
    if (receiving) dropHandedKey()
    const hide = () => flushSync(() => { setKeys({}); setHanded(undefined) })
    window.addEventListener("pagehide", hide)
    return () => window.removeEventListener("pagehide", hide)
  }, [receiving])
  // Count only keys still shown here that no request has used yet.
  const unsavedCount = [...Object.values(keys), brought].filter((key) => !!key && (!key.id || !used.includes(key.id))).length
  return {
    keyFor,
    unsaved: unsavedCount > 0,
    unsavedCount,
    // One request at a time, and what comes of it belongs to the client that asked.
    pending: !!request.pending,
    error: request.error,
    asked,
    issue(client: SetupClient, write: (signal: AbortSignal) => Promise<Issued>, onSuccess: (key: string) => void) {
      if (keyFor(client) || request.pending) return
      setAsked(client)
      request.run(write, ({ key, meta }) => {
        request.clear() // The receipt must not keep a second copy after Hide.
        // Clear the filter together with the text when returning to a saved key.
        const id = typeof meta?.id === "string" && meta.id !== key ? meta.id : undefined
        setKeys((old) => ({ ...old, [client]: { text: key, id } }))
        onSuccess(key)
      })
    },
    // Replacements share an ID with the old key, which may still be in use.
    markUsed(client: SetupClient) {
      const id = keyFor(client)?.id
      if (id && !brought?.replacement) setUsed((old) => [...old, id])
    },
    forget(client: SetupClient) {
      if (keys[client]) setKeys((old) => ({ ...old, [client]: undefined }))
      else setHanded(undefined)
    },
  }
}
// A single client does not need the total across the page.
export type IssuedKeys = Omit<ReturnType<typeof useIssuedKeys>, "unsavedCount">
