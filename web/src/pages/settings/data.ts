import { responseError, portalFetch, useLastGood, usePortal } from "@/lib/portal"

// Each settings row reads a fixed endpoint. Never reuse an answer after an error.
export function useSetting<T>(path: string, validate?: (value: T) => boolean) {
  const read = usePortal<T>(path, 0, validate)
  const data = useLastGood(read)
  return { ...read, data, refreshing: !!data && (read.loading || read.refreshing) }
}

export type Visibility = { show_providers: boolean; revision: number }

export function validVisibility(v: Visibility) {
  return typeof v?.show_providers === "boolean" && Number.isSafeInteger(v.revision) && v.revision >= 0
}

export const methods = ["password", "oidc", "gateway_key"] as const
export function signInMethods(values: unknown) {
  return Array.isArray(values) ? methods.filter((name) => values.includes(name)) : null
}

export function csvName(header: string | null, fallback: string) {
  return header?.match(/(?:^|;\s*)filename="([\w.-]+\.csv)"(?:;|$)/i)?.[1] ?? fallback
}

export async function download(path: string, fallback: string) {
  const response = await portalFetch(path)
  if (!response.ok || !response.headers.get("Content-Type")?.includes("text/csv")) {
    throw responseError(response)
  }
  const link = document.createElement("a")
  link.download = csvName(response.headers.get("Content-Disposition"), fallback)
  link.href = URL.createObjectURL(await response.blob())
  try {
    document.body.append(link)
    link.click()
  } finally {
    link.remove()
    window.setTimeout(() => URL.revokeObjectURL(link.href), 1000)
  }
}
