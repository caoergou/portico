import * as React from "react"

/** For a part that reads its own data: reads it again when the refresh button of the page was
 * used, which counts `turn` up. */
export function useRefresh(turn: number | undefined, reload: () => void) {
  const again = React.useEffectEvent(reload)
  const seen = React.useRef(turn)
  React.useEffect(() => {
    if (seen.current === turn) return
    seen.current = turn
    again()
  }, [turn])
}
