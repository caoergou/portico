// My usage: which period the page asks for, and which answer it shows under which filters.
const assert = require('node:assert/strict');
const test = require('node:test');
const { act, filterMenu, h, load, mount, openable, pickFilter } = require('./member-fixture.cjs');

const failure = () => Response.json({}, { status: 503, headers: { 'X-Tollarch-Request-Id': 'req-503' } });
const row = (id, extra) => ({ request_id: id, time: '2026-12-24T03:00:00Z', capability: 'model:m', requested_model: 'm', status: 'ok', latency_ms: 1200, client: 'codex', ...extra });
const answer = (calls, extra = {}) => ({ recent: [row('r' + calls)], matched: calls, slot_names: [], choices: { models: ['m'], clients: ['codex'], keys: [{ id: 'k1', name: 'laptop' }] },
  summary: { calls, unsuccessful: 0, cost: { USD: calls }, pending_cost_rows: 0, unpriced_rows: 0, unranked_rows: 0 }, buckets: [], ...extra });

// Mounts the page at a moment in a zone. `usage` answers each question about the
// requests, and `asked` has the questions so far.
async function open(t, { now = '2026-12-24T04:00:00Z', zone = 'Asia/Shanghai', search = '', usage = () => answer(120), others = {}, prefs = { 'tollarch-lang': 'en' }, width = 1360 } = {}) {
  t.mock.timers.enable({ apis: ['Date'], now: Date.parse(now) });
  const { default: Usage } = await load('pages/usage.tsx');
  const { TimeZoneProvider } = await load('lib/time-zone.tsx');
  const { SessionContext, useSessionReads } = await load('lib/portal.ts');
  const me = { principal: { user: 'member' }, capabilities: [] };
  const ticks = [];
  const Page = () => h(SessionContext.Provider, { value: useSessionReads(me) },
    h(TimeZoneProvider, { local: zone }, h(Usage, { hash: '#usage' + search, title: '' })));
  const ui = await mount(t, null, { prefs, api: async path => {
    const { pathname, searchParams } = new URL(path, 'https://portal.invalid');
    const reply = pathname === '/portal/api/usage' ? await usage(searchParams)
      : others[pathname] ? await others[pathname](searchParams)
        : { '/portal/api/me': me, '/portal/api/models': { models: [] }, '/portal/api/keys': { keys: [{ id: 'k1', name: 'laptop', prefix: 'tla_1' }] },
          '/portal/api/me/limits': { limits: [] }, '/portal/api/sessions': { sessions: [], total: 0 }, '/portal/api/sessions/live': { sessions: [], total: 0 } }[pathname] ?? {};
    return reply instanceof Response ? reply : Response.json(reply);
  } });
  Object.assign(ui.win, { setInterval: fn => ticks.push(fn), clearInterval() {},
    matchMedia: query => Object.assign(new EventTarget(), { matches: width <= Number(query.match(/max-width: (\d+)px/)?.[1] ?? 0) }) });
  openable(t);
  await ui.render(h(Page));
  const wait = ms => act(async () => { await new Promise(resolve => setTimeout(resolve, ms)); });
  await wait(20);
  const to = path => ui.calls.map(c => new URL(c.url)).filter(u => u.pathname === path);
  const choose = async (id, value) => {
    await pickFilter(ui, id, value);
    await wait(20);
  };
  return { ...ui, wait, ticks, choose, to, asked: () => to('/portal/api/usage').map(u => u.searchParams), text: () => ui.el.textContent };
}

test('a page left open past midnight reads the new day, by the button and by itself', async t => {
  const page = await open(t, { now: '2026-12-24T15:58:00Z', search: '?range=today', prefs: { 'tollarch-lang': 'en', 'tollarch-mr-auto': '15' } });
  assert.equal(page.asked().at(-1).get('from'), '2026-12-23T16:00:00.000Z');
  // Paging and an earlier refresh stay on the day.
  t.mock.timers.setTime(Date.parse('2026-12-24T16:08:00Z'));
  await page.click('Refresh');
  await page.wait(20);
  assert.equal(page.asked().at(-1).get('from'), '2026-12-24T16:00:00.000Z');
  assert.equal(page.asked().at(-1).get('to'), '2026-12-25T16:00:00.000Z');
  t.mock.timers.setTime(Date.parse('2026-12-25T16:01:00Z'));
  await act(async () => { page.ticks.at(-1)(); });
  await page.wait(20);
  assert.equal(page.asked().at(-1).get('from'), '2026-12-25T16:00:00.000Z');
  // One question for each refresh, and the limits of the new month or day with it.
  assert.equal(page.asked().length, 3);
  assert.equal(page.to('/portal/api/me/limits').length, 3);
});

