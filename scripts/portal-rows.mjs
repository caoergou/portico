// Browser regression for links in lists. Run through test_portal_layout.mjs --rows.
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"

function fixtures() {
  const demo = window.fetch
  window.fetch = async (input, options) => {
    const path = new URL(input.url ?? input, location.href).pathname
    if (path === "/admin/api/suppliers/test") {
      if (location.pathname.startsWith("/models/")) {
        window.directoryOffline = true
      } else {
        window.probes = (window.probes || 0) + 1
        await new Promise(resolve => { window.finishTest = resolve })
      }
      return Response.json({ passed: true, works: true, results: [{
        route_id: "route-65", protocol: "openai-chat", request_id: "sample", ok: true,
        test: true, at: "2026-12-23T12:00:00Z", elapsed_ms: 180,
      }] })
    }
    if (path === "/admin/api/channels" && window.directoryOffline) return Response.json({}, { status: 503 })
    const reply = await demo(input, options)
    const sample = location.pathname.startsWith("/models/") || location.search === "?show=unpriced"
    if (path !== "/admin/api/channels" || !sample) return reply
    // Enough models for a second filtered page. Include reserved URL characters.
    const data = await reply.json()
    const base = data.channels[0]
    data.groups.push({ name: "Reviewers", admin: false, member_count: 1 })
    for (let i = 0; i < 80; i++) {
      const key = (i === 0 ? "Other" : "Sample") + "/A+B #" + i
      const id = "route-" + i
      data.channels.push({ ...base, public_model: key, id })
      data.channel_status[id] = data.channel_status[base.id]
      data.route_stats[id] = data.route_stats[base.id]
      data.model_clients[key] = { ...data.model_clients[base.public_model], model: key }
      data.model_summaries[key] = { ...data.model_summaries[base.public_model], public_model: key,
        member_groups: i === 2 ? [] : ["Reviewers"],
        speed_status: "no_stream", total_p50_ms: 180, unpriced_effect: i === 1 ? undefined : "refused" }
    }
    return Response.json(data)
  }
}

