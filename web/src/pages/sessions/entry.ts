import { record, type Recent } from "../usage/data"
import { charge, type Step } from "./data"

type Receipts = (Recent & { key_id?: string })[] | undefined

export const receiptOf = (step: Step, rows: Receipts) => rows?.find(r => r.request_id === step.request_id && r.time === step.at)

export function memberStep(step: Step, rows: Receipts, t: Parameters<typeof charge>[1]) {
  // The receipt can be missing. Keep the public model and the exact charge from
  // the timeline even when it is available.
  const recent = receiptOf(step, rows)
  const key = recent?.key === recent?.key_id ? undefined : recent?.key
  // Each retry is one more call. The receipt says so too, while there is one.
  const tries = step.retries ? step.retries + 1 : undefined
  const row = record({ tries, ...recent, ...step, key, time: step.at, capability: recent?.capability ?? "" }, () => step.model)
  // Combined receipt dimensions cannot pair a read and input across retries.
  function single(key: string) {
    const samples = recent?.dims?.filter(d => d.dim === key)
    const n = samples?.length === 1 ? samples[0].quantity : null
    return n !== null && Number.isSafeInteger(n) && n >= 0 ? n : null
  }
  const read = single("cache_read_tokens"), input = single("input_tokens")
  const hit = !step.retries && !step.failovers && read !== null && input !== null && read + input > 0
    ? read / (read + input) : null
  return { row: { ...row, hit }, cost: charge({ ...step, charge: row.charge }, t) }
}
