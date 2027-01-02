// Run with --rows to exercise clickable list items and model navigation.
// Opt-in browser test for DESIGN.md §1.2–1.3. From the repository root:
//   make web && make build
//   node scripts/test_portal_layout.mjs [bin/tollarch-server] [chromium]
//   node scripts/test_portal_layout.mjs bin/tollarch-server chromium --history
// Requires Node 22.12+ and a local Chromium executable. No browser download,
// existing profile, debug port, external site or configured gateway is used.
import assert from "node:assert/strict"
import { spawn } from "node:child_process"
import { EventEmitter, once } from "node:events"
import { mkdtemp, readFile, rm } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join } from "node:path"
import { createInterface } from "node:readline"
import { setTimeout as delay } from "node:timers/promises"

// Exercise every canonical portal page and the full-page variants with their
// own tools. Wait for actual content where the shell loads before its data.
const shots = process.argv.includes("--shots") ? await import("./portal-shots.mjs") : null
const limits = shots?.shotTimeouts()
const commandTimeout = limits?.command ?? 20000
const timeoutHint = shots && commandTimeout < 300000 ? ". On a slow machine, raise SHOTS_TIMEOUT_SECONDS (max 300)." : ""
const routes = await readFile(new URL("../web/src/lib/routes.ts", import.meta.url), "utf8")
const pages = [...routes.matchAll(/\bpath:\s*"(\/[^"]+)"/g)].map(m => m[1])
assert(pages.length >= 15, "Check canonical PAGES in routes.ts")
const views = new Map(pages.map(path => [path, null]))
for (const [path, testId] of Object.entries({
  "/connect/tools": "tools-one-click-setup",
  "/overview": "overview-routes",
  "/status": "live-sessions",
  "/usage?view=sessions": "sessions",
  "/traces?view=sessions": "sessions",
  "/traces?status=error": "traces-page",
  "/traces?q=layout": "traces-page",
  "/vendors/new": "vendor-model-sort",
  "/vendors/new/subscription": "vendors-page",
  "/vendors/demo-openai": "vendor-model-metrics",
  "/models?tab=aliases": "slots-panel",
  "/models/demo-gpt-6-2-sol": "model-detail-page",
  "/people?groups": "group-new-button",
  "/people?services": "service-account-new-toggle",
  "/settings?tab=guardrails": "guardrail-rules",
  "/settings?tab=proxies": "settings-page",
})) views.set(path, testId)

// The demo has no configuration changes and only short member names. Supply
// just those examples without writing settings or sending a model request.
function auditFixture({ pathname, searchParams }) {
  if (pathname !== "/admin/api/audit") return
  const time = "2026-12-23T19:08:39Z"
  const name = "Platform Engineering and Reliability Operations"
  if (searchParams.get("kind") === "config") return { events: [{
    actor: name, action: "service_account.update", created_at: time,
    changes: [{ field: "name", from: name, to: "InfrastructureOperationsInternational" }],
  }] }
  if (searchParams.get("q") === "layout") return {
    matched: 1, choices: { models: ["layout"], accounts: [] },
    rows: [{ time, user: name, capability: "model:layout", request_id: "req-layout",
      client: "codex", status: "ok", latency_ms: 348, currency: "USD", microdollars: 1250000 }],
    summary: { calls: 1, failed: 0, unknown: 0, buckets: [] },
  }
}

