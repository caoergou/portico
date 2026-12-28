import type { ReactNode } from "react"

export function ResourceDisclosure({ label, children, onOpen, testId }: {
  label: string
  children: ReactNode
  onOpen?: () => void
  testId?: string
}) {
  return <details className="border-t" data-testid={testId} onToggle={e => { if (e.currentTarget.open) onOpen?.() }}>
    <summary className="py-3 font-semibold" data-testid={testId && testId + "-toggle"}>{label}</summary>
    {children}
  </details>
}
