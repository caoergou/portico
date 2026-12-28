import * as React from "react"

import { cn } from "@/lib/utils"

const styles = {
  1: "text-page-title font-semibold tracking-tight",
  2: "text-base font-semibold",
  3: "text-sm font-semibold",
  4: "text-xs font-normal text-muted-foreground",
} as const

/**
 * Every heading in the console (DESIGN.md 1.2). 1 is the page title, 2 a section,
 * 3 a part of a section, 4 a label above a group. `headline` gives the first line
 * of a record in a side panel the size of a page title. `className` is for layout.
 */
export function Heading({ level, headline = false, className, ...props }: React.ComponentProps<"h2"> & {
  level: keyof typeof styles
  headline?: boolean
}) {
  const Tag = `h${level}` as const
  return <Tag className={cn(styles[headline ? 1 : level], className)} {...props} />
}
