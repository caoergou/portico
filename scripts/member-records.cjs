const test = require('node:test');
const assert = require('node:assert/strict');
const { act, filterMenu, h, load, markup, mount, openable } = require('./member-fixture.cjs');

const attack = '<img src=x onerror=1>';
const script = '<script>alert(1)</script>';
const model = {
  id: 'team/a+b', name: 'Example', availability: 'ready', context: 128000, max_output: 8192,
  client_protocols: ['openai-chat'], tool_call: true, reasoning: false, modalities: { input: ['text', 'image'] },
  price: { currency: 'USD', input: 3, output: 15 },
};

test('FE-S escapes XSS payloads by default and blocks unsafe URL protocols', async () => {
  const { Mark } = await load('pages/vendors/artwork.tsx');
  const { safeLink } = await load('pages/keys/resources.ts');
  const { PortalErrorView } = await load('components/portal.tsx');
  const { PortalError } = await load('lib/portal.ts');
  const { Models } = await load('pages/connect/models.tsx');
  const { Field } = await load('pages/signin/account.tsx');
  for (const bad of ['javascript:alert(1)', '  JaVaScRiPt:alert(1) ', 'java\nscript:alert(1)', 'data:text/html,' + script,
    'vbscript:msgbox(1)', 'file:///etc/passwd', '//outside.test/x', 'https://name:secret@example.test/']) {
    assert.equal(safeLink(bad), null);
    assert.doesNotMatch(markup(Mark, { icon: bad }), /<img|href=|src=|onerror/);
  }
  for (const good of ['https://example.test/docs?a=1&b=2', 'http://localhost:8080/healthz']) {
    assert.equal(safeLink(good), good);
    assert.doesNotMatch(markup(Mark, { icon: good }), /<img|href=|src=/);
  }
  const png = 'data:image/png;base64,iVBORw0KGgoAAA=';
  assert.ok(markup(Mark, { icon: png }).includes('src="' + png + '"'));
  const field = markup(Field, { label: attack, placeholder: script });
  const cards = markup(Models, { directory: { models: [{ ...model, id: attack }] } });
  const error = markup(PortalErrorView, { error: new PortalError(409, attack), retry() {} });
  for (const html of [field, cards, error]) {
    assert.match(html, /&lt;img src=x onerror=1&gt;/);
    assert.doesNotMatch(html, /<img src=x|<script>|&amp;lt;/);
  }
  assert.match(field, /placeholder="&lt;script&gt;/);
  assert.match(error, /role="alert".*data-state="error".*Try again/);
});

test('model lists follow the directory verdicts in both languages with no implied grants', async () => {
  const { Models } = await load('pages/connect/models.tsx');
  const { validDirectory } = await load('pages/connect/data.ts');
  const models = [model, { id: 'paused', availability: 'cooldown', price: { currency: 'USD', input: .5 } },
    { id: 'down', availability: 'failed', price: { currency: 'USD', output: .003 } }, { id: 'off', availability: 'disabled' }];
  assert.ok(validDirectory({ models }));
  assert.equal(validDirectory({ models: [{ ...model, availability: 'mystery' }] }), false);
  const html = markup(Models, { directory: { models } });
  assert.match(html, /1 of 4 available/);
  assert.match(html, /Reads images<\/p>.*Tool use<\/p>/);
  assert.doesNotMatch(html, /Reasoning|documents/);
  assert.doesNotMatch(html, /data-state="unknown"|border-dashed|Unknown/)
  for (const text of ['Reads images · Tool use', 'Context 128K · </span>$3.00 / $15.00', '$3.00 / $15.00', '$0.50 / —', '— / $0.003', 'Paused', 'Unavailable']) {
    assert.ok(html.includes(text), text);
  }
  assert.doesNotMatch(html, /OpenAI Chat|Admins only|Groups|\$0\.00(?![0-9])/);
  const zh = markup(Models, { directory: { models } }, 'zh-CN');
  assert.match(zh, /可用.*输入 \/ 输出（每百万 Token）.*暂停.*不可用/);
  assert.doesNotMatch(zh, /待核对|待处理/);
  assert.match(markup(Models, { directory: { models: [] } }), /data-state="empty".*Request access/);
});

test('a small icon behind each model name copies it and leaves the panel closed', async t => {
  const { Models } = await load('pages/connect/models.tsx');
  const models = [{ ...model, id: 'team/fixed', fixed_name: true }, model, { ...model, id: 'off', availability: 'disabled', retired: true }];
  const ui = await mount(t, h(Models, { directory: { models } }));
  const page = ui.el;
  const icons = () => page.all(n => n.getAttribute('data-copy-name'));
  assert.deepEqual(icons().map(n => n.getAttribute('data-copy-name')), models.map(m => m.id));
  for (const icon of icons()) {
    assert.equal(icon.getAttribute('aria-label'), 'Copy ' + icon.getAttribute('data-copy-name'));
    assert.equal(icon.textContent, '', 'only an icon');
    assert.ok(!page.all(n => n.getAttribute('aria-haspopup') && n.contains(icon)).length, 'a control of its own, not a part of the row');
    const controls = icon.parentNode.tags('button');
    assert.ok(controls[0].getAttribute('aria-haspopup') && controls[1] === icon, 'the next stop of the keyboard after the row');
    assert.equal(icon.getAttribute('tabindex'), null);
  }
  const status = icon => icon.parentNode.parentNode.children.find(n => n.getAttribute('role') === 'status');
  await icons()[1].click();
  assert.deepEqual(ui.copies, ['team/a+b']);
  assert.equal(status(icons()[1]).textContent, 'Copied');
  assert.equal(status(icons()[0]).textContent, '');
  assert.equal(icons().length, models.length, 'an open panel has the name and its icon once more');
  const said = status(icons()[1]).children[0];
  await icons()[1].click();
  assert.ok(status(icons()[1]).children[0] !== said, 'a screen reader says it again');
  let ranges = [], late;
  const selection = { removeAllRanges() { ranges = []; }, addRange(range) { ranges.push(range); }, toString: () => ranges.join('') };
  ui.doc.createRange = () => ({ selectNodeContents(node) { this.node = node; }, toString() { return this.node.textContent; } });
  ui.win.getSelection = () => selection;
  // The second way to copy selects a text field and so clears the selection, as in a browser.
  const element = Object.getPrototypeOf(icons()[0]);
  element.select = function () { ranges = []; ui.doc.activeElement = this; };
  element.remove = function () { this.parentNode.removeChild(this); };
  t.after(() => { delete element.select; delete element.remove; });
  ui.doc.execCommand = () => false;
  const person = new Set();
  ui.doc.addEventListener = (_, listener) => person.add(listener);
  ui.doc.removeEventListener = (_, listener) => person.delete(listener);
  t.mock.method(navigator.clipboard, 'writeText', name => name === 'team/fixed' ? new Promise((_, refuse) => { late = refuse; }) : Promise.reject(new Error('denied')));
  await icons()[0].click();
  for (const listener of person) listener(); // the person goes on
  for (let i = 0; i < 2; i++) {
    await icons()[2].click();
    assert.equal(String(selection), 'off', 'the name in the hint is selected, ready for the keys');
  }
  await act(async () => late(new Error('denied')));
  assert.match(status(icons()[0]).textContent, /blocked/);
  assert.equal(String(selection), 'off', 'a late refusal leaves what is selected now');
  assert.equal(person.size, 0);
  assert.match(status(icons()[2]).textContent, /blocked\. Copy it by hand: off$/);
  assert.doesNotMatch(status(icons()[2]).getAttribute('class'), /sr-only/);
  assert.match(icons()[2].parentNode.textContent, /^off.*Retired$/, 'the badge stays beside the name, above the hint');
});

test('each model shows what it can do, and no single capability has a button', async t => {
  const { Models } = await load('pages/connect/models.tsx');
  const inputs = { modalities: { input: ['text', 'video'] } };
  const video = (accepted, blocked) => ({ accepted, blocked, catalog_supported: true, route_allowed: true, api_formats: ['gemini'], probe_status: 'unknown' });
  const models = [{ ...model, ...inputs, id: 'takes-clips', video: video(true) }, { ...model, ...inputs, id: 'turned-off', video: video(false, 'policy') },
    { ...model, ...inputs, id: 'catalog-only' }, { ...model, id: 'text-only' }];
  // An address that was saved while the page had a filter for video opens the whole list.
  const ui = await mount(t, null);
  window.location = new URL('/connect?video=1', window.location);
  await ui.render(h(Models, { directory: { models } }));
  const page = ui.el;
  const row = id => page.by('data-model', id);
  assert.deepEqual(page.all(n => n.getAttribute('data-model')).map(n => n.getAttribute('data-model')), models.map(m => m.id));
  assert.equal(page.all(n => n.getAttribute('aria-pressed') !== null).length, 0);
  // Twice: in the column of a wide row and in the line of a narrow one.
  assert.equal(row('takes-clips').textContent.split('Reads video').length, 3);
  for (const id of ['turned-off', 'catalog-only', 'text-only']) assert.doesNotMatch(row(id).textContent, /video/, id);
  // Every row leads to the same place, so none has an entry of its own.
  assert.equal(page.all(n => n.tagName === 'A').length, 0);
});

test('prices preserve server order and region flags; hidden provider names stay out of the drawer', async () => {
  const { ModelDetails } = await load('pages/connect/models.tsx');
  const { Sheet } = await load('components/ui/sheet.tsx');
  const first = { ...model, data_leaves_region: true, prices_by_provider: [
    { provider: 'z-first', price: { currency: 'CNY', input: 4, output: 8, cache_read: 0 } },
    { provider: 'a-<escape>', price: { currency: 'USD', input: 0, output: 2, cache_write: .5 } },
  ] };
  const detail = (value, show) => markup(Sheet, { children: h(ModelDetails, { model: value, show }) });
  const visible = detail(first, true);
  assert.match(visible, /z-first.*4\.00 CNY.*8\.00 CNY.*0\.00 CNY.*a-&lt;escape&gt;.*\$0\.00.*\$0\.50/);
  assert.match(visible, /128,000.*8,192/)
  assert.match(visible, /data-cap="structured_output" data-state="unknown".*Unknown/)
  assert.doesNotMatch(visible, /<details/);
  assert.match(visible, /href="\/connect\/tools\?model=team%2Fa%2Bb"/);
  const hidden = detail({ ...first, price: null }, false);
  assert.match(hidden, /— \/ —/);
  assert.doesNotMatch(hidden, /z-first|escape|CNY|\$0\.00/);
  assert.match(hidden, /leave.*region/i);
  assert.match(detail({ ...first, data_leaves_region: false }, false), /stay.*region/i);
});

test('a member sees that a price is official, and whose only when the gateway names it', async () => {
  const { ModelDetails } = await load('pages/connect/models.tsx');
  const { Sheet } = await load('components/ui/sheet.tsx');
  const detail = (extra, lang) => markup(Sheet, { children: h(ModelDetails, { model: { ...model, price: { currency: 'USD', input: 1, output: 2, ...extra } }, show: true }) }, lang);
  const list = { id: 'zhipuai', name: 'Zhipu AI', display_names: { en: 'Zhipu AI', 'zh-CN': '智谱 AI' }, site: 'china', official: true };
  assert.match(detail({ official: true, list }), />Official price of Zhipu AI \(China\)</);
  assert.match(detail({ official: true, list }, 'zh-CN'), />智谱 AI（中国站）官方价</);
  assert.match(detail({ official: true }), />Official price of the maker</);
  assert.doesNotMatch(detail({}), /data-official-price/);
});

test('a model that returns no tokens has no output price for a member', async () => {
  const { Models, ModelDetails } = await load('pages/connect/models.tsx');
  const { Sheet } = await load('components/ui/sheet.tsx');
  const price = { currency: 'USD', input: .02, output: 0 };
  const of = (model_type, extra = {}) => ({ ...model, model_type, price: { ...price, ...extra }, prices_by_provider: [
    { provider: 'one', price: { ...price, ...extra } }, { provider: 'two', price: { ...price, input: .03, ...extra } },
  ] });
  const list = value => markup(Models, { directory: { models: [value] } });
  const detail = value => markup(Sheet, { children: h(ModelDetails, { model: value, show: true }) });
  for (const type of ['embedding', 'rerank']) {
    assert.match(list(of(type)), /\$0\.02 · input only/, type);
    // Beside a price without output, the label names the input alone.
    assert.match(list(of(type)), /\$0\.02 · Input per 1M tokens</, type);
    assert.match(list(of(type, { output: .04 })), /\$0\.04 · Input \/ output per 1M tokens</, type);
    assert.doesNotMatch(list(of(type)), /\$0\.00/, type);
    assert.match(detail(of(type)), />Input per 1M tokens<\/dt><dd[^>]*>\$0\.02</, type);
    assert.doesNotMatch(detail(of(type)), /\$0\.00|>Output</, type);
    assert.match(list(of(type, { output: .04 })), /\$0\.02 \/ \$0\.04/, type);
    assert.match(detail(of(type, { output: .04 })), />Output<.*\$0\.04/, type);
  }
  assert.match(list(of('chat')), /\$0\.02 \/ \$0\.00/);
  assert.match(detail(of(undefined)), />Output<.*\$0\.00/);
});

test('the usage page names clients in its filter and keeps the recorded value', async t => {
  const { default: Usage } = await load('pages/usage.tsx');
  const recent = ['claude-code', 'none', 'other'].map(client => ({ request_id: client, time: new Date().toISOString(), capability: 'model:m',
    requested_model: 'm', status: 'ok', latency_ms: 1, client }));
  const ui = await mount(t, h(Usage, { hash: '#usage', title: '' }), {
    api: path => path.startsWith('/portal/api/usage?') ? Response.json({ recent }) : Response.json({ models: [], keys: [], daily: [] }),
  });
  openable(t);
  assert.deepEqual((await filterMenu(ui, 'client')).map(n => [n.getAttribute('data-value'), n.textContent]), [['claude-code', 'Claude Code'], ['none', 'Not provided'], ['other', 'Other client']]);
});

test('session limit refresh distinguishes active holds, missing balances, errors and no limits', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const row = { period: 'daily', layer: 'person', currency: 'USD', limit: 5000000, held: 1000000, spent: 4000000,
    remaining: 0, resets_at: '2026-12-14T00:00:00+08:00' };
  const next = Promise.withResolvers();
  const replies = [next.promise, { limits: [{ ...row, remaining: 1000000, held: 0 }] },
    { limits: [{ ...row, remaining: null, spent: null, held: null }] }, { limits: [] },
    Response.json({ error: 'private detail' }, { status: 503, headers: { 'X-Tollarch-Request-Id': 'req-<img>' } }),
    { limits: [{ ...row, spent: row.limit, held: 0 }] }, { limits: [{ ...row, currency: attack }] }];
  const data = { '/portal/api/me': { principal: { user: 'member' }, capabilities: [] }, '/portal/api/models': { models: [] },
    '/portal/api/keys': { keys: [] }, '/portal/api/usage/daily': { daily: [], by_capability: [] }, '/portal/api/usage?n=5': { recent: [] } };
  const ui = await mount(t, h(Connect, { hash: '#connect' }), { api: async path => {
    const reply = path === '/portal/api/me/limits' ? await replies.shift() : data[path];
    return reply instanceof Response ? reply : Response.json(reply);
  } });
  const limits = ui.el.by('data-testid', 'member-limits');
  assert.ok(limits.by('data-state', 'loading'));
  await act(async () => { next.resolve({ limits: [row, { ...row, period: 'monthly', layer: 'group', currency: 'EUR', remaining: 5000 }] }); });
  assert.match(limits.textContent, /\$0\.00 left today.*Resets.*\$5\.00 of \$5\.00 used.*\$1\.00.*reserved for unfinished requests.*Personal.*Active requests.*< 0\.01 EUR left this month.*Limit per member/);
  assert.doesNotMatch(limits.textContent, /No limit:|Available/);
  await ui.click('Refresh');
  assert.match(limits.textContent, /\$1\.00 left today.*Near limit.*\$4\.00 of \$5\.00 used/);
  assert.doesNotMatch(limits.textContent, /Active requests|reserved/);
  await ui.click('Refresh');
  assert.match(limits.textContent, /Pending/);
  assert.doesNotMatch(limits.textContent, /\$0\.00|Limit reached/);
  await ui.click('Refresh');
  assert.ok(limits.by('data-state', 'empty'));
  await ui.click('Refresh');
  assert.match(limits.textContent, /req-<img>/);
  assert.doesNotMatch(limits.textContent, /private detail|No spending limit/);
  assert.equal(limits.tags('img').length, 0);
  await limits.button('Try again').click();
  assert.match(limits.textContent, /Used up, new requests are refused/);
  await ui.click('Refresh');
  assert.ok(limits.by('data-state', 'error'));
  assert.equal(replies.length, 0);
  assert.ok(ui.calls.every(c => c.url.startsWith('https://portal.invalid/portal/api/')));
});

