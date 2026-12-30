// A new key on its way from the dialog that shows it to Client setup, which fills
// it into the configuration. It exists only in the memory of this page: never in
// the address, the history or any storage. It belongs to the person it was issued
// to, because another one can sign in without a reload.
export type HandedKey = { text: string; id?: string; user: string; replacement?: boolean }

let handed: HandedKey | undefined

export function handOverKey(key: HandedKey) {
  handed = { ...key, id: key.id === key.text ? undefined : key.id }
  if (typeof window !== "undefined") window.addEventListener("pagehide", dropHandedKey, { once: true })
}

export const peekHandedKey = () => handed

export function dropHandedKey() {
  handed = undefined
}
