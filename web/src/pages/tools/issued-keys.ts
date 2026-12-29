import { useLayoutEffect, useState } from "react"
import { flushSync } from "react-dom"
import type { SetupClient } from "../reference/clients"
import { useWrite } from "./use-write"

type Issued = { key: string; meta?: { id?: string } }
type Held = { text: string; id?: string }

// The new keys that this page holds: one per client created here, and the one that
// the dialog of a new key handed over, which fits any client. They live above the
// parts that start afresh for another client, system, model or tab, so none of
// these can put a template without the key in its place. A key goes when the page
// does, or when the person says that it is saved.
export function useIssuedKeys(handed?: Held) {
  const request = useWrite<Issued>()
  const [asked, setAsked] = useState<SetupClient>()
  const [keys, setKeys] = useState<Partial<Record<SetupClient, Held>>>({})
  const [dropped, setDropped] = useState(false)
  const [used, setUsed] = useState<readonly string[]>([])
  const brought = dropped ? undefined : handed
  const keyFor = (client: SetupClient) => keys[client] ?? brought
  useLayoutEffect(() => {
    const hide = () => flushSync(() => { setKeys({}); setDropped(true) })
    window.addEventListener("pagehide", hide)
    return () => window.removeEventListener("pagehide", hide)
  }, [])
  return {
    keyFor,
    // Whether leaving would lose a key that no request has used yet.
    unsaved: [...Object.values(keys), brought].some((key) => !!key && !used.includes(key.text)),
    // One request at a time, and what comes of it belongs to the client that asked.
    pending: !!request.pending,
    error: request.error,
    asked,
    issue(client: SetupClient, write: (signal: AbortSignal) => Promise<Issued>, onSuccess: (key: string) => void) {
      if (keyFor(client) || request.pending) return
      setAsked(client)
      request.run(write, ({ key, meta }) => {
        // Clear the filter together with the text when returning to a saved key.
        const id = typeof meta?.id === "string" && meta.id !== key ? meta.id : undefined
        setKeys((old) => ({ ...old, [client]: { text: key, id } }))
        onSuccess(key)
      })
    },
    // A request with this key arrived, so the client has it.
    markUsed(client: SetupClient) {
      const key = keyFor(client)
      if (key) setUsed((old) => [...old, key.text])
    },
    forget(client: SetupClient) {
      if (keys[client]) setKeys((old) => ({ ...old, [client]: undefined }))
      else setDropped(true)
    },
  }
}
export type IssuedKeys = ReturnType<typeof useIssuedKeys>
