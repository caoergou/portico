import * as React from "react"
import { cn } from "cn"
import { ChevronDownIcon } from "lucide-react"

/** A browser select that looks like SelectTrigger. `className` places the control in its row or form. */
function NativeSelect({ className, ...props }: React.ComponentProps<"select">) {
  return (
    <span
      data-slot="native-select"
      className={cn("relative inline-block max-w-full min-w-0 has-[select:disabled]:opacity-50", className)}
    >
      <select
        className="h-9 w-full min-w-0 cursor-pointer appearance-none truncate rounded-lg border border-input bg-card pr-9 pl-3 text-base font-normal text-foreground outline-none hover:bg-muted focus-visible:border-ring focus-visible:ring-3 focus-visible:ring-ring/50 disabled:cursor-not-allowed disabled:hover:bg-card aria-invalid:border-destructive md:text-sm"
        {...props}
      />
      <ChevronDownIcon aria-hidden className="pointer-events-none absolute top-1/2 right-3 size-4 -translate-y-1/2 text-muted-foreground" />
    </span>
  )
}

export { NativeSelect }
