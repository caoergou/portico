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

/** Tells the page whether a part is still reading, for the busy state of its refresh button. */
export function useReadBusy(onBusy: ((busy: boolean) => void) | undefined, busy: boolean) {
  const report = React.useEffectEvent((value: boolean) => onBusy?.(value))
  React.useEffect(() => { report(busy) }, [busy])
  React.useEffect(() => () => { report(false) }, [])
}