export async function checkRows(page, origin) {
  await page.send("Page.addScriptToEvaluateOnNewDocument", { source: "(" + fixtures + ")()" })
  const run = expression => page.run(expression)
  const until = async expression => {
    const end = Date.now() + 18000
    while (Date.now() < end) {
      if (await run("Boolean(" + expression + ")")) return
      await delay(50)
    }
    assert.fail("Not reached: " + expression)
  }
  const key = async (key, windowsVirtualKeyCode) => {
    for (const type of ["keyDown", "keyUp"]) await page.send("Input.dispatchKeyEvent", { type, key, windowsVirtualKeyCode })
  }
  // Dispatch a real press and release so the popover can detect an outside click.
  const click = async selector => {
    const point = await run("(" + (button => {
      const { x, y, width, height } = button.getBoundingClientRect()
      return { x: x + width / 2, y: y + height / 2 }
    }) + ")(" + selector + ")")
    for (const type of ["mousePressed", "mouseReleased"]) {
      await page.send("Input.dispatchMouseEvent", { type, button: "left", clickCount: 1, ...point })
    }
  }
  const row = i => "document.querySelector('[data-model-row=\"Sample/A+B #" + i + "\"]')"
  const link = i => row(i) + "?.querySelector('a[data-model]')"
  const list = "document.querySelector('[data-testid=models-page]')"
  const search = "document.querySelector('main input[type=search]')"
  const group = list + ".querySelector('[data-filter=group]')"
  const selected = "Sample/A+B #65"
  const path = "/models/" + encodeURIComponent(selected)
  // On a phone the time details can cover the address. Use separate columns
  // so a real click always lands on the intended control.
  await page.resize(1360)
  await page.go(origin + "/traces")
  const record = "document.querySelector('main tr:has([data-request-id]) button[data-slot=popover-trigger]:not(:has(time))')?.closest('tr')"
  const preview = part => `[...${record}.querySelectorAll('button[data-slot=popover-trigger]${part}')].find(b => b.getClientRects().length)`
  const time = preview(":has(time)"), ip = preview(":not(:has(time))")
  await until(record)
  await until(ip)
  await run(time + ".scrollIntoView({ block: 'center' })")
  const active = "document.querySelectorAll('[role=dialog][data-state=open]')"
  for (const button of [time, ip, time]) {
    await click(button)
    await until(button + ".getAttribute('aria-expanded') === 'true' && " + active + ".length === 1")
    assert.equal(await run("new URLSearchParams(location.search).has('id')"), false)
  }
  await key("Escape", 27)
  await until("!document.querySelector('[role=dialog]') && document.activeElement === " + time)
  console.log("Switching from request time to IP and back passed")

  await checkHover(page, origin)
  for (const width of [1360, 375]) {
    await page.resize(width)
    await page.go(origin + "/models?show=unpriced")
    await until(row(2))
    await run(search + ".focus()")
    await page.send("Input.insertText", { text: "Sample" })
    await until(row(51))
    const trigger = width === 375 ? list + ".querySelector('[data-filter-sheet]')" : group
    await run(trigger + ".focus()")
    await until("document.activeElement === " + trigger)
    await key(" ", 32)
    if (width === 375) {
      const select = "document.querySelector('[role=dialog] select[data-filter-input=group]')"
      await until(select)
      await run(select + ".focus()")
      await key("End", 35)
      await until(select + "?.selectedOptions[0]?.textContent === 'Reviewers'")
      await run("document.querySelector('[data-filter-show]').focus()")
      await key(" ", 32)
      await until("!document.querySelector('[role=dialog]')")
    } else {
      // The short list keeps focus and names the highlighted option.
      await until("document.activeElement?.getAttribute('role') === 'listbox'")
      const active = "document.getElementById(document.activeElement.getAttribute('aria-activedescendant'))"
      const first = await run(active + ".id")
      await key("ArrowDown", 40)
      await until(active + "?.id && " + active + ".id !== " + JSON.stringify(first))
      await key("End", 35)
      await until(active + "?.textContent === 'Reviewers'")
      await key("Enter", 13)
    }
    await until(group + "?.dataset.value === 'Reviewers'")
    await until("document.activeElement === " + trigger)
    await until(row(52))
    await run("document.querySelector('main nav button:last-child').click()")
    await until(row(65))
    assert.equal(await run(link(65) + "?.getAttribute('href')"), path)
    assert.equal(await run(link(65) + ".textContent"), selected)
    assert.equal(await run(link(65) + ".hasAttribute('aria-haspopup')"), false)
    await page.send("Input.dispatchMouseEvent", { type: "mouseMoved", x: 1, y: 1 })
    await run(link(65) + ".focus()")
    await key("ArrowDown", 40)
    assert.equal(await run("document.activeElement === " + link(66)), true)
    await key("ArrowUp", 38)
    assert.equal(await run("document.activeElement === " + link(65)), true)
    assert.equal(await run("getComputedStyle(document.activeElement).textDecorationLine"), "underline")
    await run(row(65) + ".scrollIntoView({block:'center'})")
    const top = await run(list + ".scrollTop")
    assert(top > 0)
    const retry = list + ".querySelector('[data-state=error] button')"
    for (const action of ["Enter", "forward", "row", "retry"]) {
      if (action === "Enter") await key("Enter", 13)
      else if (action === "forward") await run("history.forward()")
      else await run(row(65) + ".querySelector('p').click()")
      await until("location.pathname === " + JSON.stringify(path) + " && document.querySelector('[data-testid=model-detail-page]')")
      assert.equal(await run(list + ".scrollTop"), 0)
      if (action === "row") {
        // A pending read can leave a taller page even after the activity report arrives.
        await until("document.querySelector('[data-model-activity] [data-state=empty]')")
        await until("!" + list + ".querySelector('[data-state=loading]')")
        await run(list + ".scrollTop = 120")
        // Let fonts and the detail layout settle before comparing positions.
        await run("document.fonts.ready.then(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done))))")
        const reading = await run(list + ".scrollTop")
        if (width === 375) assert(reading > 0)
        // Seven days is the default. Exercise a change and the return to it.
        for (const period of ["30d", "7d"]) {
          await run("history.replaceState(history.state, '', location.pathname + '?period=" + period + "')")
          await run("dispatchEvent(new PopStateEvent('popstate'))")
          await until("document.querySelector('[data-model-activity] [data-filter=range]')?.dataset.value === '" + period + "'")
          await until("document.querySelector('[data-model-activity] [data-state=empty]')")
          await until("!" + list + ".querySelector('[data-state=loading]')")
          await delay(100)
          assert.equal(await run(list + ".scrollTop"), reading)
        }
      }
      // A failed refresh on the detail page leaves no directory to restore on Back.
      if (action === "retry") {
        await run(list + ".querySelector('[data-test-supplier]').click()")
        await until(retry)
      }
      await run("history.back()")
      if (action === "retry") {
        await until("location.pathname === '/models' && " + retry)
        await run("window.directoryOffline = false")
        await run(retry + ".click()")
      }
      await until(link(65))
      assert.equal(await run(search + ".value"), "Sample")
      assert.equal(await run(group + ".dataset.value"), "Reviewers")
      assert.equal(await run(group + ".lastElementChild.textContent"), "Reviewers")
      assert.equal(await run("document.querySelector('[data-model-row]').dataset.modelRow"), "Sample/A+B #53")
      assert.equal(await run(list + ".scrollTop"), top)
      assert.equal(await run("document.activeElement === " + link(65)), true)
    }
    // A later retry in the list should not restore a previously opened model.
    await run("window.directoryOffline = true")
    await run(list + ".querySelector('header button[aria-label=Refresh]').click()")
    await until(retry)
    await run("window.directoryOffline = false")
    await run(retry + ".click()")
    await until(link(65))
    assert.equal(await run("document.activeElement === " + link(65)), false)
    await run(row(65) + ".scrollIntoView({block:'center'})")
    // A selection, modifiers, the timer and the quick test all leave the list open.
    const entries = await run("history.length")
    await run("getSelection().selectAllChildren(" + row(65) + ".querySelector('p'))")
    await run(row(65) + ".querySelector('p').click()")
    assert.equal(await run("location.pathname"), "/models")
    await run("getSelection().removeAllRanges()")
    for (const event of [{ ctrlKey: true }, { metaKey: true }, { type: "auxclick", button: 1 }, { type: "contextmenu", button: 2 }]) {
      const intercepted = await run("(" + ((name, init) => {
        const event = new MouseEvent(init.type || "click", { bubbles: true, cancelable: true, ...init })
        let canceled
        document.addEventListener(event.type, e => { canceled = e.defaultPrevented; e.preventDefault() }, { once: true })
        name.dispatchEvent(event)
        return canceled
      }) + ")(" + link(65) + ", " + JSON.stringify(event) + ")")
      assert.equal(intercepted, false)
    }
    await run(row(65) + ".querySelector('[data-total-time]').click()")
    await until("document.querySelector('[role=tooltip]')")
    await key("Escape", 27)
    const test = row(65) + ".querySelector('[data-quick-test]')"
    await run(test + ".click()")
    await until("window.finishTest && " + test + ".disabled")
    // A second click while disabled must not fall through to the row.
    await click(test)
    assert.equal(await run("location.pathname"), "/models")
    await run("window.finishTest()")
    await until("window.probes === 1 && " + row(65) + "?.querySelector('[data-test-record]')")
    assert.equal(await run("location.pathname"), "/models")
    assert.equal(await run("history.length"), entries)
    await run(row(65) + ".querySelector('[data-test-record]').click()")
    await until("location.pathname === '/traces' && location.search === '?id=sample'")
    console.log(width, "model links, keyboard, actions and filtered scroll restoration")
  }
}

