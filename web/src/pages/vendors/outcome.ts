import type { Outcome, Probe } from "./contract"

const PASSED = ["enabled", "reenabled", "existing"]
const KNOWN = [...PASSED, "staged", "disabled", "probe_failed", "activation_conflict", "activation_unknown"]

export type Verdict = "added" | "partial" | "failed" | "disabled" | "unknown"

/** One verdict per model. A test that failed in one API format is never hidden by a sibling that passed. */
export function verdict(row: Outcome): Verdict {
  const states = row.deployments.map(d => d.status)
  if (!states.length || states.some(s => !KNOWN.includes(s) || s.startsWith("activation_"))) return "unknown"
  const passed = states.some(s => PASSED.includes(s))
  if (states.includes("probe_failed")) return passed ? "partial" : "failed"
  return passed ? "added" : "disabled"
}

export const failures = (row: Outcome): Probe[] => row.deployments.filter(d => d.status === "probe_failed")

export const needsRetest = (rows: Outcome[]) => rows.filter(row => failures(row).length > 0).map(row => row.upstream_model)

/** Replace what was tested again and keep every other result. */
export function mergeOutcomes(rows: Outcome[], again: Outcome[]): Outcome[] {
  const next = new Map(again.map(row => [row.upstream_model, row]))
  return rows.map(row => {
    const update = next.get(row.upstream_model)
    if (!update) return row
    const tested = new Map(update.deployments.map(d => [d.protocol, d]))
    return { ...row, ...update, public_model: row.public_model,
      groups_status: update.groups_status === "unchanged" ? row.groups_status : update.groups_status,
      deployments: row.deployments.map(d => tested.get(d.protocol) ?? d) }
  })
}
