import type { PriceList } from "@/lib/model-price"
import { PortalError, responseError, portalFetch, portalJSON } from "@/lib/portal"
import { supplierStates, validFigures, type CallFigures, type SupplierState } from "../status/health"
import type { Account, Directory, Model, Price, Route, SavedRate } from "./data"
import { providerRows, places, type Row } from "./rows"

// A supplier is one provider account and one provider model behind a public
// model. The gateway decides its status and what its last calls showed.
export { supplierStates, type SupplierState }
/** Whether it answers requests, though some or many of them may fail. */
export const works = (state?: SupplierState) => state === "working" || state === "warning" || state === "degraded"
/** How badly it needs a look, and 0 when it does not. */
export const trouble = (state?: SupplierState) => ["warning", "degraded", "failing"].indexOf(state ?? "") + 1
/** The worst first. The place of each in the routing order stays what it was. */
export const troubleFirst = <S extends { status: { status: SupplierState } }>(suppliers: S[]) =>
  suppliers.toSorted((a, b) => trouble(b.status.status) - trouble(a.status.status))
export type Result = {
  route_id: string
  protocol: string
  ok: boolean
  test: boolean
  at: string
  elapsed_ms: number
  request_id?: string
  http_status?: number
  reason?: string
  error_code?: string
  reply_format?: string
  message?: string
}
export type Format = { route_id: string; protocol: string; enabled: boolean; status: SupplierState; failure?: Result }
/** The price of a model on a price list. There is none when the list no longer has the model. */
export type OfficialPrice = { list: PriceList; model: string; undated?: boolean; peak_only?: boolean; price: Price | null }
export type SupplierStatus = {
  model: string
  connection_id: string
  upstream_model: string
  status: SupplierState
  problem?: string
  // The last 24 hours.
  recent?: CallFigures
  skipped?: boolean
  skipped_until?: string
  test_requests: number
  formats: Format[]
  unpriced?: boolean
  missing_rate?: string
  // The price of the model without its date, for an administrator to accept.
  price_offer?: { model: string; price: Price }
  own_price?: boolean
  // The chosen price of a list, and those that can be chosen.
  official_price?: OfficialPrice
  official_offers?: OfficialPrice[]
  published_in?: string[]
  // Applies once the own or the official price is removed. Absent when there is none.
  price_without_own?: Price
  // What follows while there is no price, or would be none without the own one.
  unpriced_effect?: string
}
export type TestOutcome = { passed: boolean; works: boolean; results: Result[] }
export type InputKind = "image" | "video"
export type Settings = {
  upstream_model?: string
  // Turns single kinds of input on or off; each format keeps its other kinds.
  inputs?: Partial<Record<InputKind, boolean>>
  rate_card?: SavedRate
  clear_rate_card?: boolean
  official_price?: { list: string; model: string }
  clear_official_price?: boolean
  base_model?: string
}

const state = (v: unknown): v is SupplierState => supplierStates.includes(v as SupplierState)
const validResult = (r: Result) => typeof r?.route_id === "string" && typeof r.protocol === "string" && typeof r.ok === "boolean"
  && Number.isFinite(r.elapsed_ms) && Number.isFinite(Date.parse(r.at))
export const validSupplier = (s: SupplierStatus) => typeof s?.model === "string" && typeof s.connection_id === "string"
  && typeof s.upstream_model === "string" && state(s.status) && Number.isInteger(s.test_requests) && (!s.recent || validFigures(s.recent)) && Array.isArray(s.formats)
  && s.formats.every((f) => typeof f?.route_id === "string" && state(f.status) && (!f.failure || validResult(f.failure)))
  && (!s.price_offer || (typeof s.price_offer.model === "string" && !!s.price_offer.price))
  && [s.official_price ?? [], s.official_offers ?? []].flat().every((o) => typeof o?.list?.id === "string" && typeof o.list.name === "string" && typeof o.model === "string" && (o.peak_only === undefined || typeof o.peak_only === "boolean"))

export type Supplier = {
  key: string
  row: Row<Route>
  status: SupplierStatus
  name: string
  account?: Account
  place: number
  // Set when another supplier of the model has the same name.
  detail?: string
}

// A supplier without a verdict is unknown, never working.
const unread = (model: string, row: Row<Route>): SupplierStatus => ({
  model, connection_id: row.connection, upstream_model: row.upstream, status: "unknown", test_requests: row.routes.length,
  formats: row.routes.map((r) => ({ route_id: r.id, protocol: r.protocol, enabled: r.enabled, status: "unknown" })),
})

// Compare the text as it appears, but keep the original spelling in the label.
export const supplierLabelKey = (text: string) => text.replace(/\p{Default_Ignorable_Code_Point}/gu, "").normalize("NFC").trim().replace(/\s+/g, " ")

function supplierHost(address?: string) {
  if (!address) return ""
  try {
    return new URL(address).host
  } catch {
    return ""
  }
}