test('the spending of the month stands once, and never disappears behind a card that does not show it', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const row = { period: 'monthly', layer: 'person', currency: 'USD', limit: 50e6, spent: 6e6, held: 0, remaining: 44e6, resets_at: '2027-01-01T00:00:00Z' };
  const bill = { capability: 'chat', calls: 3, cost: { USD: 6 }, pending_cost_rows: 0, unpriced_rows: 0 };
  const cases = [
    ['the card shows it', [row], bill, false],
    ['a paused limit has no amount', [{ ...row, limit: 0, remaining: 0 }], bill, true],
    ['the card adds a reserve', [{ ...row, held: 2e6, remaining: 42e6 }], bill, true],
    ['a reserve that is not known', [{ ...row, held: null, remaining: null }], bill, true],
    ['only a shared limit', [{ ...row, layer: 'group_pool' }], bill, true],
    ['only a daily limit', [{ ...row, period: 'daily' }], bill, true],
    ['another amount', [{ ...row, spent: 5e6, remaining: 45e6 }], bill, true],
    ['a card that rounds the amount up', [{ ...row, spent: 6e3, remaining: 50e6 - 6e3 }], { ...bill, cost: { USD: .006 } }, true, '< $0.01'],
    ['costs that are missing in both, and the card says so', [{ ...row, unpriced_requests: 2 }], { ...bill, pending_cost_rows: 1, unpriced_rows: 1 }, false],
    ['more missing costs than the card names', [{ ...row, unpriced_requests: 1 }], { ...bill, pending_cost_rows: 1, unpriced_rows: 1 }, true],
    ['a cost that is not settled', [row], { ...bill, pending_cost_rows: 1 }, true],
    ['an unknown cost that the card does not name', [row], { ...bill, unpriced_rows: 1 }, true],
    ['no limit', [], bill, true],
  ];
  for (const [name, limits, by, shown, amount = '$6.00'] of cases) await t.test(name, async t => {
    const data = { '/portal/api/me': { principal: { user: 'member' }, capabilities: [] }, '/portal/api/models': { models: [] }, '/portal/api/keys': { keys: [] },
      '/portal/api/me/limits': { limits }, '/portal/api/usage/daily': { daily: [], by_capability: [by], month_timezone: 'UTC' } };
    const ui = await mount(t, h(Connect, { hash: '#connect' }), { api: async path => Response.json(data[path] ?? {}) });
    const section = ui.el.by('data-testid', 'member-limits').textContent;
    assert.equal(section.includes('Spent this month (UTC): ' + amount), shown, name + ': ' + section);
    assert.match(section, /Spending details/, name);
    assert.doesNotMatch(section, /Jump to models/, name);
  });
});

