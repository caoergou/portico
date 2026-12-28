import * as React from "react"

import { useI18n } from "@/i18n"
import { groupLabel } from "../overview/overview-data"
import { validKeys, type BudgetPool, type Group, type Person, type Service } from "./data"

const safeId = (s: unknown): s is string =>
  typeof s === "string" && s.length > 0 && s !== "." && s !== ".."

const validLabelLength = (s: string) => s.length >= 1 && s.length <= 128

export type ServiceOwnerOption = {
  user: string
  label: string
  searchText?: string
}

export type ServiceWritePayload = {
  revision: number
  name: string
  owner: string
  groups: string[]
}

export type ServiceKeyIssuePayload = {
  revision: number
  name: string
}

export type IssuedServiceKey = {
  key: string
  meta: { id: string; name: string; prefix: string }
  revision: number
}

export type GroupMembersResult = {
  group_id: string
  members: string[]
}

export function validServiceAccount(s: Service): boolean {
  return !!s
    && safeId(s.id)
    && safeId(s.name)
    && (s.owner === "" || safeId(s.owner))
    && Number.isSafeInteger(s.revision)
    && s.revision >= 1
    && typeof s.disabled === "boolean"
    && Array.isArray(s.groups)
    && s.groups.every((g) => typeof g === "string")
    && validKeys(s)
}

export function validIssuedServiceKey(r: IssuedServiceKey, prevRevision: number): boolean {
  return !!r
    && typeof r.key === "string"
    && r.key.trim().length > 0
    && !!r.meta
    && safeId(r.meta.id)
    && typeof r.meta.name === "string"
    && r.meta.name.trim().length > 0
    && typeof r.meta.prefix === "string"
    && Number.isSafeInteger(r.revision)
    && r.revision > prevRevision
}

export function validGroupMembersResult(r: GroupMembersResult, expectedGroup: string): boolean {
  return !!r
    && r.group_id === expectedGroup
    && Array.isArray(r.members)
    && r.members.every((m) => typeof m === "string" && m.length > 0)
}

export function normalizeGroupNames(groups: readonly string[]): string[] {
  const unique = new Set<string>()
  for (const raw of groups) {
    const g = raw.trim()
    if (safeId(g)) unique.add(g)
  }
  return [...unique].sort((a, b) => a.localeCompare(b))
}

export function toggleGroupList(current: readonly string[], groupName: string): string[] {
  const target = groupName.trim()
  if (!safeId(target)) return normalizeGroupNames(current)
  const set = new Set(normalizeGroupNames(current))
  if (set.has(target)) set.delete(target)
  else set.add(target)
  return [...set].sort((a, b) => a.localeCompare(b))
}

export function activeServiceOwners(
  people: readonly Pick<Person, "user" | "name" | "email" | "disabled" | "admin">[],
  selfUser?: string,
): ServiceOwnerOption[] {
  const disabledUsers = new Set(people.filter((p) => !!p.disabled).map((p) => p.user))
  const options = new Map<string, ServiceOwnerOption>()

  for (const p of people) {
    if (disabledUsers.has(p.user) || !safeId(p.user)) continue
    const displayName = p.name.trim()
    const email = p.email?.trim() ?? ""
    const label = displayName || email || p.user
    const searchText = [displayName, email, p.user].filter(Boolean).join(" ")
    options.set(p.user, { user: p.user, label, searchText })
  }

  const actor = selfUser?.trim() ?? ""
  if (safeId(actor) && !disabledUsers.has(actor) && !options.has(actor)) {
    const match = people.find((p) => p.user === actor && !p.disabled)
    const displayName = match?.name.trim() ?? ""
    const email = match?.email?.trim() ?? ""
    const label = displayName || email || actor
    const searchText = [displayName, email, actor].filter(Boolean).join(" ")
    options.set(actor, { user: actor, label, searchText })
  }

  return [...options.values()].sort((a, b) => a.label.localeCompare(b.label))
}

export function isVisibleBuiltInGroup(
  group: Pick<Group, "name" | "admin" | "members">,
  allGroups: readonly Pick<Group, "name" | "admin">[],
): boolean {
  if (group.name !== "selfhost") return true
  if (group.members.length > 0) return true
  if (group.admin) return false
  return !allGroups.some((other) => !other.admin && other.name !== "selfhost")
}

function hasControlChar(s: string): boolean {
  for (let i = 0; i < s.length; i++) {
    const code = s.charCodeAt(i)
    if (code <= 0x1f || code === 0x7f) return true
  }
  return false
}

export function deriveGroupId(rawName: string): string {
  const trimmed = rawName.trim()
  if (!trimmed || trimmed.length > 64 || /[*?[\]]/.test(trimmed) || hasControlChar(trimmed)) return ""
  const slug = /^[\x20-\x7E]+$/.test(trimmed)
    ? trimmed
        .toLowerCase()
        .replace(/[^a-z0-9_-]+/g, "-")
        .replace(/-+/g, "-")
        .replace(/^-|-$/g, "")
    : trimmed
        .replace(/[\s/\\]+/g, "-")
        .replace(/-+/g, "-")
        .replace(/^-|-$/g, "")
  return safeId(slug) ? slug : ""
}

