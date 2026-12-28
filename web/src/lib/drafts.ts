import * as React from "react"

// A page takes its forms away when its data cannot be read again. While a form
// with a draft is open, the page keeps its last data instead, and the form uses
// the error of the read to stay locked.
type Held = { hold: () => () => void; error: Error | null; retry: () => void }
export const DraftContext = React.createContext<Held>({ hold: () => () => {}, error: null, retry: () => {} })

/** For a page: whether a draft is open, and what its forms call to say so. */
export function useOpenDrafts() {
  const [count, setCount] = React.useState(0)
  const hold = React.useCallback(() => {
    setCount((n) => n + 1)
    return () => setCount((n) => n - 1)
  }, [])
  return { open: count > 0, hold }
}

/** The data of a page, or the last good data while a draft is open. */
export function useKept<T>(data: T | undefined, open: boolean): T | undefined {
  const [last, setLast] = React.useState<T>()
  if (data && data !== last) setLast(data)
  return data ?? (open ? last : undefined)
}

/** For a form: keeps the page while there is a draft, and gives the error of the last read. */
export function useHeldDraft(open = true) {
  const { hold, error, retry } = React.useContext(DraftContext)
  React.useLayoutEffect(() => open ? hold() : undefined, [hold, open])
  return { error, retry }
}