test('the refresh button is busy while an automatic refresh reads the report and limits', async t => {
  const limits = Promise.withResolvers();
  let held = false;
  const page = await open(t, {
    prefs: { 'tollarch-lang': 'en', 'tollarch-mr-auto': '15' },
    others: { '/portal/api/me/limits': () => held ? limits.promise : { limits: [] } },
  });
  const refresh = () => page.find('button', n => n.getAttribute('data-refresh') !== null);
  assert.equal(refresh().getAttribute('aria-busy'), 'false');
  assert.ok(page.ticks.length > 0);
  held = true;
  await act(async () => { page.ticks.at(-1)(); });
  await page.wait(20);
  assert.equal(refresh().getAttribute('aria-busy'), 'true');
  await act(async () => { limits.resolve({ limits: [] }); });
  await page.wait(20);
  assert.equal(refresh().getAttribute('aria-busy'), 'false');
});

test('the menu of the period and the menu behind the refresh button change what is read and when', async t => {
  const page = await open(t);
  const period = page.find('button', n => n.getAttribute('data-filter') === 'range');
  assert.equal(period.getAttribute('aria-label'), 'Date range: Last 7 days');
  await period.click();
  assert.deepEqual(document.body.all(n => n.getAttribute('data-period')).map(n => n.textContent), ['Today', 'Last 7 days', 'Last 30 days', 'This month']);
  await document.body.by('data-period', 'today').click();
  await page.wait(20);
  assert.equal(page.asked().at(-1).get('from'), '2026-12-23T16:00:00.000Z');
  assert.equal(period.textContent, 'Today');
  assert.equal(page.ticks.length, 0, 'the page does not read by itself');
  await page.find('button', n => n.getAttribute('data-refresh-every') !== null).emit('keydown', { key: 'Enter' });
  const every = document.body.all(n => n.getAttribute('role') === 'menuitemradio').find(n => n.textContent === 'Every 30 seconds');
  await every.click();
  await every.emit('menu.itemSelect'); // what the menu sends itself after a click; elements here send nothing
  await page.wait(20);
  assert.equal(page.prefs['tollarch-mr-auto'], '30');
  assert.equal(page.ticks.length, 1);
});

test('the refresh button keeps the focus and one read at a time, beside the title and before the actions', async t => {
  const { PortalPage } = await load('components/portal.tsx');
  let reads = 0;
  const page = busy => h(PortalPage, { title: 'Page', refresh: { busy, onClick: () => { reads++; } }, actions: h('button', { id: 'new' }, 'New') });
  const ui = await mount(t, page(false), { prefs: { 'tollarch-lang': 'en' } });
  const button = () => ui.find('button', n => n.getAttribute('data-refresh') !== null);
  const first = button();
  await first.click();
  await ui.render(page(true));
  // A disabled button would lose the focus of the keyboard.
  assert.equal(button(), first);
  assert.ok(!first.disabled);
  assert.equal(first.getAttribute('aria-disabled'), 'true');
  await first.click();
  assert.equal(reads, 1);
  await ui.render(page(false));
  await first.click();
  assert.equal(reads, 2);
  // Where the row is too narrow, the actions go below the title and the button stays.
  let row = first;
  while (!row.tags('h1').length) row = row.parentNode;
  assert.equal(row.by('id', 'new'), undefined);
});

test('a page that no longer exists after midnight gives way to the last one', async t => {
  const usage = q => q.get('from') === '2026-12-24T16:00:00.000Z' ? answer(3) : answer(120);
  const page = await open(t, { now: '2026-12-24T15:58:00Z', search: '?range=today', usage });
  await page.click('Next page');
  await page.wait(20);
  assert.equal(page.asked().at(-1).get('offset'), '50');
  t.mock.timers.setTime(Date.parse('2026-12-24T16:08:00Z'));
  await page.click('Refresh');
  await page.wait(40);
  assert.equal(page.asked().at(-1).get('offset'), '0');
  assert.ok(page.el.by('data-request-id', 'r3'));
});

