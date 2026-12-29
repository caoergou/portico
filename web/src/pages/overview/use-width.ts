import * as React from "react"

export function useWidth() {
  const ref = React.useRef<HTMLDivElement>(null)
  const [width, setWidth] = React.useState(0)
  React.useEffect(() => {
    const el = ref.current
    if (!el) return
    const observer = new ResizeObserver(([entry]) => setWidth(Math.floor(entry.contentRect.width)))
    observer.observe(el)
    setWidth(Math.floor(el.clientWidth))
    return () => observer.disconnect()
  }, [])
  return [ref, width] as const
}
