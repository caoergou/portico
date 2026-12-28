import type * as React from "react"

// Whether a click on a row opens it. A control inside it does its own work, and
// the end of a selection only selects text.
export function opensRow(event: React.MouseEvent) {
  return !(event.target as Element).closest("button,a,time") && !window.getSelection?.()?.toString()
}

// Whether a click on a link stays in this tab.
export function plainClick(event: React.MouseEvent) {
  return !event.button && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey
}