// Runs inside Chromium. Measure border boxes after responsive layout and fonts
// settle. A control can live below the fold but cannot be in a closed disclosure.
async function measure({ path, testId, lang, theme, width }) {
  const requested = new URL(path, location.origin)
  const ready = () => document.querySelector("main h1") &&
    !document.querySelector('main [aria-busy="true"],main [data-state="loading"]') &&
    // The daily usage request supplies the link independently of models and limits.
    (path !== "/connect" || document.querySelector('main [data-testid=member-limits] a[href="/usage"]')) &&
    (!testId || document.querySelector('main [data-testid="' + testId + '"]'))
  const deadline = performance.now() + 10000
  while (!ready() && performance.now() < deadline) await new Promise(r => setTimeout(r, 50))
  await document.fonts.ready
  await new Promise(requestAnimationFrame)
  await new Promise(requestAnimationFrame)
  const root = document.documentElement
  if (!ready() || document.querySelector('main [data-state="error"]') ||
      location.pathname !== requested.pathname ||
      [...requested.searchParams].some(([k, v]) => new URL(location.href).searchParams.get(k) !== v) ||
      root.lang !== lang || root.style.colorScheme !== theme || innerWidth !== width) {
    throw new Error("Expected page, content, language, theme or viewport missing")
  }

  const main = document.querySelector("main")
  const shown = el => el?.checkVisibility({ visibilityProperty: true, opacityProperty: true }) && el.getClientRects().length
  const visible = selector => [...main.querySelectorAll(selector)].filter(shown)
  const clipped = el => el.scrollWidth > el.clientWidth || el.scrollHeight > el.clientHeight
  const errors = []
  const check = (el, property, actual, expected) => {
    if (actual !== expected) {
      const name = el.dataset.testid || el.dataset.slot || el.localName
      errors.push(name + " " + property + " " + actual + "px, expected " + expected + "px")
    }
  }
  const scale = { h1: 22, h2: 16, h3: 14, h4: 12 }
  const headings = visible("h1,h2,h3,h4,h5,h6")
  for (const el of headings) {
    if (!(el.localName in scale)) throw new Error("Heading outside scale: " + el.localName)
    const expected = el.dataset.testid === "request-headline" ? 22 : scale[el.localName]
    check(el, "font size", parseFloat(getComputedStyle(el).fontSize), expected)
  }

  // Many toolbars are plain flex containers. Include their shared controls,
  // including Radix triggers which replace Button's data-slot. List actions
  // and inline links have separate sizes. Measure chips including their border.
  const controls = visible([
    "[data-slot=button]", "button[data-size]:not([data-slot=switch])",
    "[data-slot=input]", "[data-slot=native-select] select", "[data-slot=select-trigger]",
    "[data-slot=toggle]", "[data-slot=toggle-group-item]",
    "header button", "[role=toolbar] :is(button,select,input)",
  ].join(",")).filter(el => !el.closest('tr,li,[role=row],[role=listitem],[data-variant=link]'))
  const chips = visible("span:has(> button[data-filter]),span:has(> button[data-filter]) + button")
  if (requested.searchParams.has("status") && !chips.length) throw new Error("No active filter chips")
  if (path === "/vendors/new" || path === "/vendors/new/subscription") {
    const choices = controls.filter(el => el.matches("nav a[data-slot=button]"))
    const other = path === "/vendors/new" ? "/vendors/new/subscription" : "/vendors/new"
    if (choices.length !== 2 || !choices.some(el => el.matches('[aria-current="page"]:not([href])')) ||
        !choices.some(el => el.getAttribute("href") === other)) throw new Error("Missing provider access choices")
    if (choices.some(clipped)) {
      errors.push("clipped provider access choice")
    }
  }
  if (path === "/vendors/new") {
    const list = main.querySelector("[data-testid=vendor-model-list]")
    const rows = visible("[data-testid=vendor-model-list] [data-model-id]")
    if (!shown(list) || !rows.length) throw new Error("Missing provider model list")
    const bounds = list.getBoundingClientRect()
    if (list.scrollWidth > list.clientWidth || bounds.left < 0 || bounds.right > width) {
      errors.push("provider model list overflows horizontally")
    }
    // The price heading sits outside the scrolling list. Either can overflow
    // independently while the page itself stays within the viewport.
    const fits = el => {
      if (!shown(el) || clipped(el)) return false
      const rect = el.getBoundingClientRect()
      return rect.width > 0 && rect.left >= bounds.left && rect.right <= bounds.right
    }
    const unit = lang === "en" ? "USD / million tokens" : "USD / 百万 Token"
    if (width >= 640) {
      const header = list.previousElementSibling
      const price = header?.lastElementChild
      const title = lang === "en" ? "Input / output price" : "输入 / 输出价"
      if (!fits(price) || clipped(header) || !price.innerText.includes(title) || !price.innerText.includes(unit)) {
        errors.push("missing or clipped provider price heading")
      }
      // Simulate a long catalog. Near the wrapping point the scrollbar can
      // push the date below the model while its heading stays in a column.
      const date = lang === "en" ? "Released" : "发布时间"
      const dateHead = [...header.querySelectorAll("span")].find(el => el.innerText === date)
      const released = rows[0].querySelector("label > span > span:last-child")
      const previous = list.style.overflowY
      list.style.overflowY = "scroll"
      if (!fits(dateHead) || !fits(released) || !/^\d{4}-\d{2}-\d{2}$/.test(released.innerText) ||
          Math.abs(dateHead.getBoundingClientRect().left - released.getBoundingClientRect().left) > 1) {
        errors.push("provider release date and heading do not line up with a scrollbar")
      }
      list.style.overflowY = previous
    }
    // The demo's short names and IDs may wrap, but never letter by letter.
    const readable = el => fits(el) && el.innerText.trim() && el.offsetHeight <= 2 * parseFloat(getComputedStyle(el).lineHeight)
    for (const row of rows) {
      const name = row.querySelector("label .font-semibold")
      const id = row.querySelector("label code")
      if (!readable(name) || (id && !readable(id))) errors.push("unreadable provider model " + row.dataset.modelId)
      const price = row.querySelector("[data-testid=vendor-price]")
      const pair = price?.getAttribute("aria-label")?.match(/\d[\d.,]* \/ \d[\d.,]*$/)?.[0]
      if (!fits(price) || !pair || !price.innerText.includes(pair) || (width < 640 && !price.innerText.includes(unit))) {
        errors.push("missing or clipped provider price for " + row.dataset.modelId)
      }
    }
  }
  if (path === "/models/demo-gpt-6-2-sol" && !controls.some(el => el.matches('header button[data-copy-name="demo-gpt-6-2-sol"]'))) {
    throw new Error("Missing model name copy button")
  }
  for (const el of controls) {
    // Each of these buttons is a whole list row. A wrapped address or amount
    // needs room for every line, in addition to the minimum touch target.
    const proxy = el.matches("button[data-proxy-id][aria-haspopup=dialog]")
    const funding = el.matches("[data-testid=traces-page] section[aria-label] button[aria-pressed][data-variant=ghost]:has(> span.tabular-nums)")
    if (proxy || funding) {
      const row = proxy ? "proxy" : "funding"
      if (el.getBoundingClientRect().height < 44) errors.push(row + " row below 44px")
      const cells = el.querySelectorAll(proxy ? ":scope > code" : ":scope > span.tabular-nums")
      if (clipped(el) || [...cells].some(clipped)) errors.push("clipped " + row + " row")
    } else check(el, "height", el.getBoundingClientRect().height, width < 640 ? 44 : 36)
  }
  for (const el of chips) check(el, "chip height", el.getBoundingClientRect().height, width < 640 ? 44 : 32)
  if (!headings.some(el => el.localName === "h1") || !controls.some(el => !el.matches("[data-slot=sidebar-trigger]"))) {
    throw new Error("No visible page title or controls")
  }
  if (width === 375) {
    // PortalPage scrolls independently, so a check on the document alone misses overflow.
    for (const el of [root, main, main.querySelector("header")?.parentElement]) {
      if (el && el.scrollWidth > el.clientWidth) errors.push("horizontal scrolling on " + (el.dataset.testid || el.localName))
    }
    const fits = (el, label) => {
      if (!shown(el)) throw new Error("Missing " + label)
      const rect = el.getBoundingClientRect()
      if (clipped(el) || rect.left < 0 || rect.right > width) {
        errors.push("clipped " + label)
      }
      return rect
    }
    if (path === "/changes" || path === "/traces?q=layout") {
      for (const table of visible('[data-slot="table-container"]')) {
        if (table.scrollWidth > table.clientWidth) errors.push("table scrolls horizontally")
      }
    }
    if (path === "/connect") {
      // The font extends above and below the h1 line box. Check the text
      // against the header that holds it, including its vertical padding.
      const heading = visible("header h1")[0]
      if (!heading) throw new Error("Missing page title")
      const header = fits(heading.closest("header"), "page header")
      const text = document.createRange()
      text.selectNodeContents(heading)
      const pageTitle = text.getBoundingClientRect()
      if (!pageTitle.width || pageTitle.left < header.left || pageTitle.top < header.top ||
          pageTitle.bottom > header.bottom || pageTitle.right > header.right ||
          heading.scrollWidth > heading.clientWidth ||
          (getComputedStyle(heading).overflowY !== "visible" && heading.scrollHeight > heading.clientHeight)) {
        errors.push("clipped page title")
      }
      const refresh = fits(main.querySelector("header button[data-refresh][aria-label]"), "refresh")
      if (pageTitle.bottom <= refresh.top || pageTitle.top >= refresh.bottom || pageTitle.right > refresh.left) {
        errors.push("refresh outside title row")
      }
      const limits = main.querySelector('[data-testid="member-limits"]')
      const title = fits(limits.querySelector("h2"), "limits title")
      const link = fits(limits.querySelector('a[href="/usage"]'), "details link")
      if (title.bottom <= link.top || title.top >= link.bottom || title.right > link.left) errors.push("limits header rows")
      // The demo member's monthly card carries the same spend as the summary.
      // Check that it fits below the title and the link to the full report.
      const month = limits.querySelector('article[data-period="monthly"]')
      const card = fits(month, "monthly limit")
      if (card.top < Math.max(title.bottom, link.bottom)) errors.push("overlapping monthly limit")
      for (const limit of limits.querySelectorAll("article[data-period]")) {
        const left = limit.querySelector("h3")
        const usage = limit.querySelector(":scope > div:last-of-type > span:first-child")
        fits(left, "remaining amount")
        fits(usage, "limit amount")
        if (!/\$\d/.test(left.textContent) || usage.textContent.match(/\$\d/g)?.length !== 2) {
          errors.push("missing remaining, spent or limit amount")
        }
      }
    }
    if (path === "/changes") {
      const value = visible("tbody td span").find(el => el.textContent.endsWith("InfrastructureOperationsInternational"))
      fits(value, "new value")
    }
    if (path === "/traces?q=layout") {
      const row = main.querySelector('[data-request-id="req-layout"]').closest("tr")
      const name = visible("tbody td span").find(el => el.textContent === "Platform Engineering and Reliability Operations")
      if (!name || name.scrollWidth <= name.clientWidth || getComputedStyle(name).textOverflow !== "ellipsis") {
        errors.push("long member name is not shortened")
      }
      const time = row.querySelector("p time")
      const clock = fits(time, "request time")
      if (time.getClientRects().length !== 1 || !/^\d{2}:\d{2}:\d{2}$/.test(time.textContent)) errors.push("incomplete request time")
      const duration = visible("tbody td span").find(el => el.textContent === (lang === "en" ? "348 ms" : "348 毫秒"))
      if (!duration || getComputedStyle(duration).whiteSpace !== "nowrap") errors.push("duration and unit can split")
      else {
        const elapsed = fits(duration, "duration")
        if (duration.getClientRects().length !== 1 || elapsed.bottom <= clock.top || elapsed.top >= clock.bottom) {
          errors.push("duration or unit wrapped")
        }
      }
    }
  }
  return { headings: headings.length, controls: controls.length + chips.length, errors }
}

