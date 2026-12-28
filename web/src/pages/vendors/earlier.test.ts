import { expect, it } from "vitest"
import { partitionCatalog, SORTS } from "./catalog-list"
import { isDatedSnapshot, recommendModels } from "./mainstream"

const rows = [
  { id: "qwen6-max", gateway_supported: false }, { id: "qwen4-max" }, { id: "qwen3-max" }, { id: "qwen2-max" },
  { id: "qwen3-flash" }, { id: "qwen2-coder" }, { id: "qwen2-embedding" },
  { id: "qwen-max" }, { id: "qwen5-max", retired: true },
  { id: "lab-old", release_date: "2024" }, { id: "lab-new", release_date: "2026" },
  { id: "lab-first", status: "configured", release_date: "2023" },
  { id: "lab-other", release_date: "2022" },
]

it.each(SORTS)("folds older generations by kind and keeps exceptions visible under %s", sort => {
  const recommended = new Map([["qwen2-max", "flagship"]])
  const selected = new Set(["lab-other"])
  const { earlier, regular, featured, retired } = partitionCatalog(rows, sort, recommended, selected)
  expect(earlier.map(m => m.id)).toEqual(["qwen3-max", "lab-old"])
  expect([...regular, ...featured].map(m => m.id).sort()).toEqual(rows.map(m => m.id)
    .filter(id => !["qwen3-max", "lab-old", "qwen5-max"].includes(id)).sort())
  expect(retired.map(m => m.id)).toEqual(["qwen5-max"])
  expect(partitionCatalog(rows, sort, recommended, selected, true).earlier).toEqual([])
})

it("keeps the current embedding sizes together and folds the older text embedding", () => {
  const models = [
    { id: "text-embedding-ada-002", release_date: "2022-12-15" },
    { id: "text-embedding-3-small", is_latest_snapshot: true, release_date: "2024-01-25" },
    { id: "text-embedding-3-large", release_date: "2024-01-25" },
    { id: "text-private" },
  ]
  const { earlier, regular } = partitionCatalog(models, "family", new Map())
  expect(earlier).toEqual(models.slice(0, 1))
  expect(regular).toEqual(models.slice(1))
})

it("keeps the latest standard and flash embedding lines and folds stale versions", () => {
  const models = [
    { id: "text-embedding-v3", family: "gte", release_date: "2024-07-12" },
    { id: "text-embedding-v4", family: "qwen-embedding", release_date: "2025-06-05" },
    { id: "qwen3.7-text-embedding", family: "qwen-embedding", release_date: "2026-07-15" },
    { id: "qwen3.7-text-embedding-flash", family: "qwen-embedding-flash", release_date: "2026-09-01" },
    { id: "gemini-embedding-2", release_date: "2026-04-22" },
  ]
  const { earlier, regular } = partitionCatalog(models, "family", new Map())
  expect(earlier).toEqual(models.slice(0, 2))
  expect(regular).toEqual(models.slice(2))
})

it("compares lines by version or date, then ages out whole lines within each kind", () => {
  const models = [
    ["gemini-4-helium", "2026-10-01"], ["gemini-helium", "2026-12-18"],
    ["gemini-4-carbon", "2026-09-01"], ["gemini-3-carbon", "2026-10-02"],
    ["gemini-4-neon", "2026-11-18"], ["gemini-3-neon", "2026-05-01"],
    ["gemini-1-other", "2025-12-17"], ["gemini-1-boundary", "2025-12-18"],
    ["gemini-audio-1.5", "2024-08-10"], ["gemini-moderation-latest", "2024-11-01"],
    ["gemini-embedding-2", "2024-04-01"], ["gemini-carbon-latest", ""],
    ["gemini-1-air-preview", "2026-03-01"], ["gemini-air-latest", "2026-05-01"],
  ].map(([id, release_date]) => ({ id, release_date, model_type: id.includes("embedding") ? "embedding" : "chat" }))
  for (const order of [models, [...models].reverse()]) {
    const { earlier } = partitionCatalog(order, "family", new Map())
    expect(earlier.map(m => m.id).sort()).toEqual([
      "gemini-1-other", "gemini-3-carbon", "gemini-3-neon", "gemini-4-helium",
    ])
  }
})

