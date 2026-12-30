// Shared by the screenshot command and test_portal_layout.mjs --shots. Keep timers and cookies on
// real time. Dates without an argument use the instant that seeded the demo.
import { writeFile } from "node:fs/promises"
import { setTimeout as delay } from "node:timers/promises"
import { join } from "node:path"
import pages from "./fixtures/console-pages.json" with { type: "json" }

export const stamp = "2026-12-15T10:00:00Z"

// Leave time for a page to report a specific failure before the browser command expires.
export function shotTimeouts(env = process.env) {
  const raw = env.SHOTS_TIMEOUT_SECONDS ?? "20"
  const seconds = Number(raw)
  if (!/^[0-9]+$/.test(raw) || seconds < 20 || seconds > 300) {
    throw new Error("SHOTS_TIMEOUT_SECONDS must be an integer from 20 to 300.")
  }
  return { command: seconds * 1000, content: seconds * 500, requests: seconds * 750 }
}

function freeze(instant) {
  const Native = Date, now = Native.parse(instant)
  window.Date = new Proxy(Native, {
    apply: () => new Native(now).toString(),
    construct: (target, args, type) => Reflect.construct(target, args.length ? args : [now], type),
    get: (target, key) => key === "now" ? () => now : target[key],
  })
}

async function waitForContent(timeout) {
  const ready = () => document.querySelector("main h1")?.innerText.trim() &&
    !document.querySelector('main [aria-busy=true],main [data-state=loading],main [data-slot=skeleton]')
  const end = performance.now() + timeout
  while (!ready() && performance.now() < end) await new Promise(r => setTimeout(r, 50))
  if (!ready() || !document.querySelector("main h1").checkVisibility({ visibilityProperty: true })) {
    throw new Error("missing heading or unfinished page")
  }
}

async function inspect({ path, width, lang, theme }) {
  // Commands and settings show the ephemeral port. Show a fixed example in
  // the picture only, without changing the address used for any request.
  const texts = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
  while (texts.nextNode()) {
    const node = texts.currentNode
    if (node.data.includes(location.host)) node.data = node.data.replaceAll(location.host, "localhost:8080")
  }
  await document.fonts.ready
  await new Promise(requestAnimationFrame)
  await new Promise(requestAnimationFrame)
  const root = document.documentElement
  if (location.pathname !== path || root.lang !== lang || root.style.colorScheme !== theme || innerWidth !== width ||
      document.querySelector('main [data-state=error]')) throw new Error("wrong page, language, theme, size or error state")
  const main = document.querySelector("main")
  for (const el of [root, main, main.querySelector("header")?.parentElement]) {
    if (el && el.scrollWidth > el.clientWidth) throw new Error("horizontal scrolling on " + el.localName)
  }
  for (const el of document.body.querySelectorAll("*")) {
    if (!(el instanceof HTMLElement) || el.closest(".sr-only") || !el.checkVisibility({ visibilityProperty: true, opacityProperty: true })) continue
    const box = el.getBoundingClientRect()
    if (!box.width || !box.height || (box.left >= -0.5 && box.right <= width + 0.5)) continue
    // A code sample or chart can scroll inside its own viewport.
    let parent = el.parentElement
    while (parent && parent !== main && parent !== document.body && getComputedStyle(parent).overflowX === "visible") {
      parent = parent.parentElement
    }
    if (parent && parent !== main && parent !== document.body && parent.scrollWidth > parent.clientWidth &&
        ["auto", "scroll"].includes(getComputedStyle(parent).overflowX)) continue
    throw new Error("outside viewport: " + el.localName + "." + el.className + " at " + box.left + ".." + box.right)
  }
}

// Who the browser is signed in as. A failed sign-in can end on any page.
const whoami = async () => {
  const response = await fetch("/portal/api/me")
  return response.ok ? (await response.json()).principal?.user : ""
}