export function formatPeopleGroupLabel(
  groupId: string,
  adminLabel: string,
  defaultGroupLabel: string,
  groupNames?: ReadonlyMap<string, string>,
): string {
  const custom = groupNames?.get(groupId)?.trim()
  if (custom) return custom
  if (groupId.trim() === "selfhost") return defaultGroupLabel
  return groupLabel(groupId, adminLabel)
}

export type GroupName = (id: string) => string

/** The one spelling of a group's name: the name it was given, else its ID in words. */
export function useGroupNames(pools?: BudgetPool[]) {
  const { t } = useI18n()
  const names = React.useMemo(() => new Map((pools ?? []).filter((p) => p.name?.trim()).map((p) => [p.group_id, p.name.trim()])), [pools])
  const groupName = React.useCallback((id: string) => formatPeopleGroupLabel(id, t("overview.flow.admin_group"), t("people.defaultGroup"), names), [names, t])
  return { names, groupName }
}

export function assignableServiceGroups(groups: readonly Group[]): Group[] {
  return groups
    .filter((g) => !g.admin && isVisibleBuiltInGroup(g, groups) && safeId(g.name))
    .slice()
    .sort((a, b) => a.name.localeCompare(b.name))
}

export function resolveServiceWriteOwner(
  currentOwner: string,
  activeOwnerIds: ReadonlySet<string>,
  selfUser?: string,
): string {
  const trimmed = currentOwner.trim()
  if (safeId(trimmed) && (activeOwnerIds.size === 0 || activeOwnerIds.has(trimmed))) {
    return trimmed
  }
  const fallback = selfUser?.trim() ?? ""
  return safeId(fallback) ? fallback : ""
}

export function buildServiceCreatePayload(input: {
  name: string
  owner?: string
  groups: readonly string[]
}): ServiceWritePayload | null {
  const name = input.name.trim()
  const owner = input.owner?.trim() ?? ""
  if (!safeId(name) || !validLabelLength(name) || !safeId(owner)) return null
  return {
    revision: 0,
    name,
    owner,
    groups: normalizeGroupNames(input.groups),
  }
}

export function buildServiceUpdatePayload(
  service: Pick<Service, "revision" | "name" | "owner" | "groups">,
  patch: { name?: string; owner?: string; groups?: readonly string[] },
): ServiceWritePayload | null {
  if (!Number.isSafeInteger(service.revision) || service.revision < 1) return null
  const name = (patch.name ?? service.name).trim()
  const owner = (patch.owner ?? service.owner).trim()
  if (!safeId(name) || !validLabelLength(name) || !safeId(owner)) return null
  return {
    revision: service.revision,
    name,
    owner,
    groups: normalizeGroupNames(patch.groups ?? service.groups),
  }
}

export function buildServiceKeyIssuePayload(
  service: Pick<Service, "revision">,
  rawKeyName: string,
): ServiceKeyIssuePayload | null {
  if (!Number.isSafeInteger(service.revision) || service.revision < 1) return null
  const name = rawKeyName.trim()
  if (!validLabelLength(name)) return null
  return {
    revision: service.revision,
    name,
  }
}

export function assignableMemberGroups(
  groups: readonly Group[],
  person?: Pick<Person, "user" | "groups">,
): Group[] {
  return groups
    .filter((g) => safeId(g.name) && (isVisibleBuiltInGroup(g, groups) || (person ? isMemberInGroup(g, person) : false)))
    .slice()
    .sort((a, b) => (a.admin ? 1 : 0) - (b.admin ? 1 : 0) || a.name.localeCompare(b.name))
}

export function isMemberInGroup(group: Group, person: Pick<Person, "user" | "groups">): boolean {
  return group.members.includes(person.user) || (person.groups?.includes(group.name) ?? false)
}

export function canToggleMemberGroup(
  group: Pick<Group, "admin">,
  userId: string,
  selfUser: string | undefined,
  currentlyInGroup: boolean,
): boolean {
  if (!safeId(userId)) return false
  if (group.admin && currentlyInGroup && selfUser && selfUser === userId) return false
  return true
}

export function nextGroupMembers(
  group: Group,
  userId: string,
  selfUser: string | undefined,
  currentlyInGroup = group.members.includes(userId),
): { members: string[] } | null {
  if (!canToggleMemberGroup(group, userId, selfUser, currentlyInGroup)) return null
  const set = new Set<string>()
  for (const raw of group.members) {
    const m = raw.trim()
    if (safeId(m)) set.add(m)
  }
  if (currentlyInGroup) set.delete(userId)
  else set.add(userId)
  return {
    members: [...set].sort((a, b) => a.localeCompare(b)),
  }
}
