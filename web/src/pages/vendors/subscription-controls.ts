type Impact = {
  stopping?: string[]; restoring?: string[]; held?: string[]; unavailable?: string[]; model_paused?: boolean; incompatible?: boolean
  model: string; total: number; available: number; after: number; independent: string[] | null
}
export type Control = {
  kind: "model" | "account"; id: string; paused: boolean; can_resume: boolean
  connections: string[]; models: Impact[]; preview: string
}
export type Controls = { revision: number; controls: Control[] }

function identifiers(ids: string[]) {
  return Array.isArray(ids) && ids.every(id => typeof id === "string" && id.length > 0)
}

export function validControls(data: Controls) {
  const seen = new Set<string>()
  return Number.isSafeInteger(data.revision) && data.revision >= 0 && Array.isArray(data.controls) &&
    data.controls.every(c => {
      const key = c.kind + "/" + c.id
      if (seen.has(key)) return false
      seen.add(key)
      return (c.kind === "account" || c.kind === "model") && typeof c.id === "string" && !!c.id &&
        typeof c.paused === "boolean" && typeof c.can_resume === "boolean" && /^plan\/[a-f0-9]{32}$/.test(c.preview) &&
        identifiers(c.connections) && c.connections.length > 0 && Array.isArray(c.models) && c.models.length > 0 &&
        (c.kind === "model" ? c.models.length === 1 && c.models[0].model === c.id : c.connections.includes(c.id)) &&
        c.models.every(m => (m.incompatible === undefined || typeof m.incompatible === "boolean" && !(m.incompatible && c.can_resume))
          && typeof m.model === "string" && !!m.model && Number.isSafeInteger(m.total) && m.total > 0 &&
          [m.available, m.after].every(n => Number.isSafeInteger(n) && n >= 0 && n <= m.total) &&
          (m.model_paused === undefined || typeof m.model_paused === "boolean") &&
          [m.stopping, m.restoring, m.held, m.unavailable].every(ids => !ids || identifiers(ids) && ids.every(id => c.connections.includes(id))) &&
          (m.independent === null || identifiers(m.independent)))
    })
}

// A search can narrow the list, never the impact of a selected action.
export function controlsFor(data: Controls | undefined, ids: string[]) {
  const visible = new Set(ids)
  const accounts = new Map<string, Control>()
  const models: Control[] = []
  for (const c of data?.controls ?? []) {
    if (c.kind === "account") accounts.set(c.id, c)
    else if (c.connections.some(id => visible.has(id))) models.push(c)
  }
  return { accounts, models }
}

// Require an explicit review of this exact snapshot. The server independently
// recomputes its impact, including independently configured paid routes.
export function controlChange(data: Controls, control: Control) {
  if (!data.controls.includes(control) || control.paused && (!control.can_resume || control.models.some(m => m.incompatible))) return
  const { kind, id, paused, preview } = control
  return { kind, id, paused: !paused, revision: data.revision, preview }
}
