import type { MessageKey } from "@/i18n/en"

/** The gateway's verdict on a cost that is not a known amount. */
export type Charge = "unpriced_search_fee" | "not_billed" | "unpriced" | "pending"

type T = (key: MessageKey) => string

const words: Record<string, MessageKey | undefined> = {
  unpriced_search_fee: "usage.searchFeeExcluded", not_billed: "usage.not_billed", unpriced: "usage.unpriced", pending: "usage.pending",
} satisfies Record<Charge, MessageKey>

/** The cost of a request in words, the same on every page: the amounts that are
 * known, then the verdict. Without a verdict only a complete amount is known: an
 * older gateway may not send one, and that never reads as free. */
export function costWords(amounts: string[], charge: string | undefined, complete: boolean, t: T) {
  const word = t((charge && words[charge]) || "usage.unknown")
  if (charge === "not_billed") return word
  return (charge || !complete || !amounts.length ? [...amounts, word] : amounts).join(" + ")
}