export async function capture(page, origin, limits = shotTimeouts()) {
  const filter = process.env.PAGES ? process.env.PAGES.split(",") : null
  const name = path => path.slice(1).replaceAll("/", "-")
  for (const key of filter || []) {
    if (!Object.values(pages).flat().some(path => name(path) === key)) throw new Error("Unknown page " + key)
  }
  await page.send("Emulation.setTimezoneOverride", { timezoneId: "UTC" })
  await page.install("(" + freeze + ")(" + JSON.stringify(stamp) + ")")
  await page.send("Network.enable")
  await page.send("Network.setCacheDisabled", { cacheDisabled: true })
  await page.send("Runtime.enable")
  // A heading can appear before any of the parallel reads on Inbox has
  // finished. Wait for the responses and a quiet interval for React to paint.
  const pending = new Map()
  let last = 0
  page.events.on("Network.requestWillBeSent", ({ params }) => {
    // A navigation discards the previous document and its outstanding reads.
    if (params.type === "Document") pending.clear()
    if (params.type === "Fetch" || params.type === "XHR") {
      pending.set(params.requestId, new URL(params.request.url).pathname)
    }
  })
  for (const event of ["Network.loadingFinished", "Network.loadingFailed"]) {
    page.events.on(event, ({ params }) => {
      pending.delete(params.requestId)
      last = Date.now()
    })
  }
  async function settled() {
    const end = Date.now() + limits.requests
    do {
      await delay(75)
      if (Date.now() > end) throw new Error("requests did not finish: " + [...pending.values()].join(", "))
    } while (pending.size || Date.now() - last < 250)
  }
  const errors = []
  page.events.on("Runtime.exceptionThrown", () => errors.push("uncaught exception"))
  page.events.on("Runtime.consoleAPICalled", ({ params }) => {
    if (params.type === "error" || params.type === "assert") errors.push("console." + params.type)
  })
  page.events.on("Network.responseReceived", ({ params: { response } }) => {
    if (response.status >= 400) errors.push(response.status + " " + new URL(response.url).pathname)
  })
  page.events.on("Network.loadingFailed", ({ params }) => errors.push(params.type + " " + params.errorText))
  // What the page before still reports must not count for the next one.
  async function leave() {
    await page.leave()
    errors.length = 0
  }
  const content = () => page.run("(" + waitForContent + ")(" + limits.content + ")")
  for (const [user, routes] of Object.entries(pages)) {
    const selected = routes.filter(path => !filter || filter.includes(name(path)))
    if (!selected.length) continue
    try {
      await page.clearSession()
      await leave()
      await page.go(origin + "/auth/login?user=" + user)
      // The session exists now. The page it leads to need not be in the pictures.
      if (await page.run("(" + whoami + ")()") !== user) throw new Error("sign-in failed")
    } catch (error) {
      const path = await page.run("location.pathname").catch(() => "/auth/login")
      throw new Error(user + " " + path + ": " + (errors.join(", ") || error.message))
    }
    for (const path of selected) for (const [width, lang, theme] of [[1440, "en", "light"], [375, "zh-CN", "dark"]]) {
      const label = user + " " + path + " " + width
      // The version before a repair may have the very defect. Show it.
      const defect = error => {
        if (!process.env.BASELINE) throw error
        console.warn("before, " + label + ": " + error.message)
      }
      try {
        await page.resize(width)
        if (process.env.BASELINE) {
          await page.run('localStorage.setItem("portico-lang","' + lang + '"); localStorage.setItem("portico-theme","' + theme + '")')
        }
        await page.run('localStorage.setItem("tollarch-lang","' + lang + '"); localStorage.setItem("tollarch-theme","' + theme + '")')
        await leave()
        await page.go(origin + path)
        await content().then(settled).then(content).catch(defect)
        await page.run("(" + inspect + ")(" + JSON.stringify({ path, width, lang, theme }) + ")").catch(defect)
        const { data } = await page.send("Page.captureScreenshot", { format: "png" })
        if (errors.length) defect(new Error(errors.splice(0).join(", ")))
        await writeFile(join(process.env.OUT, name(path) + "-" + width + ".png"), Buffer.from(data, "base64"))
        console.log(label)
      } catch (error) {
        throw new Error(label + ": " + (errors.join(", ") || error.message))
      }
    }
  }
}
