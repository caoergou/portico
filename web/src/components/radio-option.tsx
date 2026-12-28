import * as React from "react"

/** One choice of a group as a card, with a note and with what belongs to it. */
export function RadioOption<T extends string>({ name, value, chosen, choose, title, note, autoFocus, children }: {
  name: string; value: T; chosen?: T; choose: (value: T) => void; title: React.ReactNode; note?: React.ReactNode; autoFocus?: boolean; children?: React.ReactNode
}) {
  const id = React.useId()
  return (
    <div className="rounded-lg border has-checked:border-primary has-checked:bg-primary/5">
      <label className="flex cursor-pointer items-start gap-3 p-3">
        <input type="radio" name={name} value={value} checked={chosen === value} autoFocus={autoFocus && chosen === value} aria-describedby={note ? id : undefined}
          onChange={() => choose(value)} className="mt-0.5 size-4 shrink-0 accent-primary" />
        <span className="min-w-0">
          <span className="font-semibold">{title}</span>
          {note && <span id={id} className="block text-xs text-muted-foreground">{note}</span>}
        </span>
      </label>
      {children}
    </div>
  )
}
