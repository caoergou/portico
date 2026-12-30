// Browser regression for list history. Run through test_portal_layout.mjs --history.
// Fixture only the reads that need more than one page, including after a reload.
import assert from "node:assert/strict"
import { setTimeout as delay } from "node:timers/promises"

function fixtures() {
  const fetchDemo = window.fetch
  const time = "2026-12-23T11:00:00.000Z"
  const end = "2026-12-23T12:00:00.000Z"
  const items = fn => Array.from({ length: 85 }, (_, i) => fn(i + 1))
  window.fetch = async (input, options) => {
    const { pathname, searchParams: q } = new URL(input.url ?? input, location.href)
    if (pathname === "/admin/api/stats/health-history") {
      return Response.json({ as_of: time, truncated: false, events: [
        { id: 1, time, state: "healthy", name: "Demo", model: "demo", request_id: "req+direct/1" },
      ] })
    }
    if (pathname === "/admin/api/audit") {
      if (q.get("kind") === "config") {
        const limit = Number(q.get("limit")), offset = Number(q.get("offset"))
        // "Member" stands for the kinds member and person. "principal" is the
        // kind of older records and has an option of its own, "Account".
        const events = items(i => ({
          id: String(i), actor: "demo", action: "person.restore", target_kind: ["member", "person", "principal"][i % 3],
          target_name: "A+B " + i, created_at: time,
        }))
        events.unshift({ ...events[0], id: "0", target_kind: "group", target_name: "A+B other" })
        // Filtered as the gateway does it: a kind too many or too few moves every row.
        const kinds = q.get("target_kind")?.split(",")
        if (kinds) events.splice(0, events.length, ...events.filter(e => kinds.includes(e.target_kind)))
        window.changeQuery = q.toString()
        return Response.json({ events: events.slice(offset, offset + limit), total: events.length, limit, offset })
      }
      const row = request_id => ({ request_id, time, user: "demo", capability: "model:demo", status: "ok" })
      if (q.get("request_id")) return Response.json({ rows: [row(q.get("request_id"))], matched: 1 })
      const counts = { calls: 85, failed: 0, unknown: 0 }
      const offset = Number(q.get("offset"))
      const rows = items(i => row("req-" + i)).slice(offset, offset + 50)
      window.auditQuery = q.toString()
      return Response.json({ rows, matched: 85, summary: { ...counts, buckets: [{ time, end, ...counts }] },
        hidden_tests: 0, unknown_origin: 0, choices: { models: ["demo"], accounts: [] } })
    }
    if (pathname === "/portal/api/models") return Response.json({
      // Search matches two of every three IDs. The first hit on page two is 76.
      models: items(i => ({ id: (i % 3 ? "A+B " : "Other ") + i, name: "Model", availability: "ready", modalities: { input: ["text"] },
        video: { accepted: i % 3 > 0, catalog_supported: true, route_allowed: i % 3 > 0, probe_status: "unknown" } })),
    })
    if (pathname === "/admin/api/people") return Response.json({
      people: items(i => ({ user: "user" + i, name: "A+B " + i, source: "config", groups: ["team"], calls: 0, pending_cost_rows: 0, spent: {} })),
    })
    return fetchDemo(input, options)
  }
}