test('the task tab moves to the new day too', async t => {
  const page = await open(t, { now: '2026-12-24T15:58:00Z', search: '?view=sessions&range=today' });
  await page.wait(220);
  const from = () => page.to('/portal/api/sessions').at(-1).searchParams.get('from');
  assert.equal(from(), '2026-12-23T16:00:00Z');
  // The requests are not read for the other tab.
  assert.equal(page.asked().length, 0);
  t.mock.timers.setTime(Date.parse('2026-12-24T16:08:00Z'));
  await page.click('Refresh');
  await page.wait(220);
  assert.equal(from(), '2026-12-24T16:00:00Z');
});

test('figures of one selection never stand under another, while it loads or after it failed', async t => {
  let next = Promise.withResolvers();
  const page = await open(t, { usage: q => q.get('key') ? next.promise : answer(120) });
  assert.match(page.text(), /Requests120/);
  await page.choose('key', 'k1');
  assert.doesNotMatch(page.text(), /120|\$/);
  assert.equal(page.el.by('data-request-id', 'r120'), undefined);
  assert.match(page.text(), /Loading the requests that match these filters/);
  // The other choices stay within reach.
  assert.deepEqual((await filterMenu(page, 'model')).map(n => n.textContent), ['m']);
  await filterMenu(page, 'model');
  await act(async () => { next.resolve(failure()); });
  await page.wait(20);
  assert.doesNotMatch(page.text(), /120|\$|last successful/);
  assert.match(page.el.by('role', 'alert').textContent, /Request ID.*req-503/);
  next = { promise: answer(7) };
  await page.click('Try again');
  await page.wait(20);
  assert.match(page.text(), /Requests7/);
  assert.equal(page.el.by('role', 'alert'), undefined);
  // Back to all keys: nothing of the one key remains.
  next = Promise.withResolvers();
  await page.choose('key', '');
  assert.match(page.text(), /Requests120/);
});

test('the page is busy until its figures can be shown', async t => {
  const models = Promise.withResolvers();
  const page = await open(t, { others: { '/portal/api/models': () => models.promise } });
  const busy = () => page.el.tags('section').find(n => n.getAttribute('data-state')).getAttribute('aria-busy');
  assert.match(page.text(), /Loading the requests/);
  assert.equal(busy(), 'true');
  await act(async () => { models.resolve({ models: [] }); });
  await page.wait(20);
  assert.match(page.text(), /Requests120/);
  assert.equal(busy(), 'false');
});

test('a refresh that fails keeps the figures of the same selection and says so', async t => {
  let down = false;
  const page = await open(t, { usage: () => down ? failure() : answer(120) });
  down = true;
  await page.click('Refresh');
  await page.wait(20);
  assert.match(page.text(), /Refresh failed\. Showing the last successful result\..*Requests120/);
});

test('another page or order keeps the totals and never shows the old rows as its own', async t => {
  let next = Promise.withResolvers();
  const page = await open(t, { usage: q => q.get('offset') === '0' && q.get('sort') === 'time' ? answer(120) : next.promise });
  await page.click('Next page');
  assert.match(page.text(), /Requests120.*Times and days in UTC\+8 · Loading these rows/);
  assert.equal(page.el.by('data-request-id', 'r120'), undefined);
  await act(async () => { next.resolve(failure()); });
  await page.wait(20);
  assert.match(page.text(), /Requests120.*Request ID.*req-503/);
  assert.doesNotMatch(page.text(), /last successful/);
  await page.click('Previous page');
  await page.wait(20);
  assert.ok(page.el.by('data-request-id', 'r120'));
  next = { promise: answer(120, { recent: [row('dear')] }) };
  await page.el.by('data-testid', 'sort-cost').click();
  await page.wait(20);
  assert.ok(page.el.by('data-request-id', 'dear'));
});

for (const [width, sort, first, last] of [
  [1360, 'time', 'descending', 'none'], [1360, 'duration', 'none', 'descending'],
  // The column with the durations is hidden, and its button is in the first header.
  [899, 'time', 'descending', undefined], [899, 'duration', 'descending', undefined], [375, 'cost', 'none', undefined],
]) {
  test(`at ${width} px the order by ${sort} is announced on a header that is shown`, async t => {
    const page = await open(t, { width, search: '?sort=' + sort });
    const header = id => page.el.tags('th').find(n => n.by('data-testid', id));
    assert.equal(header('sort-time').getAttribute('aria-sort') ?? undefined, first);
    assert.equal(header('sort-duration').getAttribute('aria-sort') ?? undefined, last);
    // The first header has two orders, so its buttons say which one it is.
    const current = ['sort-time', 'sort-duration-narrow'].filter(id => page.el.by('data-testid', id).getAttribute('aria-current') === 'true');
    assert.deepEqual(current, { time: ['sort-time'], duration: ['sort-duration-narrow'], cost: [] }[sort]);
  });
}