export function suppliersOf(model: Pick<Model, "key" | "routes">, d: Directory, accounts: Account[]): Supplier[] {
  const rows = providerRows(model.routes, (r) => d.channel_status[r.id]?.connection_id)
  const order = places(rows)
  const list = rows.map((row, i): Supplier => {
    const status = d.suppliers?.find((s) => s.formats.some((f) => f.route_id === row.routes[0].id)) ?? unread(model.key, row)
    const account = accounts.find((a) => a.id === row.connection)
    return { key: row.key, row, status, account, place: order[i], name: account?.name || d.channel_status[row.routes[0].id]?.supplier_name || row.connection }
  })
  const labels = list.map(s => ({ name: supplierLabelKey(s.name), model: supplierLabelKey(s.row.upstream) }))
  return list.map((s, i) => {
    const { name, model: upstream } = labels[i]
    const namesakes = labels.filter(label => label.name === name)
    if (namesakes.length === 1) return s
    const shared = namesakes.filter(label => label.model === upstream).length > 1
    const address = shared ? supplierHost(s.account?.base_url) : ""
    return { ...s, detail: [s.row.upstream, address].filter(Boolean).join(" · ") }
  })
}

// The supplier that one line about the model describes. The gateway names it.
export function firstSupplier({ s }: Pick<Model, "s">, suppliers: Supplier[]) {
  const first = s.first_supplier
  return first && suppliers.find(({ row }) => row.connection === first.connection_id && row.upstream === first.upstream_model)
}

const refs = (row: Row) => row.routes.map(({ id, revision }) => ({ id, revision }))
const done = (r: { ok: boolean }) => r?.ok === true

export function testSupplier(row: Row, settings?: Settings, signal?: AbortSignal) {
  return portalJSON<TestOutcome>("/admin/api/suppliers/test", {
    method: "POST", body: { routes: refs(row), settings }, signal,
    validate: (t) => typeof t?.passed === "boolean" && typeof t.works === "boolean" && Array.isArray(t.results) && t.results.every(validResult),
  })
}

export function saveSupplier(row: Row, settings: Settings) {
  return portalJSON<{ ok: boolean }>("/admin/api/suppliers", { method: "PUT", body: { routes: refs(row), settings }, validate: done })
}

/** Prices several models of one provider in one write, or none of them. */
export function chooseOfficialPrices(models: { routes: { id: string; revision: number }[]; offer: OfficialPrice }[]) {
  return portalJSON<{ ok: boolean }>("/admin/api/suppliers/official-prices", {
    method: "PUT", validate: done,
    body: { models: models.map(({ routes, offer }) => ({ routes: routes.map(({ id, revision }) => ({ id, revision })), official_price: { list: offer.list.id, model: offer.model } })) },
  })
}

export function switchSupplier(row: Row, enabled: boolean) {
  return portalJSON<{ ok: boolean }>("/admin/api/suppliers", { method: "PUT", body: { routes: refs(row), enabled }, validate: done })
}

export class FixedNamesChanged extends PortalError {
  readonly names: string[]
  constructor(id: string, names: string[]) {
    super(409, id)
    this.names = names
  }
}

export async function renameModel(model: Pick<Model, "key" | "routes">, name: string, merge: boolean, update_fixed_names: boolean, fixed_names: string[]) {
  const routes = model.routes.map(({ id, revision }) => ({ id, revision }))
  const response = await portalFetch("/admin/api/models/rename", {
    method: "POST", headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ model: model.key, name, merge, update_fixed_names, fixed_names, routes }),
  })
  const id = response.headers.get("X-Tollarch-Request-Id") ?? ""
  const body = await response.json().catch(() => null)
  const names = body?.error?.fixed_names
  if (response.status === 409 && body?.error?.code === "fixed_names_changed" &&
    Array.isArray(names) && names.every(n => typeof n === "string" && n.trim()) && new Set(names).size === names.length) {
    throw new FixedNamesChanged(id, names)
  }
  if (!response.ok || !done(body)) throw responseError(response)
}

export type Added = { status: string }
export type AddOutcome = { results: { public_model: string; groups_status: string; deployments: Added[] }[] }

// The gateway picks the API formats, tests each and enables those that pass.
export function addSupplier(account: Account, upstream_model: string, public_model: string, groups?: string[]) {
  return portalJSON<AddOutcome>("/admin/api/connections/" + encodeURIComponent(account.id) + "/publish", {
    method: "POST", body: { revision: account.revision, groups, models: [{ upstream_model, public_model }] },
    validate: (r) => r?.results?.length === 1 && r.results[0].public_model === public_model && Array.isArray(r.results[0].deployments),
  })
}

/** A row in a sentence, told apart from another one of the same name. */
export const rowName = (s: Supplier) => s.detail ? `${s.name} (${s.detail})` : s.name