// Minimal DevTools Protocol transport over private pipes inherited by this
// child Chromium. Each command or navigation has a bounded wait.
function devtools(browser, origin) {
  const events = new EventEmitter()
  const [input, output] = browser.stdio.slice(3)
  let sequence = 0, sessionId, buffer = ""
  const wait = async event => {
    const timer = AbortSignal.timeout(commandTimeout)
    const signal = AbortSignal.any([stopped.signal, timer])
    try {
      return (await once(events, event, { signal }))[0]
    } catch (error) {
      if (!shots || !timer.aborted || stopped.signal.aborted) throw error
      throw new Error("Chromium did not respond within " + commandTimeout / 1000 + " seconds" + timeoutHint)
    }
  }
  const write = (id, method, params) => input.write(JSON.stringify({ method, params, id, sessionId }) + "\0")
  async function send(method, params = {}) {
    const id = ++sequence
    const reply = wait(String(id))
    write(id, method, params)
    const { result, error } = await reply
    if (error) throw new Error(method + " failed (" + error.code + ")")
    return result
  }
  output.setEncoding("utf8").on("data", data => {
    const lines = (buffer + data).split("\0")
    buffer = lines.pop()
    for (const line of lines) {
      let message
      try { message = JSON.parse(line) } catch { return fail(new Error("Invalid Chromium response")) }
      if (message.method === "Fetch.requestPaused") {
        const { requestId, request } = message.params
        const url = new URL(request.url)
        if (url.origin !== origin) return fail(new Error("Blocked non-demo request"))
        const data = !shots && auditFixture(url)
        if (data) {
          write(++sequence, "Fetch.fulfillRequest", {
            requestId, responseCode: 200, responseHeaders: [{ name: "Content-Type", value: "application/json" }],
            body: Buffer.from(JSON.stringify(data)).toString("base64"),
          })
          continue
        }
        // Asset requests can arrive in parallel while navigation is pending.
        write(++sequence, "Fetch.continueRequest", { requestId })
      } else if (message.error && !events.listenerCount(String(message.id))) {
        fail(new Error("Failed to continue a demo request"))
      } else {
        events.emit(message.method || String(message.id), message)
      }
    }
  })
  return {
    send,
    events,
    async start() {
      const { targetId } = await send("Target.createTarget", { url: "about:blank" })
      sessionId = (await send("Target.attachToTarget", { targetId, flatten: true })).sessionId
      await send("Page.enable")
      await send("Emulation.setEmulatedMedia", {
        features: [{ name: "prefers-reduced-motion", value: "reduce" }],
      })
      await send("Fetch.enable", { patterns: [{ urlPattern: "http*" }] })
    },
    async go(url) {
      assert.equal(new URL(url).origin, origin)
      await Promise.all([wait("Page.loadEventFired"), send("Page.navigate", { url })])
    },
    leave: () => Promise.all([wait("Page.loadEventFired"), send("Page.navigate", { url: "about:blank" })]),
    async run(expression) {
      const { result, exceptionDetails } = await send("Runtime.evaluate", { expression, awaitPromise: true, returnByValue: true })
      if (exceptionDetails) throw new Error(exceptionDetails.exception.description.split("\n")[0])
      return result.value
    },
    install: source => send("Page.addScriptToEvaluateOnNewDocument", { source }),
    clearSession: () => send("Network.clearBrowserCookies"),
    reload: () => Promise.all([wait("Page.loadEventFired"), send("Page.reload")]),
    type: text => send("Input.insertText", { text }),
    async key(key, windowsVirtualKeyCode) {
      for (const type of ["keyDown", "keyUp"]) await send("Input.dispatchKeyEvent", { type, key, windowsVirtualKeyCode })
    },
    resize: width => send("Emulation.setDeviceMetricsOverride", {
      width, height: width === 375 ? 812 : 900, deviceScaleFactor: 1, mobile: false,
    }),
  }
}