async function checkHover(page, origin) {
  const routes = {
    models: "[data-model-row]", vendors: "[data-testid=vendor-account]", people: "tr[data-row]",
    traces: "tr:has([data-request-id])", usage: "tr[data-request-id]", connect: "#my-models tr[data-model]",
  }
  for (const [path, selector] of Object.entries(routes)) {
    await page.go(origin + "/" + path)
    // Group and budget reads can shift the first member below the cursor.
    // Check the actual hit target before sampling the row's hover styles.
    const end = Date.now() + 15000
    while (Date.now() < end) {
      const point = await page.run("(" + (selector => {
        const row = document.querySelector(selector)
        if (!row) return null
        row.scrollIntoView({ block: "center" })
        const { x, y, height } = row.getBoundingClientRect()
        return { x: x + 6, y: y + height / 2 }
      }) + ")(" + JSON.stringify(selector) + ")")
      if (point) await page.send("Input.dispatchMouseEvent", { type: "mouseMoved", ...point })
      await delay(200)
      if (await page.run("document.querySelector(" + JSON.stringify(selector) + ")?.matches(':hover')")) break
    }
    const style = await page.run("(" + (selector => {
      const row = document.querySelector(selector), name = row.querySelector("[data-row-title]")
      return [row.matches(":hover"), getComputedStyle(row).cursor, getComputedStyle(row).backgroundColor !== "rgba(0, 0, 0, 0)",
        name && getComputedStyle(name).textDecorationLine, getComputedStyle(row.closest("table")?.querySelector("thead") || document.querySelector("main h1")).cursor !== "pointer"]
    }) + ")(" + JSON.stringify(selector) + ")")
    assert.deepEqual(style, [true, "pointer", true, "underline", true], path)
    if (path === "usage") {
      const inert = await page.run("(" + (selector => {
        const table = document.createElement("table")
        const outer = table.insertRow()
        const inner = document.createElement("table")
        inner.append(document.querySelector(selector).cloneNode(true))
        outer.insertCell().append(inner)
        document.body.append(table)
        const cursor = getComputedStyle(outer).cursor
        table.remove()
        return cursor
      }) + ")(" + JSON.stringify(selector) + ")")
      assert.notEqual(inert, "pointer", "a nested record does not activate its enclosing row")
    }
  }
}
