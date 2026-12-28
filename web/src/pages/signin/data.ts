import { PortalError, portalJSON, setPortalKey } from "@/lib/portal"
import type { Me } from "@/lib/session"

export type RawDemoAccount = { key?: string; user?: string; name?: string; admin?: boolean }
export type AuthInfo = { methods: string[]; mock?: boolean; demo_keys?: string[]; demo_accounts?: RawDemoAccount[] }
export type DemoAccount = { id: string; key: string; user?: string; name: string; admin: boolean; hasRole: boolean }

export function validInfo(info: AuthInfo) {
  return Array.isArray(info?.methods) && info.methods.every((value) => typeof value === "string")
}

export function signInMethods(info: AuthInfo) {
  const key = info.methods.includes("gateway_key")
  const demoKeys = key && info.mock === true && Array.isArray(info.demo_keys)
    ? info.demo_keys.filter((item) => typeof item === "string" && item.length > 0)
    : []
  return { key, oidc: info.methods.includes("oidc"), password: info.methods.includes("password"), demoKeys }
}

export function demoAccounts(info: AuthInfo): DemoAccount[] {
  const { key, oidc, demoKeys } = signInMethods(info)
  if ((!key && !oidc) || info.mock !== true) return []
  if (Array.isArray(info.demo_accounts) && info.demo_accounts.length > 0) {
    const valid = info.demo_accounts.filter((item): item is RawDemoAccount => {
      if (!item) return false
      const hasKey = key && typeof item.key === "string" && item.key.trim().length > 0
      const hasUser = oidc && typeof item.user === "string" && item.user.trim().length > 0
      return hasKey || hasUser
    })
    if (valid.length > 0) {
      return valid.map((item) => {
        const cleanKey = typeof item.key === "string" ? item.key.trim() : ""
        const cleanUser = typeof item.user === "string" && item.user.trim() ? item.user.trim() : undefined
        const fallback = cleanUser ?? cleanKey
        const cleanName = typeof item.name === "string" && item.name.trim() ? item.name.trim() : fallback
        return {
          id: cleanUser ? `user:${cleanUser}` : `key:${cleanKey}`,
          key: cleanKey,
          user: cleanUser,
          name: cleanName,
          admin: item.admin === true,
          hasRole: typeof item.name === "string" && item.name.trim().length > 0 && typeof item.admin === "boolean",
        }
      })
    }
  }
  return demoKeys.map((k) => ({ id: `key:${k}`, key: k, name: k, admin: false, hasRole: false }))
}

export type Credentials = { key: string } | { email: string; password: string }

export async function authenticate(credentials: Credentials, signal: AbortSignal) {
  setPortalKey("")
  try {
    if ("key" in credentials) {
      const key = credentials.key.trim()
      if (!key) throw new PortalError(401, "")
      setPortalKey(key)
    } else {
      await portalJSON("/auth/password/login", {
        method: "POST", body: credentials, signal, validate: (value) => value === undefined,
      })
    }
    return await portalJSON<Me>("/portal/api/me", {
      signal, validate: (me) => typeof me?.principal?.user === "string" && !!me.principal.user,
    })
  } catch (error) {
    setPortalKey("")
    throw error
  }
}