async function exercise(page, origin) {
  await page.start()
  if (shots) return shots.capture(page, origin, limits)
  await page.go(origin + "/auth/login")
  const login = await page.run('[...document.links].find(a => a.textContent.includes("Alice Admin"))?.href')
  assert(login, "Missing demo administrator")
  await page.go(login)
  if (process.argv.includes("--history")) {
    const { checkHistory } = await import("./portal-history.mjs")
    return checkHistory(page, origin)
  }

  let scenarios = 0, headings = 0, controls = 0
  const failures = []
  if (process.argv.includes("--rows")) {
    const { checkRows } = await import("./portal-rows.mjs")
    return checkRows(page, origin)
  }
  for (const lang of ["en", "zh-CN"]) for (const theme of ["light", "dark"]) {
    await page.run('localStorage.setItem("tollarch-lang","' + lang + '"); localStorage.setItem("tollarch-theme","' + theme + '")')
    for (const [path, testId] of views) {
      await page.go(origin + path)
      const widths = path === "/vendors/new" ? [1360, 1200, 900, 899, 758, 640, 375] : [1360, 375]
      for (const width of widths) {
        const label = [lang, theme, width, path].join(" ")
        const context = JSON.stringify({ path, testId, lang, theme, width })
        await page.resize(width)
        try {
          const result = await page.run("(" + measure + ")(" + context + ")")
          controls += result.controls
          headings += result.headings
          scenarios++
          for (const error of result.errors) failures.push(label + " " + error)
        } catch (error) {
          throw new Error(label + " " + error.message)
        }
      }
    }
    console.log(lang, theme, views.size, "views × 2 widths + 5 provider catalog widths")
  }
  console.log(scenarios, "scenarios,", headings, "headings,", controls, "controls")
  assert(!failures.length, failures.join("\n"))
}