test('request details retain client, latency, cache, and a precise refusal reason', async () => {
  const { Details, Requests } = await load('pages/usage/requests.tsx');
  const { Sheet } = await load('components/ui/sheet.tsx');
  const { record, spent, publicNames, sumBills } = await load('pages/usage/data.ts');
  const raw = { request_id: 'example', capability: 'model:example', status: 'ok', time: '2026-12-10T12:00:00Z' };
  const make = partial => record({ ...raw, ...partial }, publicNames());
  const detail = row => markup(Sheet, { children: h(Details, { row, cost: '—' }) });
  const dims = [{ dim: 'cache_read_tokens', quantity: 25 }, { dim: 'input_tokens', quantity: 75 }];
  assert.match(detail(make({ client: 'codex', latency_ms: 85, dims })), /85 ms.*25%.*Codex/);
  assert.doesNotMatch(detail(make({})), /Client|Duration|Cache hits|Cache hit rate/);
  // The charge verdict comes from the gateway.
  const denied = make({ status: 'denied', reason: 'unpriced_model', charge: 'not_billed', dims });
  const failed = make({ request_id: 'other', status: 'error', reason: 'unpriced_model', cost_pending: true, charge: 'pending' });
  const ordinary = make({ status: 'denied' });
  assert.match(detail(denied), /no price yet/);
  assert.doesNotMatch(detail(ordinary), /no price yet/);
  assert.match(detail(failed), /This request failed/);
  assert.equal(sumBills([denied, failed]).pending_cost_rows, 1);
  for (const utc of [true, false]) {
    const table = markup(Requests, { rows: [denied, failed], utc });
    assert.doesNotMatch(table, /no price yet|This request failed/);
    assert.match(table, /Refused.*No price.*Not billed.*Pending/);
  }
  const notes = { pending: 'Pending', unpriced: 'Unpriced' };
  for (const [cost, expected] of [[.04, '$0.04'], [undefined, 'Unpriced'], [0, '$0.00'], [.001, '< $0.01']]) {
    const r = make({ status: 'error', charge: cost === undefined ? 'unpriced' : undefined, dims: [{ ...dims[0], price_status: 'priced', currency: 'USD', cost }] });
    assert.equal(spent(r, notes, '—'), expected);
  }
  assert.equal(spent({ cost: {}, pending_cost_rows: 0 }, notes, '—'), '—');
});