it.each([
  ["a rolling name beside the newest release", ["~lab/pro-latest 2026-11-30", "lab/pro-4 2026-11-18"], ["lab/pro-3 2026-05-01"]],
  ["month and year at the end", ["north-1.0 2026-09-09", "north-09-2026 2026-09-09"], ["north-05-2026 2026-05-09"]],
  ["two dated versions with one release date", ["seed-2-1-pro-260915 2026-06-23"], ["seed-2-1-pro-260628 2026-06-23"]],
  ["a location or an option in the name", ["opus-5-6@default 2026-12-21", "opus-5-6@eu 2026-12-21", "flash-1214:tee 2026-12-14"],
    ["opus-5-5@default 2026-09-01", "opus-5-5@eu 2026-09-01", "flash-1017:tee 2026-10-17"]],
  ["two makers that name a purpose only", ["voyage/rerank-3 2026-09-30 voyage", "cohere/rerank-v4 2026-04-02 cohere"], ["voyage/rerank-2.5 2026-03-11 voyage", "cohere/rerank-v3.5 2026-01-02 cohere"]],
  ["an alias without a maker", ["lab-v4.1-flash-1017 2026-10-17 lab", "~lab-flash-latest 2026-12-14 lab"], ["~lab-v4-flash-latest 2026-09-10 lab"]],
  ["a rolling name that is newer than its stale releases", ["lab-chat 2026-12-23", "lab-latest 2026-05-03"], ["lab-v3.2 2025-12-01"]],
  ["an alias of a family nobody named", ["lab-v4.1-flash 2026-10-17", "~lab-flash-latest 2026-12-14"], ["~lab-v4-flash-latest 2026-09-10"]],
  ["a month without a year, over new year", ["flash-0115 2027-01-15", "air-1-0115:tee 2027-01-15"], ["flash-1214 2026-12-14", "air-1-1214:tee 2026-12-14"]],
  ["an option behind two dates with one release date", ["seed-260915:thinking 2026-06-23", "seed-0915:tee 2026-06-23"], ["seed-260628:thinking 2026-06-23", "seed-0628:tee 2026-06-23"]],
  ["a rolling name with a location", ["medium-3.5@eu 2026-06-01", "medium-latest@eu 2026-04-28"], ["medium-3.1@eu 2026-03-01"]],
  ["a preview with an option", ["gemini-3.5-pro:official 2026-06-01"], ["gemini-3.1-pro-preview:official 2026-02-19"]],
  ["an option behind the date", ["lab-v4.1-flash-1214:thinking 2026-12-14"], ["lab-v4.1-flash:thinking 2026-09-10"]],
])("keeps the newest of a line: %s", (_, open, folded) => {
  const models = [...open, ...folded].map(row => ({ id: row.split(" ")[0], release_date: row.split(" ")[1], family: row.split(" ")[2], model_type: "chat" }))
  for (const order of [models, [...models].reverse()]) {
    const { earlier } = partitionCatalog(order, "family", new Map())
    expect(earlier.map(m => m.id).sort()).toEqual(folded.map(row => row.split(" ")[0]).sort())
  }
})

it.each(["", ":thinking", "@eu"])("recommends the version of the new year, with %s behind the date", option => {
  const models = ["1214" + option + " 2026-12-14", "0115" + option + " 2027-01-15"].map(row => row.split(" "))
    .map(([id, release_date]) => ({ id: "air-1-" + id, release_date, model_type: "chat", context: 256000, tool_call: true, input_per_mtok: 2, output_per_mtok: 10 }))
  for (const order of [models, [...models].reverse()]) {
    expect([...recommendModels(order).keys()]).toEqual(["air-1-0115" + option])
    expect(partitionCatalog(order, "family", new Map()).earlier.map(m => m.id)).toEqual(["air-1-1214" + option])
  }
})

it("finds the rolling name of a dated version with an option", () => {
  for (const option of ["", ":thinking", "@eu"]) {
    const ids = new Set(["medium-2026-04-28" + option, "medium-latest" + option])
    expect(isDatedSnapshot({ id: "medium-2026-04-28" + option, is_latest_snapshot: true }, ids)).toBe(true)
  }
})

it("reads neither a month nor a size as a generation when it recommends", () => {
  const models = ["command-a-reasoning-08-2025 2025-08-21", "command-r7b-arabic-02-2025 2025-02-27"]
    .map(row => ({ id: row.split(" ")[0], release_date: row.split(" ")[1], family: "command", model_type: "chat", context: 256000, tool_call: true, input_per_mtok: 2, output_per_mtok: 10 }))
  expect([...recommendModels(models).keys()]).toEqual([models[0].id])
})