test('the next page, an order or a filter reads only the requests again', async t => {
  const page = await open(t);
  await page.click('Next page');
  await page.wait(20);
  await page.el.by('data-testid', 'sort-cost').click();
  await page.choose('client', 'codex');
  await page.choose('key', 'k1');
  assert.equal(page.asked().length, 5);
  for (const path of ['/portal/api/models', '/portal/api/me/limits', '/portal/api/keys']) assert.equal(page.to(path).length, 1, path);
});

test('the month of a key is the UTC month that the page of the keys counts', async t => {
  // 1 January in UTC+8, still December in UTC.
  const page = await open(t, { now: '2026-12-31T20:00:00Z', search: '?range=month&key=k1' });
  const ask = () => ['from', 'to'].map(k => page.asked().at(-1).get(k));
  assert.deepEqual(ask(), ['2026-12-01T00:00:00.000Z', '2027-01-01T00:00:00.000Z']);
  assert.match(page.text(), /This month counts UTC days from December 1, as the keys page does\./);
  // The sentence and the period stay true together under another filter.
  await page.choose('client', 'codex');
  assert.deepEqual(ask(), ['2026-12-01T00:00:00.000Z', '2027-01-01T00:00:00.000Z']);
  assert.match(page.text(), /as the keys page does/);
  await page.choose('key', '');
  assert.deepEqual(ask(), ['2026-12-31T16:00:00.000Z', '2027-01-01T16:00:00.000Z']);
  assert.doesNotMatch(page.text(), /as the keys page does/);
});

for (const [zone, now, days] of [
  ['Pacific/Auckland', '2026-12-24T20:00:00Z', ['2026-12-19T00:00:00.000+13:00', '2026-12-25T00:00:00.000+13:00']],
  ['America/New_York', '2026-11-03T12:00:00Z', ['2026-10-28T00:00:00.000-04:00', '2026-11-03T00:00:00.000-05:00']],
  ['Asia/Kolkata', '2026-12-24T20:00:00Z', ['2026-12-19T00:00:00.000+05:30', '2026-12-25T00:00:00.000+05:30']],
]) {
  test('the page sends when each day starts in ' + zone, async t => {
    const page = await open(t, { zone, now });
    const [asked] = page.asked(), starts = asked.getAll('day_start');
    assert.equal(starts.length, 7);
    assert.deepEqual([starts[0], starts[6]], days);
    assert.equal(Date.parse(starts[0]), Date.parse(asked.get('from')));
    // Every day is 24 hours long, except where the clock changes.
    const ends = [...starts.slice(1), asked.get('to')].map(Date.parse);
    const hours = ends.map((end, i) => (end - Date.parse(starts[i])) / 3_600_000);
    assert.deepEqual(hours, zone === 'America/New_York' ? [24, 24, 24, 24, 25, 24, 24] : Array(7).fill(24));
  });
}

test('the hours of a day follow the clock of the reader, also after it changed', async t => {
  const buckets = [4, 5, 6, 7].map(hour => ({ day: 'gateway', time: `2026-11-01T0${hour}:00:00Z`, calls: 1, errors: 0, cost: { USD: 1 }, pending_cost_rows: 0 }));
  const page = await open(t, { zone: 'America/New_York', now: '2026-11-01T12:00:00Z', search: '?range=today', usage: () => answer(4, { buckets }) });
  const names = page.el.tags('table')[0].tags('tr').slice(1).map(tr => tr.tags('td')[0].textContent);
  assert.deepEqual(names, ['00:00', '01:00', '01:00', '02:00']);
});

for (const [title, extra, want] of [
  ['the most expensive request says how many take no part', { most_expensive: row('usd', { cost: { USD: 20 } }) }, /Most expensive\$20\.00m3 excluded from the ranking: unpriced, not settled yet or without an exchange rate\./],
  ['without a cost that compares, no request is the most expensive', {}, /Most expensive—3 excluded from the ranking/],
]) {
  test(title, async t => {
    const page = await open(t, { usage: () => answer(4, { ...extra, summary: { ...answer(4).summary, unranked_rows: 3 } }) });
    assert.match(page.text(), want);
  });
}