const [server = "bin/tollarch-server", chromium = "chromium"] = process.argv.slice(2)
// Cancel startup and in-flight commands through the same path. Keep these
// handlers installed until both children have exited and the profile is gone.
const stopped = new AbortController()
const fail = error => stopped.abort(error)
for (const [name, code] of [["SIGINT", 130], ["SIGTERM", 143]]) {
  process.on(name, () => {
    process.exitCode = code
    fail(new Error("Interrupted by " + name))
  })
}
const dir = await mkdtemp(join(tmpdir(), "tollarch-layout-"))
const children = []
async function launch(executable, args, stdio) {
  stopped.signal.throwIfAborted()
  const env = { HOME: dir, TMPDIR: dir, PATH: process.env.PATH }
  const child = spawn(executable, args, { env, stdio })
  await once(child, "spawn")
  children.push(child)
  child.on("error", fail)
  child.once("exit", () => fail(new Error("Child process exited")))
  for (const stream of child.stdio) stream?.on("error", fail)
  return child
}
try {
  const browser = await launch(chromium, [
    ...(shots ? ["--deterministic-mode", "--disable-gpu", "--disable-partial-raster", "--force-color-profile=srgb"] : []),
    "--headless", "--disable-background-networking", "--disable-component-update",
    "--disable-sync", "--no-first-run", "--no-default-browser-check",
    "--remote-debugging-pipe", "--user-data-dir=" + join(dir, "profile"), "about:blank",
  ], ["ignore", "ignore", "ignore", "pipe", "pipe"])
  const demo = await launch(server, ["--demo", "-listen", "127.0.0.1:0", ...(shots ? ["-demo-time", shots.stamp] : [])], ["ignore", "pipe", "ignore"])
  // The demo also prints credentials. Never pass its output through to logs.
  const lines = createInterface({ input: demo.stdout })
  const origin = await new Promise((resolve, reject) => {
    const timeout = setTimeout(() => {
      reject(new Error("The demo printed no address within " + commandTimeout / 1000 + " seconds" + timeoutHint))
    }, commandTimeout).unref()
    stopped.signal.throwIfAborted()
    stopped.signal.addEventListener("abort", () => reject(stopped.signal.reason), { once: true })
    lines.on("error", fail)
    lines.on("close", () => reject(new Error("Missing demo URL")))
    lines.on("line", line => {
      const match = /^\s*Open\s+http:\/\/localhost:(\d+)$/.exec(line)
      if (match) {
        clearTimeout(timeout)
        resolve("http://localhost:" + match[1])
      }
    })
  })
  await exercise(devtools(browser, origin), origin)
} catch (error) {
  // An uncaught AbortError would replace the signal's exit status with 1.
  if (process.exitCode !== 130 && process.exitCode !== 143) throw error
} finally {
  for (const child of children.reverse()) {
    if (child.exitCode != null || child.signalCode) continue
    const exited = once(child, "exit")
    child.kill()
    await Promise.race([exited, delay(3000, null, { ref: false })])
    if (child.exitCode == null && !child.signalCode) {
      child.kill("SIGKILL")
      await exited
    }
  }
  await rm(dir, { recursive: true, force: true, maxRetries: 3 })
}