test('an amount spent keeps sub-cent totals per currency, and pending apart from zero', async () => {
  const { spent, sumBills } = await load('pages/usage/data.ts');
  for (const [cost, pending_cost_rows, text] of [
    [{ CNY: 4 }, 0, '4.00 CNY'], [{ CNY: 0 }, 0, '0.00 CNY'], [{ CNY: 0, USD: 0 }, 0, '$0.00 + 0.00 CNY'],
    [{ USD: .0015, CNY: .004 }, 0, '< $0.01 + < 0.01 CNY'], [{}, 1, 'Pending'],
  ]) assert.equal(spent(sumBills([{ calls: 1, cost, pending_cost_rows }]), { pending: 'Pending', unpriced: 'Unpriced' }, '—'), text);
});

test('seven-day usage keeps confirmed spend beside pending charges', async () => {
  const { sumBills, money } = await load('pages/usage/data.ts');
  const { SpendCard } = await load('pages/overview/cards.tsx');
  const daily = Array.from({ length: 7 }, (_, index) => ({
    day: '2026-12-0' + (index + 1), calls: 100, errors: 0, cost: { USD: 1 }, pending_cost_rows: 0,
  }));
  const card = bill => markup(SpendCard, {
    overview: { ...bill, errors: 0, error_rate: 0, active_people: 1 }, flows: { failovers: [] },
    range: { from: daily[0].day, to: daily[6].day },
  });
  const complete = sumBills(daily);
  assert.match(card(complete), />Spent<.*\$7\.00.*7 days/);
  assert.doesNotMatch(card(complete), /unknown cost/);
  daily[1].pending_cost_rows = 1;
  const total = sumBills(daily);
  assert.deepEqual(total, { calls: 700, cost: { USD: 7 }, pending_cost_rows: 1, unpriced_rows: 0 });
  assert.match(card(total), />Confirmed spend<.*\$7\.00.*1 more has an unknown cost; the real spend may be higher.*7 days/);
  assert.equal(money(total.cost, total.pending_cost_rows, 'Pending'), '$7.00 + Pending');
});


