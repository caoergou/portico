import { useLayoutEffect, useRef } from "react"

// The page can survive closing and reopening a form. A response belongs only
// to the draft that submitted it, even when the next draft has the same ID.
export function useDraft(active = true) {
  const generation = useRef(0)
  useLayoutEffect(() => () => { generation.current++ }, [active])
  return () => {
    const submitted = generation.current
    return () => generation.current === submitted
  }
}
