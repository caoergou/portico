export const proxyPath = "/admin/api/proxies"
export const schemes = ["http", "https", "socks5", "socks5h"]
export type Account = { id: string; name: string }
export type ProxyRow = {
  id: string; name: string; scheme: string; address: string; revision: number
  has_auth: boolean; configured: boolean; read_only: boolean; connections: Account[]
}
export type Inventory = { echo_source: string; echo_configured: boolean; proxies: ProxyRow[] }

export function accounts(value: Account[]) {
  return Array.isArray(value) && value.every(a => typeof a?.id === "string" && typeof a.name === "string")
}

export function validProxy(p: ProxyRow) {
  return !!p?.id && typeof p.name === "string" && typeof p.read_only === "boolean" &&
    typeof p.configured === "boolean" && typeof p.has_auth === "boolean" && accounts(p.connections) &&
    (p.read_only || (schemes.includes(p.scheme) && typeof p.address === "string" &&
      Number.isSafeInteger(p.revision) && p.revision > 0))
}

export function inventory(value: Inventory) {
  return typeof value?.echo_configured === "boolean" && Array.isArray(value.proxies) && value.proxies.every(validProxy)
}

export function endpoint(row: ProxyRow) {
  return proxyPath + "/" + encodeURIComponent(row.id)
}

type Credentials = { username: string; password: string }
export type ProxyPaste = { scheme: string; address: string; auth?: Credentials }

function printable(value: string) {
  return !/\p{Cc}/u.test(value) && new TextEncoder().encode(value).length <= 255
}

function validAddress(address: string) {
  const match = /^(?:\[[a-fA-F0-9:.]+\]|[^\s:@/?#%\\]+):(\d+)$/.exec(address)
  return !!match && +match[1] > 0 && +match[1] <= 65535 && printable(address)
}

// Parse the authority before decoding user info. URL.host would drop an
// explicit default port and silently normalize some malformed addresses.
export function parseProxyURL(raw: string): ProxyPaste | undefined {
  const match = /^([a-z0-9]+):\/\/(?:([^@/?#\\\s]+)@)?([^@/?#\\\s]+)\/?$/i.exec(raw.trim())
  if (!match) return
  const [, protocol, userinfo, address] = match
  const scheme = protocol.toLowerCase()
  if (!schemes.includes(scheme) || !validAddress(address)) return
  if (!userinfo) return { scheme, address }
  try {
    const [user, ...rest] = userinfo.split(":")
    const username = decodeURIComponent(user)
    const password = decodeURIComponent(rest.join(":"))
    if (!username || !printable(username) || !printable(password)) return
    // Logs and other tools show a hidden password like this. It is not one.
    if (/^([*•]+|x{5})$/.test(password)) return
    if (scheme.startsWith("socks") ? !password : username.includes(":")) return
    return { scheme, address, auth: { username, password } }
  } catch {
    return
  }
}

export function draft(form: FormData, row?: ProxyRow, pasted?: ProxyPaste) {
  const field = (key: string) => String(form.get(key) ?? "")
  const scheme = field("scheme")
  const address = field("address").trim()
  const name = field("name").trim()
  const auth = field("auth")
  if (row?.read_only || !name || !schemes.includes(scheme)) return { problem: "settings.invalid" } as const
  if (!validAddress(address)) return { problem: "settings.invalid" } as const
  const base = { name, scheme, address, revision: row?.revision ?? 0 }
  if (auth === "pasted") {
    if (!pasted?.auth || pasted.scheme !== scheme || pasted.address !== address) return { problem: "settings.credentialsRequired" } as const
    return { body: { ...base, auth: pasted.auth } }
  }
  if (row?.has_auth && auth !== "new" && auth !== "clear" && (address !== row.address || scheme !== row.scheme)) {
    return { problem: "settings.change" } as const
  }
  if (auth === "new") {
    const username = field("username")
    const password = field("password")
    if (!username || (scheme.startsWith("socks") && !password)) return { problem: "settings.credentialsRequired" } as const
    return { body: { ...base, auth: { username, password } } }
  }
  if (auth === "clear" && row?.has_auth) return { body: { ...base, auth: { username: "", password: "" } } }
  return { body: base }
}
