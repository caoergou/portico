import * as React from "react"
import { Heading } from "@/components/heading"

export type Fact = { label: React.ReactNode; value: React.ReactNode; mono?: boolean }

export function Section({ title, action, children }: { title: string; action?: React.ReactNode; children: React.ReactNode }) {
  return <section className="mt-5">
    <div className="flex flex-wrap items-center justify-between gap-2"><Heading level={3}>{title}</Heading>{action}</div>
    {children}
  </section>
}

// Label and value rows of a record, all of them open.
export function Facts({ title, facts, testId }: { title: string; facts: Fact[]; testId?: string }) {
  if (!facts.length) return null
  return <Section title={title}>
    <dl data-testid={testId} className="mt-2 border-t">
      {facts.map((f, i) => <div key={i} className="grid grid-cols-3 items-baseline gap-3 border-b py-1.5 md:grid-cols-4">
        <dt className="text-muted-foreground">{f.label}</dt>
        <dd className={`col-span-2 min-w-0 text-foreground md:col-span-3 ${f.mono ? "font-mono text-xs leading-5 select-all" : ""}`}>{f.value}</dd>
      </div>)}
    </dl>
  </Section>
}

/** A label, what it holds and one action. */
export function Row({ label, testId, children }: { label: string; testId?: string; children: React.ReactNode }) {
  return <div className="flex flex-wrap items-baseline gap-x-4 gap-y-1 border-b py-3 md:flex-nowrap" data-testid={testId}>
    <p className="w-full shrink-0 text-muted-foreground md:w-28">{label}</p>
    {children}
  </div>
}
