import { useLayoutEffect, useState } from "react"
import { flushSync } from "react-dom"
import type { SetupClient } from "../reference/clients"
import { useWrite } from "./use-write"

type Issued = { key: string; meta?: { id?: string } }

// The keys created on this page, one per client. They live above the parts that
// start afresh for another system or model, so such a change cannot lose a key
// that nobody has copied yet. Like every credential, they go when the page does.
export function useIssuedKeys() {
  const request = useWrite<Issued>()
  const [asked, setAsked] = useState<SetupClient>()
  const [keys, setKeys] = useState<Partial<Record<SetupClient, { text: string; id?: string }>>>({})
  useLayoutEffect(() => {
    const hide = () => flushSync(() => setKeys({}))
    window.addEventListener("pagehide", hide)
    return () => window.removeEventListener("pagehide", hide)
  }, [])
  return {
    keys,
    // One request at a time, and what comes of it belongs to the client that asked.
    pending: !!request.pending,
    error: request.error,
    asked,
    issue(client: SetupClient, write: (signal: AbortSignal) => Promise<Issued>, onSuccess: (key: string) => void) {
      if (keys[client] || request.pending) return
      setAsked(client)
      request.run(write, ({ key, meta }) => {
        // Clear the filter together with the text when returning to a saved key.
        const id = typeof meta?.id === "string" && meta.id !== key ? meta.id : undefined
        setKeys((old) => ({ ...old, [client]: { text: key, id } }))
        onSuccess(key)
      })
    },
    forget: (client: SetupClient) => setKeys((old) => ({ ...old, [client]: undefined })),
  }
}
export type IssuedKeys = ReturnType<typeof useIssuedKeys>
