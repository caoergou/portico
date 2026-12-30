// OUT=... [PAGES=people,traces] [BASE=...] node scripts/console-shots.mjs
// CHROMIUM=./bin/chrome resolves from the caller's directory. A bare name uses PATH.
// On slow machines, SHOTS_TIMEOUT_SECONDS=60 raises the 20s per-step limit (max 300s).
import { spawn } from "node:child_process"
import { once } from "node:events"
import { access, constants, cp, mkdir, mkdtemp, readFile, readdir, rm, stat, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { basename, delimiter, join, resolve } from "node:path"
import { shotTimeouts } from "./portal-shots.mjs"

const root = resolve(import.meta.dirname, "..")
const { OUT, BASE, CHROMIUM } = process.env
async function browser() {
  for (const name of CHROMIUM ? [CHROMIUM] : ["chromium", "chromium-browser", "google-chrome"]) {
    const dirs = basename(name) === name ? process.env.PATH?.split(delimiter) ?? [] : [process.cwd()]
    for (const dir of dirs) {
      const file = resolve(dir, name)
      try {
        await access(file, constants.X_OK)
        if ((await stat(file)).isFile()) return file
      } catch { /* next directory */ }
    }
  }
  throw new Error("Install Chromium or Google Chrome and set CHROMIUM to its executable.")
}

let current
for (const [signal, code] of [["SIGINT", 130], ["SIGTERM", 143]]) {
  process.on(signal, () => {
    process.exitCode = code
    current?.kill(signal)
  })
}

async function run(cwd, command, args, env = {}) {
  if (process.exitCode) throw new Error("Interrupted")
  current = spawn(command, args, {
    cwd, stdio: "inherit", env: { ...process.env, GOPROXY: "off", ...env },
  })
  const [code] = await once(current, "exit")
  current = null
  if (code !== 0) throw new Error(command + " failed")
}

async function capture(dir, out, chrome, temp, server = "tollarch-server") {
  await mkdir(out, { recursive: true })
  const node = process.execPath
  if (dir === root) {
    await run(root, node, ["--test", "--test-name-pattern=console shots", "scripts/test_portal_contract.cjs"])
  }
  await run(join(dir, "web"), node, ["node_modules/vite/bin/vite.js", "build", "--logLevel", "warn"])
  const binary = join(temp, "tollarch-server")
  await run(dir, "go", ["build", "-buildvcs=false", "-o", binary, "./cmd/" + server])
  await run(dir, node, [join(root, "scripts/test_portal_layout.mjs"), binary, chrome, "--shots"], { OUT: out, BASELINE: dir === root ? "" : "1" })
}

async function main() {
  shotTimeouts() // Reject invalid settings before creating output or building either version.
  const chrome = await browser()
  if (!OUT) throw new Error("Set OUT to a new or empty folder.")
  const out = resolve(OUT)
  await mkdir(out, { recursive: true })
  if ((await readdir(out)).length) throw new Error("OUT must be empty.")
  const temp = await mkdtemp(join(tmpdir(), "tollarch-shots-"))
  try {
    if (!BASE) return await capture(root, out, chrome, temp)
    const base = join(temp, "base"), archive = join(temp, "base.tar")
    await mkdir(base)
    await run(root, "git", ["archive", "--format=tar", "-o", archive, "--", BASE])
    await run(base, "tar", ["-xf", archive])
    // The rebrand crosses a binary path and a package name, not a dependency change.
    const server = (await readdir(join(base, "cmd"))).includes("tollarch-server") ? "tollarch-server" : "portico-server"
    if (!(await readFile(join(base, "cmd", server, "demo_cmd.go"), "utf8")).includes('"demo-time"')) {
      throw new Error("Choose a BASE commit with -demo-time support.")
    }
    const lock = async dir => {
      const json = await readFile(join(dir, "web/package-lock.json"), "utf8")
      return Buffer.from(json
        .replace(/^  "name": "portico-web",/m, '  "name": "tollarch-web",')
        .replace(/("": \{\n      "name": )"portico-web"/, '$1"tollarch-web"'))
    }
    if (!(await lock(root)).equals(await lock(base))) throw new Error("BASE needs different web dependencies.")
    await cp(join(root, "web/node_modules"), join(base, "web/node_modules"), { recursive: true, verbatimSymlinks: true })
    await capture(root, join(out, "after"), chrome, temp)
    await capture(base, join(out, "before"), chrome, temp, server)
    const changes = []
    for (const file of (await readdir(join(out, "after"))).sort()) {
      if (!/^[a-z0-9-]+-(1440|375)\.png$/.test(file)) throw new Error("Unexpected screenshot name")
      const image = side => readFile(join(out, side, file))
      if (!(await image("before")).equals(await image("after"))) changes.push(file)
    }
    const rows = changes.map(file => '<h2>' + file + '</h2><div><img src="before/' + file + '"><img src="after/' + file + '"></div>')
    await writeFile(join(out, "index.html"), '<!doctype html><meta charset="utf-8"><title>Console changes</title>' +
      '<style>div{display:flex} img{max-width:50%;height:auto}</style><h1>Before / After</h1>' + (rows.join("\n") || "No differences"))
    console.log(changes.length, "changed pictures:", join(out, "index.html"))
  } finally {
    await rm(temp, { recursive: true, force: true, maxRetries: 3 })
  }
}

main().catch(error => {
  if (!process.exitCode) {
    console.error(error.message)
    process.exitCode = 1
  }
})
