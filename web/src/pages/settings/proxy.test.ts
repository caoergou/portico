import { describe, expect, it } from "vitest"
import { draft, parseProxyURL, validProxy, type ProxyRow } from "./proxy"

const row: ProxyRow = {
  id: "px", name: "Team", scheme: "https", address: "localhost:80", revision: 5,
  read_only: false, has_auth: true, connections: [], configured: true,
}

function form(fields: Record<string, string> = {}) {
  const data = new FormData()
  const { name, address, scheme } = row
  for (const [key, value] of Object.entries({ name, address, scheme, ...fields })) data.set(key, value)
  return data
}

describe("proxy editor", () => {
  it("sends the revision and omits auth when unchanged", () => {
    expect(draft(form({ password: "mock" }), row).body).toEqual({
      revision: 5, name: "Team", scheme: "https", address: "localhost:80",
    })
    expect(draft(form()).body?.revision).toBe(0)
    expect(draft(form({ auth: "clear" }), row).body).toMatchObject({ auth: { username: "", password: "" } })
  })

  it("never forwards credentials across addresses implicitly", () => {
    expect(draft(form({ address: "other:80" }), row)).toEqual({ problem: "settings.change" })
    expect(draft(form({ scheme: "http" }), row)).toEqual({ problem: "settings.change" })
    expect(draft(form({ auth: "new", username: "" }), row)).toEqual({ problem: "settings.credentialsRequired" })
    const fields = { auth: "new", scheme: "socks5h", username: "user" }
    expect(draft(form(fields), row)).toEqual({ problem: "settings.credentialsRequired" })
    expect(draft(form({ ...fields, password: "mock" }), row).body).toMatchObject({ auth: { username: "user", password: "mock" } })
  })

  it("separates the scheme and keeps explicit default ports, IPv6 and the destination intact", () => {
    expect(parseProxyURL("http://proxy.example:8899")).toEqual({ scheme: "http", address: "proxy.example:8899" })
    expect(parseProxyURL(" HTTPS://[::1]:443/ ")).toEqual({ scheme: "https", address: "[::1]:443" })
    expect(parseProxyURL("http://user@example:80")).toEqual({
      scheme: "http", address: "example:80", auth: { username: "user", password: "" },
    })
  })

  it("sends credentials only to the pasted destination and only as auth", () => {
    const pasted = parseProxyURL("socks5h://user%40example:p%2F%25%3A@proxy.example:1080")
    const fields = { auth: "pasted", address: "proxy.example:1080", scheme: "socks5h" }
    expect(draft(form(fields), row, pasted).body).toEqual({
      revision: 5, name: "Team", address: fields.address, scheme: fields.scheme,
      auth: { username: "user@example", password: "p/%:" },
    })
    expect(draft(form(fields), row)).toEqual({ problem: "settings.credentialsRequired" })
    expect(draft(form({ ...fields, address: "other:1080" }), row, pasted)).toEqual({ problem: "settings.credentialsRequired" })
    expect(draft(form({ ...fields, scheme: "http" }), row, pasted)).toEqual({ problem: "settings.credentialsRequired" })
    expect(draft(form(), row, pasted).body).not.toHaveProperty("auth")
  })

  it("rejects malformed URLs without reflecting any pasted data", () => {
    for (const url of [
      "ftp://user:mock@proxy:80", "http://user:mock@proxy", "http://user:mock@proxy:99999",
      "http://user:mock@proxy:80/p", "http://proxy:80?user", "http://proxy:80#user",
      "http://user:@proxy@other:80", "http://user:%ZZ@proxy:80", "https://user%3A:mock@proxy:80",
      "https://:mock@proxy:80", "socks5://user@proxy:80", "https://user:%00@proxy:80",
      "http://user:mock@proxy\\other:80", "http://user:mock@proxy:80\nother", "user:mock@proxy:80",
    ]) expect(parseProxyURL(url)).toBeUndefined()
  })

  it("rejects credentials, bad ports, URLs and incomplete inventory", () => {
    for (const address of ["example:0", "u:p@demo:80", "a:65536", "https://demo:8080", "a/b:2"]) {
      expect(draft(form({ address })).body).toBeUndefined()
    }
    expect(draft(form({ address: "[::1]:443" })).body).toBeDefined()
    expect(validProxy(row)).toBe(true)
    expect(validProxy({ ...row, connections: null } as never)).toBe(false)
    expect(draft(form(), { ...row, read_only: true }).body).toBeUndefined()
  })
})
