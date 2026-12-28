import { useCallback, useLayoutEffect, useRef, useState } from "react"
import { flushSync } from "react-dom"

type State<T> = { pending?: boolean; error?: unknown; value?: T }

// One explicit user action, one write. Invalidate pending continuations as
// well as clearing visible credentials before a page can enter the back cache.
export function useWrite<T = void>() {
  const active = useRef<AbortController | null>(null)
  const [state, setState] = useState<State<T>>({})
  const cancel = useCallback(() => {
    active.current?.abort()
    active.current = null
  }, [])
  const clear = useCallback(() => { cancel(); setState({}) }, [cancel])
  useLayoutEffect(() => {
    const hide = () => flushSync(clear)
    window.addEventListener("pagehide", hide)
    return () => { window.removeEventListener("pagehide", hide); cancel() }
  }, [cancel, clear])

  async function run(write: (signal: AbortSignal) => Promise<T>, onSuccess?: (value: T) => void) {
    if (active.current) return
    const current = new AbortController()
    active.current = current
    setState({ pending: true })
    try {
      const value = await write(current.signal)
      if (current.signal.aborted) return
      setState({ value })
      onSuccess?.(value)
    } catch (error) {
      if (!current.signal.aborted) setState({ error })
    } finally {
      if (active.current === current) active.current = null
    }
  }
  return { ...state, run, clear }
}
