import * as React from "react"

/** The highlight of a list of options and the keys that move it. The focus
 * stays on the element that gets `keys`, such as a search field. */
export function useOptions(count: number, choose: (index: number) => void, start = 0) {
  const id = React.useId()
  const [position, highlight] = React.useState(start)
  // A shorter list keeps a highlight; an empty one has none (-1).
  const index = Math.min(position, count - 1)
  const active = index < 0 ? undefined : id + index
  React.useEffect(() => { if (active) document.getElementById(active)?.scrollIntoView({ block: "nearest" }) }, [active])
  return {
    id, index, highlight,
    keys: {
      "aria-activedescendant": active,
      onKeyDown: (e: React.KeyboardEvent) => {
        if (!count || e.nativeEvent.isComposing) return
        if (e.key === "ArrowDown" || e.key === "ArrowUp") highlight((index + (e.key === "ArrowDown" ? 1 : -1) + count) % count)
        else if (e.key === "Enter") choose(index)
        else return
        e.preventDefault()
      },
    },
    option: (i: number) => ({ id: id + i, type: "button" as const, role: "option", tabIndex: -1, onPointerMove: () => highlight(i), onClick: () => choose(i) }),
  }
}
