import { portalFetch, PortalError, responseError } from "@/lib/portal"
// Every admin answer carries a request ID, refusals included (INV-05), so an
// error can name the request an administrator has to send along.
export { PortalError as ApiError } from "@/lib/portal"

export async function readJSON<T>(path: string, signal?: AbortSignal): Promise<T> {
  const res = await portalFetch(path, { credentials: "same-origin", signal, headers: { Accept: "application/json" } })
  if (!res.ok) throw responseError(res)
  return (await res.json()) as T
}

/** With `valid`, a 2xx whose body does not confirm the change is an error with that status: the change may be made. */
export async function postJSON<T>(path: string, body: unknown = {}, valid?: (value: T | null) => boolean): Promise<void> {
  const res = await portalFetch(path, {
    method: "POST",
    credentials: "same-origin",
    headers: { Accept: "application/json", "Content-Type": "application/json" },
    body: JSON.stringify(body),
  })
  if (!res.ok) throw responseError(res)
  if (valid && !valid(await res.json().catch(() => null) as T | null)) throw new PortalError(res.status, res.headers.get("X-Tollarch-Request-Id") ?? "")
}