const limit = (currency, left, of, extra) => ({ layer: 'person', period: 'monthly', currency, limit: of * 1e6, remaining: left === null ? null : left * 1e6, spent: 0, held: 0, resets_at: '2027-01-01T00:00:00Z', ...extra });
const both = [limit('USD', 292.15, 300, { layer: 'group_pool' }), limit('CNY', 1100.93, 2000)];
for (const [title, limits, currency, want] of [
  ['compares limits in one currency', both, { display: 'CNY', rates: { CNY: 0.14 } }, 'Remaining this month: 1,100.93 CNY of 2,000.00 CNY'],
  ['keeps a limit without an exchange rate beside the others', both, undefined, 'Remaining this month: $292.15 of $300.00 · 1,100.93 CNY of 2,000.00 CNY'],
  // An unknown amount can be the smallest one, so it is not left out.
  ['names an unknown rest in each currency', [limit('CNY', null, 500), limit('USD', 399.97, 400), limit('USD', null, 300), limit('USD', null, 350)], undefined,
    'Remaining this month: $399.97 of $400.00 · unknown (limit $300.00) · unknown (limit 500.00 CNY)'],
  ['names a limit whose rest is unknown', [limit('USD', null, 50), limit('USD', 5, 10)], undefined, 'Remaining this month: $5.00 of $10.00 · unknown (limit $50.00)'],
  ['leaves out the limits of a day', [limit('USD', 3, 10, { period: 'daily' })], undefined, undefined],
]) {
  test('what is left this month ' + title, async t => {
    const { setDisplayCurrency } = await load('lib/currency.ts');
    t.after(() => setDisplayCurrency(undefined));
    setDisplayCurrency(currency);
    const page = await open(t, { others: { '/portal/api/me/limits': () => ({ limits }) } });
    assert.equal(page.el.by('data-testid', 'usage-monthly-limit')?.tags('span')[0].textContent, want);
  });
}

test('without the list of keys, no key is called revoked', async t => {
  const page = await open(t, { others: { '/portal/api/keys': failure } });
  assert.deepEqual((await filterMenu(page, 'key')).map(n => n.textContent), ['laptop']);
});

test('a step of a task reads its own request, however old it is', async t => {
  const { StepDetails } = await load('pages/usage/step.tsx');
  const at = '2026-12-01T03:00:00.123456789Z';
  const step = { request_id: 'old-step', at, model: 'm', client: 'codex', status: 'ok', latency_ms: 900, retries: 0, failovers: 0, currency: 'USD', microdollars: 2500, cost_pending: false };
  const dims = [{ dim: 'input_tokens', quantity: 388, unit_price: 5e-6, currency: 'USD', cost: 0.00194, price_status: 'known' }, { dim: 'output_tokens', quantity: 19, unit_price: 3e-5, currency: 'USD', cost: 0.00056, price_status: 'known' }];
  let next = Promise.withResolvers();
  const ui = await mount(t, h(StepDetails, { step }), { api: () => next.promise });
  const reply = async answer => {
    await act(async () => { next.resolve(answer); });
    next = Promise.withResolvers();
  };
  // The task knows the cost, also while the record is read. What only the record has is named, not left out.
  const known = /Succeeded.*\$0\.0025.*900 ms.*Codex/, incomplete = /The tokens, the key and the price of this request could not be loaded\./;
  assert.match(ui.el.textContent, known);
  assert.match(ui.el.textContent, /Loading the tokens, the key and the price/);
  await reply(failure());
  assert.match(ui.el.textContent, known);
  assert.match(ui.el.by('role', 'alert').textContent, incomplete);
  assert.match(ui.el.by('role', 'alert').textContent, /req-503/);
  // An answer without the request does not have the details either.
  await ui.click('Try again');
  assert.equal(ui.el.by('role', 'alert'), undefined);
  await reply(Response.json({ recent: [row('another', { time: at })] }));
  assert.match(ui.el.textContent, known);
  assert.match(ui.el.by('role', 'alert').textContent, incomplete);
  await ui.click('Try again');
  await reply(Response.json({ recent: [row('old-step', { time: at, key: 'laptop', dims })] }));
  assert.match(ui.el.textContent, /388 \/ 19.*laptop.*How the cost adds up/);
  assert.equal(ui.el.by('role', 'alert'), undefined);
  assert.doesNotMatch(ui.el.textContent, /Loading/);
  // The time of the step spares the gateway the rest of the history.
  assert.deepEqual(ui.calls.map(c => new URL(c.url).search), Array(3).fill('?request_id=old-step&from=2026-12-01T03%3A00%3A00.123Z&to=2026-12-01T03%3A00%3A01.123Z'));
});