export async function checkHistory(page, origin) {
  await page.install("(" + fixtures + ")()")
  const run = expression => page.run(expression)
  const visit = path => page.go(origin + path)
  const find = selector => "document.querySelector(" + JSON.stringify(selector) + ")"
  const until = async condition => {
    const deadline = Date.now() + 18000
    while (Date.now() < deadline) {
      try {
        if (await run("Boolean(" + condition + ")")) return
      } catch (error) {
        // Back across a reload can replace the JS context in mid-evaluation.
        if (error.message !== "Runtime.evaluate failed (-32000)") throw error
      }
      await delay(50)
    }
    assert.fail("Not reached: " + condition)
  }
  const click = async selector => { await until(find(selector)); await run(find(selector) + ".click()") }
  const query = async () => new URLSearchParams(await run("location.search"))
  const dialog = find('[role=dialog][data-state=open]')
  const opened = id => until(dialog + " && new URLSearchParams(location.search).get('id')===" + JSON.stringify(id))
  const closed = () => until("!" + find("[role=dialog]") + " && !new URLSearchParams(location.search).has('id')")
  const filter = id => "main [data-filter=" + id + "]"
  const period = async value => {
    await click(filter("range"))
    await click('[role=dialog][data-state=open] [data-period="' + value + '"]')
    await until(find(filter("range")) + ".dataset.value===" + JSON.stringify(value === "all" ? "" : value))
    await until("document.activeElement===" + find(filter("range")))
  }
  // A calendar can be the first control on the left or follow a search on the right.
  for (const [width, view] of [[1360, "sessions"], [640, "billing"], [375, "requests"], [320, "sessions"]]) {
    await page.resize(width)
    await visit(view === "requests" ? "/traces" : "/traces?view=" + view)
    await until(find("main [data-state=ready], main [data-state=empty]"))
    await click(filter("range"))
    await until(dialog + "?.querySelector('[role=grid]')")
    await until(`(() => {
      const menu = ${dialog}
      const box = menu.getBoundingClientRect()
      const main = document.querySelector("main").getBoundingClientRect()
      return box.width > 0 && box.left >= main.left && box.right <= main.right &&
        box.top >= 0 && box.bottom <= innerHeight && menu.scrollWidth <= menu.clientWidth
    })()`)
    if (width === 375) {
      // Exercise the last row of a complete month under the sticky Apply bar.
      const grid = find('[role=dialog][data-state=open] [role=grid]')
      const first = grid + ".querySelector('button[data-day]:enabled')"
      await run(first + ".focus()")
      const day = await run(first + ".dataset.day")
      await page.key("PageUp", 33)
      await until(first + ".dataset.day!==" + JSON.stringify(day))
      await run("[..." + grid + ".querySelectorAll('button[data-day]:enabled')].at(-1).focus()")
      await until(`(() => {
        const button = document.activeElement
        const box = button.getBoundingClientRect()
        return button.hasAttribute("data-day") &&
          button.contains(document.elementFromPoint(box.x + box.width / 2, box.y + box.height / 2))
      })()`)
    }
    await page.key("Escape", 27)
    await until("document.activeElement===" + find(filter("range")))
  }
  const next = "main nav button:last-child"
  const record = id => find('[data-request-id="req-' + id + '"]')

  for (const width of [1360, 375]) {
    await page.resize(width)
    await visit("/status")
    await click('[data-testid=health-history] a[href^="/traces?id="]')
    await opened("req+direct/1")
    await page.reload()
    await opened("req+direct/1")
    await run("history.back()")
    await until("location.pathname==='/status' && !(" + dialog + ")")
    await run("history.forward()")
    await opened("req+direct/1")
    await page.key("Escape", 27)
    await closed()
    await run("history.back()")
    await until("location.pathname==='/status'")

    await visit("/traces?origin=all&model=demo&q=demo&type=model&cost=known")
    await click("figure button[aria-pressed]")
    await until(find("figure button[aria-pressed=true]"))
    await click(next)
    await until(record(51))
    const saved = await run("location.href")
    const q = await query()
    assert.equal(q.get("page"), "2")
    assert.equal(q.get("since"), "2026-12-23T11:00:00.000Z")
    assert.equal(q.get("until"), "2026-12-23T12:00:00.000Z")
    await page.reload()
    await until(record(51) + " && " + find("figure button[aria-pressed=true]"))
    const sent = new URLSearchParams(await run("window.auditQuery"))
    assert.equal(sent.get("offset"), "50")
    for (const key of ["origin", "model", "q", "type", "cost", "since", "until"]) assert.equal(sent.get(key), q.get(key))
    const scroller = find('[data-testid=traces-page]') + ".scrollTop"
    await run(record(75) + ".focus()")
    const top = await run(scroller)
    assert(top > 0)
    const before = await run("history.length")
    await page.key("Enter", 13)
    await opened("req-75")
    await page.key("ArrowDown", 40)
    await opened("req-76")
    await page.key("ArrowUp", 38)
    await opened("req-75")
    assert.equal(await run("history.length"), before + 1)
    await run("history.back()")
    await closed()
    assert.equal(await run("location.href"), saved)
    assert.equal(await run(scroller), top)
    await until("document.activeElement===" + record(75))
    await run("history.forward()")
    await opened("req-75")
    await page.reload()
    await opened("req-75")
    await page.key("Escape", 27)
    await closed()
    await until(record(75) + " && " + scroller + "===" + top)
    await run("history.back()")
    await until("location.pathname==='/status'")

    for (const [path, tab, start] of [["/settings", "proxies", "instance"], ["/people", "groups", "members"]]) {
      await visit(path)
      await click("[data-tab=" + tab + "]")
      await until(find("[data-tab=" + tab + "][aria-selected=true]"))
      await run("history.back()")
      await until(find("[data-tab=" + start + "][aria-selected=true]"))
    }
    console.log("Request history, scroll and tabs passed at", width)
  }

  for (const path of ["/people?group=team&show=unused", "/changes", "/connect"]) {
    if (path === "/connect") {
      await page.clearSession()
      await visit("/auth/login")
      const login = await run('[...document.links].find(a => a.textContent.includes("Bob Builder"))?.href')
      assert(login, "Missing demo member")
      await page.go(login)
    }
    await page.resize(path === "/changes" ? 1360 : 375)
    await visit(path)
    const input = find("main input[type=search]")
    await until(input + " && " + find(next))
    const before = await run("history.length")
    await run(input + ".focus()")
    for (const letter of "A+B") await page.type(letter)
    assert.equal((await query()).get("q"), "A+B", "the address is ready for an immediate reload")
    if (path === "/connect") {
      // The URL is immediate but the search of the directory is debounced.
      await until(find('main tr[data-model="A+B 74"]'))
      assert.equal(await run(find('main tr[data-model^="Other "]') + "===null"), true)
    }
    if (path === "/changes") {
      await until("new URLSearchParams(window.changeQuery).get('q')==='A+B'")
      for (const [id, code] of [["action", "person.restore"], ["targetKind", "person"]]) {
        await click(filter(id))
        // One option stands for every code with the same text. Its value lists them.
        const option = "[...document.querySelectorAll('[role=dialog][data-state=open] [role=option]')].find(o=>o.dataset.value.split(',').includes(" + JSON.stringify(code) + "))"
        await until(option)
        await run(option + ".click()")
        await until(find(filter(id)) + ".dataset.value.split(',').includes(" + JSON.stringify(code) + ")")
        // Wait for the closing popover to return focus before opening the next one.
        await until("document.activeElement===" + find(filter(id)))
      }
      await period("7d")
      await until("new URLSearchParams(window.changeQuery).has('from')")
    }
    await until(find(next) + "?.disabled===false")
    await click(next)
    await until("new URLSearchParams(location.search).get('page')==='2'")
    const saved = await run("location.href")
    assert.equal(await run("history.length"), before)
    const restored = async () => {
      await until(input + "?.value==='A+B' && " + find("main nav button:first-of-type") + "?.disabled===false")
      assert.equal(await run("location.href"), saved)
      if (path === "/changes") {
        const sent = new URLSearchParams(await run("window.changeQuery"))
        for (const [key, expected] of Object.entries({ q: "A+B", limit: "50", offset: "50", label: "person.restore" })) {
          assert.equal(sent.get(key), expected, key)
        }
        assert.deepEqual(sent.get("target_kind").split(",").sort(), ["member", "person"])
        assert.equal((await query()).get("period"), "7d")
        // Today is the last of the 7 days, on the clock of the browser.
        assert.equal(sent.get("from"), await run("{const d=new Date();d.setHours(0,0,0,0);d.setDate(d.getDate()-6);d.toISOString()}"))
        assert.equal(await run(find(filter("action")) + ".dataset.value"), sent.get("label"))
        assert.equal(await run(find(filter("targetKind")) + ".dataset.value"), sent.get("target_kind"))
        assert.equal(await run(find(filter("range")) + ".dataset.value"), "7d")
        // Two of three records are of these kinds, so the 51st of them is number 76.
        await until("document.querySelector('main tbody tr')?.textContent.includes('A+B 76')")
      } else if (path === "/connect") {
        assert.equal(await run(find("main [data-model]") + ".dataset.model"), "A+B 76")
        assert.deepEqual(await run("[...document.querySelectorAll('main tr[data-model]')].map(r=>r.dataset.model)"),
          [76, 77, 79, 80, 82, 83, 85].map(i => "A+B " + i))
      }
      if (path.startsWith("/people")) assert.equal((await query()).get("group"), "team")
    }
    await page.reload()
    await restored()
    if (path === "/connect") {
      // Returning members reach client setup through the phone menu.
      await click('main header [data-sidebar=trigger]')
      const setup = '[data-mobile=true] nav a[href="/connect/tools"]'
      await until(find(setup) + "?.checkVisibility()")
      await click(setup)
      await until("location.pathname==='/connect/tools' && !" + find("[data-mobile=true]"))
    } else if (path === "/changes") await click('a[href="/settings"]')
    else await click("[data-tab=groups]")
    await until("location.href!==" + JSON.stringify(saved))
    await run("history.back()")
    await restored()
    if (path === "/changes") {
      const stale = new URL(saved)
      stale.searchParams.set("page", "999")
      await page.go(stale.href)
      await restored()
      // Clearing the chips keeps search and period. Each has its own reset.
      await click('main [role=group]:has([data-filter=action]) button:not([data-filter],[data-remove])')
      const remaining = await query()
      assert.deepEqual([...remaining.keys()].sort(), ["period", "q"])
      assert.equal(remaining.get("q"), "A+B")
      assert.equal(remaining.get("period"), "7d")
      await period("all")
      await run(input + ".select()")
      await page.key("Backspace", 8)
      await until("!location.search && !new URLSearchParams(window.changeQuery).has('q')")
      const cleared = new URLSearchParams(await run("window.changeQuery"))
      assert.equal(cleared.get("offset"), "0")
      for (const key of ["label", "target_kind", "from"]) assert.equal(cleared.has(key), false, key)
    }
    console.log("Search, filters, pagination and Back passed for", path)
  }
}
