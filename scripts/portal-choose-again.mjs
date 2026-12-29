import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"

// Somebody changes the contract while an administrator chooses an official price. The
// save is refused, and the note that asks for another choice has to be on the screen,
// not under the header, without any scrolling by the person.
export async function checkChooseAgain(page, origin) {
  const api = (method, path, body) => page.run(`fetch(${JSON.stringify(path)}, { method: ${JSON.stringify(method)}, headers: { "Content-Type": "application/json" }, body: ${JSON.stringify(body && JSON.stringify(body)) ?? "undefined"} })
    .then(async r => { if (!r.ok) throw new Error(${JSON.stringify(method + " " + path)} + " " + r.status); return r.json() })`)
  const until = async (selector, what = selector) => {
    for (let i = 0; i < 100; i++) {
      if (await page.run(`!!document.querySelector(${JSON.stringify(selector)})`)) return
      await delay(100)
    }
    throw new Error("Missing " + what)
  }
  const id = "relay-example", form = "[data-supplier-settings]"
  const contract = rate_micros => ({ currency: "CNY", rate_micros })
  await api("POST", "/admin/api/connections", { id, name: "Example relay", base_url: "https://relay.example.test/v1", billing_mode: "paygo", cost_factor_bps: 9000, official_pricing: contract(7200000),
    deployments: ["gpt-6.2-sol", "deepseek-v4-pro-0813", "qwen3.8-max"].map((name, i) => ({ id: "relay-" + i, name, protocol: "openai-chat", public_model: "relay-" + name, upstream_model: name })) })
  const change = async rate => {
    const { connections } = await api("GET", "/admin/api/connections")
    await api("PUT", "/admin/api/connections/" + id, { ...connections.find(c => c.id === id), official_pricing: contract(rate) })
  }
  // The middle of its first and last line belong to the note itself, so nothing covers it.
  const place = () => page.run(`(() => {
    const note = document.querySelector("[data-choose-again]"), { top, bottom, left } = note.getBoundingClientRect()
    return { top, bottom, height: innerHeight, open: [top + 8, bottom - 8].every(y => note.contains(document.elementFromPoint(left + 8, y))) }
  })()`)
  for (const lang of ["en", "zh-CN"]) for (const [width, height] of [[1280, 800], [390, 844]]) {
    await page.send("Emulation.setDeviceMetricsOverride", { width, height, deviceScaleFactor: 1, mobile: false })
    await page.run(`localStorage.setItem("portico-lang", ${JSON.stringify(lang)})`)
    await change(7200000)
    await page.go(origin + "/vendors/" + id)
    await until('[data-testid="vendor-row"]')
    await page.run(`[...document.querySelectorAll('[data-testid="vendor-row"]')].find(n => n.innerText.includes("deepseek")).querySelector('[data-testid="vendor-price"]').click()`)
    await until(form + ' input[value^="list:"]')
    await page.run(`document.querySelector('${form} input[value^="list:"]').click()`)
    await change(14400000)
    await page.run(`(() => { const save = document.querySelector("[data-save-supplier]"); save.scrollIntoView({ block: "center" }); save.focus(); save.click() })()`)
    for (const step of ["[data-keep-draft]", form + ":not(:has([data-draft-review]))"]) {
      await until(step)
      await until("[data-choose-again]")
      await delay(200)
      const at = await place()
      assert(at.top >= 0 && at.bottom <= at.height && at.open, `${lang} ${width}: the note is out of view at ${step}: ${JSON.stringify(at)}`)
      console.log(lang, width, step, JSON.stringify(at))
      await page.run('document.querySelector("[data-keep-draft]")?.click()')
    }
  }
}