test('member model search finds unentitled requestable models and submits 1-click inline requests (201 and 409)', async t => {
  const { Models } = await load('pages/connect/models.tsx');
  const capabilities = [
    { id: 'model:managed/claude-opus-4-6', kind: 'model', name: 'claude-opus-4-6', entitled: false, available: true, client_protocols: ['anthropic'] },
    { id: 'model:managed/gpt-5-pro', kind: 'model', name: 'gpt-5-pro', entitled: false, available: true, client_protocols: ['openai-responses'] },
  ];
  const directory = {
    show_providers: true,
    models: [{ ...model, id: 'gpt-5', name: 'gpt-5' }],
  };
  const statuses = [201, 409];
  const ui = await mount(t, null, {
    prefs: { 'tollarch-lang': 'zh-CN' },
    api: (path, options) => {
      assert.equal(path, '/portal/api/requests');
      assert.equal(options.method, 'POST');
      const status = statuses.shift();
      const parsed = JSON.parse(options.body);
      return Response.json(
        status === 409 ? { error: { type: 'conflict' } } : { status: 'pending', capability: parsed.capability, reason: parsed.reason },
        { status },
      );
    },
  });
  const timers = new Set();
  ui.win.setTimeout = fn => { timers.add(fn); return fn; };
  ui.win.clearTimeout = fn => timers.delete(fn);
  const flushDebounce = () => act(async () => {
    for (const fn of [...timers]) { timers.delete(fn); fn(); }
  });
  await ui.render(h(Models, { directory, capabilities, onRun() {} }));

  // Search "opus": entitled models have 0 hits, requestable hits claude-opus-4-6 without empty state
  const searchInput = ui.find('input', n => n.getAttribute('type') === 'search');
  await searchInput.input('opus');
  await flushDebounce();
  assert.doesNotMatch(ui.el.textContent, /没有匹配的模型/);
  assert.match(ui.el.textContent, /claude-opus-4-6/);
  assert.doesNotMatch(ui.el.textContent, /gpt-5-pro/);
  assert.doesNotMatch(ui.el.textContent, /日常研发.*代码评审.*故障排查.*评测对比/);

  // Expand only the clicked row; preset reasons appear on demand and focus moves into reasons
  const opusTrigger = ui.el.by('data-testid', 'request-trigger-claude-opus-4-6');
  assert.ok(opusTrigger, 'request-trigger-claude-opus-4-6 button present');
  assert.equal(opusTrigger.textContent, '申请');
  assert.equal(opusTrigger.getAttribute('aria-label'), '申请 claude-opus-4-6');
  assert.equal(opusTrigger.getAttribute('aria-expanded'), 'false');
  assert.equal(ui.el.by('data-testid', 'inline-request-claude-opus-4-6'), undefined);
  await opusTrigger.click();
  assert.equal(opusTrigger.getAttribute('aria-expanded'), 'true');
  assert.match(ui.el.textContent, /日常研发.*代码评审.*故障排查.*评测对比/);
  const opusRow = ui.el.by('data-testid', 'requestable-row-claude-opus-4-6');
  const firstReason = opusRow.tags('button').find(n => n.textContent === '日常研发');
  assert.equal(ui.doc.activeElement, firstReason, 'focus enters reason presets on expand');

  // Escape during IME composition keeps the panel open
  await ui.el.by('data-testid', 'request-panel-claude-opus-4-6').emit('keydown', { key: 'Escape', isComposing: true, stopPropagation() {} });
  assert.ok(ui.el.by('data-testid', 'request-panel-claude-opus-4-6'), 'IME composing Escape must not collapse panel');

  // Escape and Cancel both collapse and return focus to trigger
  await ui.el.by('data-testid', 'request-panel-claude-opus-4-6').emit('keydown', { key: 'Escape', stopPropagation() {} });
  assert.equal(ui.el.by('data-testid', 'request-panel-claude-opus-4-6'), undefined);
  assert.equal(ui.doc.activeElement, ui.el.by('data-testid', 'request-trigger-claude-opus-4-6'), 'Escape returns focus to trigger');
  await ui.el.by('data-testid', 'request-trigger-claude-opus-4-6').click();
  await opusRow.tags('button').find(n => n.textContent === '取消').click();
  assert.equal(ui.el.by('data-testid', 'request-panel-claude-opus-4-6'), undefined);
  assert.equal(ui.doc.activeElement, ui.el.by('data-testid', 'request-trigger-claude-opus-4-6'), 'Cancel returns focus to trigger');

  // Expand again; submit button has distinct label ("提交申请") and submits with default preset
  await ui.el.by('data-testid', 'request-trigger-claude-opus-4-6').click();
  const opusBtn = ui.el.by('data-testid', 'inline-request-claude-opus-4-6');
  assert.ok(opusBtn, 'inline-request-claude-opus-4-6 button present');
  assert.equal(opusBtn.textContent, '提交申请');
  await opusBtn.click();
  assert.equal(ui.calls.length, 1);
  assert.deepEqual(JSON.parse(ui.calls[0].body), { capability: 'model:managed/claude-opus-4-6', reason: '日常研发' });
  assert.match(ui.el.textContent, /已提交 · 审批中/);
  assert.equal(ui.el.by('data-testid', 'request-panel-claude-opus-4-6'), undefined);
  assert.equal(ui.doc.activeElement, opusRow, 'focus moves to submitted row when trigger disappears');

  // Clear search -> both models visible; expand gpt-5-pro, pick "代码评审", submit (409 duplicate transitions to pending too)
  await searchInput.input('');
  await flushDebounce();
  const gptRow = ui.el.by('data-testid', 'requestable-row-gpt-5-pro');
  assert.ok(gptRow);
  assert.equal(ui.el.by('data-testid', 'request-panel-gpt-5-pro'), undefined);
  await ui.el.by('data-testid', 'request-trigger-gpt-5-pro').click();
  const evaluation = gptRow.tags('button').find(n => n.textContent === '评测对比');
  await evaluation.click();
  assert.equal(evaluation.getAttribute('aria-pressed'), 'true');

  await gptRow.tags('button').find(n => n.textContent === '代码评审').click();
  await ui.el.by('data-testid', 'inline-request-gpt-5-pro').click();
  assert.equal(ui.calls.length, 2);
  assert.deepEqual(JSON.parse(ui.calls[1].body), { capability: 'model:managed/gpt-5-pro', reason: '代码评审' });
  assert.equal(gptRow.getAttribute('data-request-state'), 'pending');

  // Search non-existent model -> still shows "没有匹配的模型"
  await searchInput.input('nonexistent-xyz');
  await flushDebounce();
  assert.match(ui.el.textContent, /没有匹配的模型/);
});

test('Chinese limit alerts never promise an automatic reset for paused spending or a total key limit', async t => {
  const { default: Connect } = await load('pages/connect.tsx');
  const base = { currency: 'USD', remaining: 0, spent: 0, held: 0 };
  const data = {
    '/portal/api/me': { principal: { user: 'member' }, capabilities: [] },
    '/portal/api/models': { models: [] }, '/portal/api/usage?n=5': { recent: [] },
    '/portal/api/usage/daily': { daily: [], by_capability: [] },
    '/portal/api/me/limits': { limits: [
      { ...base, layer: 'person', period: 'daily', limit: 0, resets_at: '2026-12-14T00:00:00Z' },
      { ...base, layer: 'key', period: 'total', limit: 1000, spent: 1000, label: 'Laptop' },
    ] },
  };
  const ui = await mount(t, h(Connect, { hash: '#connect' }), {
    prefs: { 'tollarch-lang': 'zh-CN' }, api: async path => Response.json(data[path]),
  });
  const banner = ui.el.by('data-testid', 'connect-alert-banner');
  assert.doesNotMatch(banner.textContent, /自动恢复|下个周期/);
  assert.match(banner.textContent, /第一条上限写明了原因/);
  assert.match(ui.el.by('data-period', 'daily').textContent, /消费已暂停/);
  assert.doesNotMatch(ui.el.by('data-period', 'daily').textContent, /重置|已用|上限/);
  const key = ui.el.by('data-period', 'total');
  assert.match(key.textContent, /已用完.*Laptop/);
  assert.doesNotMatch(key.textContent, /重置|恢复/);
});
