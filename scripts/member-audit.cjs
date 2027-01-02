// Shared account and request surfaces reached from the onboarding flow.
const assert = require('node:assert/strict');
const test = require('node:test');
const { act, h, load, markup, mount, openable } = require('./member-fixture.cjs');
const { panelHistory } = require('./portal-react.cjs');

const person = { user: 'local:opaque', name: 'Member <mail>', email: 'member@example.test', source: 'config',
  groups: ['product_team'], calls: 2, pending_cost_rows: 1, spent: {} };
const attack = '<img src=x onerror=1>';
const group = { name: 'product_team', admin: false, members: [person.user], allow: ['model:*', attack],
  access: { all_models: true, providers: [], patterns: [], models: [], configured: [], other: [attack], revision: 'r' }, member_limits: [] };
const row = { time: '2026-12-05T08:00:00Z', request_id: 'a+b/2', capability: 'model:chat', user: person.user, status: 'ok' };
const attempts = [
  { status: 'error', http_status: 429, latency_ms: 20, upstream_model: 'm-a' },
  { status: 'ok', http_status: 200, latency_ms: 60, upstream_model: 'm-b', supplier_name: 'Fireworks AI',
    connection_id: 'account', deployment_id: 'east', dims: [{ dim: 'output_tokens', quantity: 0 }] },
];
const failure = (status, id) => Response.json({ message: 'private detail' }, { status, headers: { 'X-Tollarch-Request-Id': id } });

test('a record keeps attempts in order, their models, usage and preflight refusals', async () => {
  const { RequestView } = await load('pages/traces/request.tsx');
  const render = change => markup(RequestView, { names: new Map(), row: { ...row, ...change } });
  const notSent = render({ status: 'denied', cause: 'price', charge: 'not_billed', cost_status: 'not_billed', observed: { kind: 'not_sent' } });
  assert.match(notSent, /Not sent to a provider.*No price.*Not billed/);
  const html = render({ attempts: attempts.map((a, i) => ({ ...a, account_name: ['First', 'Second'][i] })),
    dims: attempts[1].dims, observed: { kind: 'ok', account: 'Second' } });
  assert.match(html, /Succeeded.* with Second.*m-b.*First.*HTTP 429.*Second.*HTTP 200.*Output 0/);
  assert.doesNotMatch(html, /<details|>account<|>east</);
  const probe = { capability: 'channel:probe/east', origin: 'test', status: 'error', cause: 'input', observed: { kind: 'not_sent' } };
  const stopped = render({ ...probe, skipped_channels: [{ deployment_id: 'east', reason: 'input_blocked: private detail' }], skipped_causes: ['input'] });
  assert.match(stopped, /Administrator test.*Input not supported.*Not tried/);
  assert.doesNotMatch(stopped, /private detail|HTTP 200|>east</);
});

test('requests load member names directly, filter multiple attempts, and count each outcome apart', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const rows = [{ ...row, attempts }, { ...row, request_id: 'failed', status: 'error' },
    { ...row, request_id: 'unknown', status: 'unknown' }];
  const summary = { calls: 5, failed: 1, stopped: 2, unknown: 1, buckets: [{ time: row.time, end: '2026-12-05T08:01:00Z', calls: 5, failed: 1, stopped: 2, unknown: 1 }] };
  const choices = { models: ['chat'], accounts: [{ id: 'account', name: 'Fireworks AI' }] };
  const ui = await mount(t, null, {
    api: path => {
      if (path === '/admin/api/directory/names') return Response.json({ people: [person] });
      // The gateway applies the filters; the page lists what it returns.
      const listed = path.includes('multiple=1') ? rows.slice(0, 1) : rows;
      return Response.json({ rows: listed, matched: listed.length, summary, choices });
    },
  });
  const timers = new Map();
  ui.win.setTimeout = (fn, delay) => { timers.set(fn, delay); return fn; };
  ui.win.clearTimeout = fn => timers.delete(fn);
  const settle = () => act(async () => {
    for (const [fn, delay] of [...timers]) if (delay === 200 && timers.delete(fn)) await fn();
  });
  await ui.render(h(Traces, { hash: '#traces' }));
  await settle();
  assert.ok(ui.calls.some(c => c.url.endsWith('/admin/api/directory/names')));
  assert.ok(ui.calls.some(c => c.url.includes('/admin/api/audit?limit=50&include_config=0&from=')));
  assert.match(ui.find('table').textContent, /Cost.*Member <mail>.*chat/);
  assert.doesNotMatch(ui.find('table').textContent, /local:opaque|a\+b\/2/);
  assert.equal(ui.el.tags('mail').length, 0);
  assert.match(ui.find('figcaption').textContent, /5 requests · 1 failed · 2 canceled or refused · 1 in progress/);
  // One part of the bar for each: succeeded, stopped, running and failed, from the top.
  const bar = ui.find('figure').tags('rect').filter(n => n.getAttribute('class') !== 'fill-transparent').map(n => [n.getAttribute('class'), n.getAttribute('y'), n.getAttribute('height')].join(' '));
  assert.deepEqual(bar, ['fill-success 0 1', 'fill-warning 1 2', 'fill-chart-2 3 1', 'fill-destructive 4 1']);
  await ui.render(h(Traces, { hash: '#traces?multiple=1' }));
  await settle();
  assert.ok(ui.calls.some(c => /\/admin\/api\/audit\?.*multiple=1/.test(c.url)));
  assert.deepEqual(ui.find('table').tags('a').map(n => n.getAttribute('data-request-id')).filter(Boolean), [row.request_id]);
  await ui.render(h(Traces, { hash: '#traces?user=' + encodeURIComponent(person.user) }));
  const people = ui.find('button', n => n.getAttribute('data-filter') === 'user');
  assert.equal(people.textContent, 'Member' + person.name);
  assert.equal(people.disabled, false);
});

const field = (id, value, more = {}) => ({ id, label: { model: 'Model', user: 'Member', ip: 'IP address', multiple: 'Several attempts' }[id], value, kind: 'choice', options: [], ...more });

test('every filter is a chip that names its value, with its own button to remove it', async t => {
  const { ListFilters } = await load('components/filters.tsx');
  const change = t.mock.fn(), clear = t.mock.fn();
  const show = (user, model, multiple) => h(ListFilters, { change, clear, fields: [
    field('user', user, { options: [{ value: 'u1', label: attack }] }), field('model', model), field('multiple', multiple, { kind: 'flag', on: 'Two or more' })] });
  const ui = await mount(t, show('u1', '', ''));
  const chips = () => ui.el.by('role', 'group').tags('button');
  const names = () => chips().map(n => n.getAttribute('aria-label') ?? n.textContent);
  assert.deepEqual(names(), ['Member: ' + attack + ', filter on', 'Remove filter Member: ' + attack, 'Model, no filter', 'Several attempts', 'Clear filters']);
  // The full name of a cut value, and never a button in a button.
  assert.equal(ui.find('button', n => n.getAttribute('data-filter') === 'user').getAttribute('title'), attack);
  for (const button of chips()) assert.equal(button.tags('button').length, 1);

  const chip = ui.find('button', n => n.getAttribute('data-filter') === 'user');
  await ui.find('button', n => n.getAttribute('data-remove') === 'user').click();
  assert.deepEqual(change.mock.calls.at(-1).arguments, ['user', '']);
  await ui.render(show('', '', ''));
  assert.equal(document.activeElement, chip, 'the focus stays on the chip');
  assert.equal(chip.isConnected, true);
  assert.deepEqual(names(), ['Member, no filter', 'Model, no filter', 'Several attempts']);

  const flag = () => ui.find('button', n => n.getAttribute('data-filter') === 'multiple');
  assert.equal(flag().getAttribute('aria-pressed'), 'false');
  await flag().click();
  assert.deepEqual(change.mock.calls.at(-1).arguments, ['multiple', '1']);
  await ui.render(show('', 'gone', '1'));
  assert.equal(flag().getAttribute('aria-pressed'), 'true');
  await flag().click();
  assert.deepEqual(change.mock.calls.at(-1).arguments, ['multiple', '']);
  // A value from a link that the list does not have still shows.
  assert.ok(names().includes('Model: gone, filter on'));
  document.activeElement = null;
  await ui.click('Clear filters');
  assert.equal(clear.mock.callCount(), 1);
  assert.equal(document.activeElement, chip);
});

test('a filter menu takes one choice by pointer or keyboard, and searches a long list', async t => {
  const { FilterMenu } = await load('components/filters.tsx');
  const change = t.mock.fn(), close = t.mock.fn();
  const options = n => Array.from({ length: n }, (_, i) => ({ value: 'v' + i, label: 'model-' + i }));
  const ui = await mount(t, h('div'));
  document.getElementById = () => null;
  const show = (n, value = '') => ui.render(h(FilterMenu, { key: n + value, field: field('model', value, { options: options(n) }), change, close }));
  const listed = () => ui.el.all(n => n.getAttribute('role') === 'option').map(n => n.textContent);
  await show(8, 'v2');
  assert.equal(ui.el.tags('input').length, 0);
  const list = ui.find('div', n => n.getAttribute('role') === 'listbox');
  assert.equal(list.getAttribute('tabIndex') ?? list.getAttribute('tabindex'), '0');
  assert.equal(ui.el.all(n => n.getAttribute('aria-selected') === 'true')[0].textContent, 'model-2');
  await list.emit('keydown', { key: 'ArrowDown' });
  await list.emit('keydown', { key: 'Enter' });
  assert.deepEqual([change.mock.calls.at(-1).arguments, close.mock.callCount()], [['v3'], 1]);
  await ui.click('model-2');
  assert.deepEqual([change.mock.callCount(), close.mock.callCount()], [1, 2], 'the value in effect only closes the menu');

  // A long name wraps. The row neither cuts it nor hides a part.
  const long = 'provider/' + 'very-long-model-name-'.repeat(8);
  await ui.render(h(FilterMenu, { key: 'long', field: field('model', '', { options: [{ value: long, label: long }] }), change, close }));
  const entry = ui.el.all(n => n.getAttribute('role') === 'option')[0];
  assert.equal(entry.textContent, long);
  assert.match(entry.getAttribute('class'), /wrap-anywhere/);
  for (const n of entry.all(n => n.nodeType === 1)) assert.doesNotMatch(n.getAttribute('class') ?? '', /truncate|line-clamp|overflow-hidden|whitespace-nowrap/);

  await show(12);
  const search = ui.find('input');
  assert.equal(search.getAttribute('aria-label'), 'Find model');
  await search.input('EL-11');
  assert.deepEqual(listed(), ['model-11']);
  await search.emit('keydown', { key: 'Enter' });
  assert.deepEqual(change.mock.calls.at(-1).arguments, ['v11']);
  await search.input('nothing');
  assert.match(ui.el.textContent, /Nothing matches/);
  await show(0);
  assert.match(ui.el.textContent, /nothing to choose from/);
  assert.doesNotMatch(ui.el.textContent, /Nothing matches/);
});

test('an address in the list shows its place on tap and keyboard focus, and does not open the record', async t => {
  const { ListedIP } = await load('components/ip-place.tsx');
  const opened = t.mock.fn();
  const ui = await mount(t, null);
  openable(t);
  await ui.render(h('div', { onClick: opened }, h(ListedIP, { value: '8.8.8.8', place: { country: 'US', operator: 'Google LLC' } })));
  const details = () => document.body.by('data-slot', 'popover-content');
  const address = ui.find('button');
  assert.equal(details(), undefined);
  const tap = await address.click();
  assert.equal(details().getAttribute('aria-label'), 'Location of 8.8.8.8');
  assert.match(details().textContent, /^8\.8\.8\.8United States · Google LLC \(approximate\)Estimated from the IP address/);
  assert.ok(tap.defaultPrevented);
  assert.equal(opened.mock.callCount(), 0);
  assert.equal(document.activeElement, details(), 'the details can be read and copied by keyboard');
  await details().emit('keydown', { key: 'Escape' });
});

test('the member filter offers service accounts by name and takes the gateway\'s word for the one in use', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const { FilterMenu } = await load('components/filters.tsx');
  const directory = { people: [{ user: 'u1', name: 'Report job' }], service_accounts: [{ id: 'svc_1', name: 'Report job' }, { id: 'svc_2', name: 'Nightly' }] };
  // The names in the directory are older than the answer to the list.
  const now = { svc_1: { name: 'Monthly report' }, svc_2: { deleted: true }, svc_new: { name: 'Made just now' }, svc_gone: { deleted: true }, svc_unread: {} };
  let polled = 0;
  const ui = await mount(t, null, { api: path => {
    if (path === '/admin/api/directory/names') return Response.json(directory);
    if (!path.startsWith('/admin/api/audit')) return Response.json({ connections: [] });
    const user = new URL(path, 'https://portal.invalid').searchParams.get('user');
    polled++;
    return Response.json({ rows: [], matched: 0, summary: { calls: 0, failed: 0, unknown: 0, buckets: [] },
      choices: { models: [], accounts: [], ...(now[user] && { service_account: { id: user, ...now[user] } }) } });
  } });
  const chip = () => ui.find('button', n => n.getAttribute('data-filter') === 'user').textContent;
  for (const [user, shown] of [['svc_1', 'Monthly report · Service account'], ['svc_2', 'Deleted service account · svc_2'], ['svc_new', 'Made just now · Service account'],
    ['svc_gone', 'Deleted service account · svc_gone'], ['svc_unread', 'Service account · svc_unread'], ['u1', 'Report job']]) {
    await ui.render(h(Traces, { key: user, hash: '#traces?user=' + user }));
    await act(async () => {});
    assert.equal(chip(), 'Member' + shown);
  }
  assert.ok(polled >= 6);
  openable(t);
  const change = t.mock.fn();
  const options = [{ value: 'u1', label: 'Report job' }, { value: 'svc_1', label: 'Report job', note: 'Service account' }];
  await ui.render(h(FilterMenu, { field: { id: 'user', kind: 'choice', label: 'Member', value: '', options }, change, close() {} }));
  const shown = ui.el.tags('button').filter(n => n.getAttribute('role') === 'option');
  assert.deepEqual(shown.map(n => n.textContent), ['Report job', 'Report job Service account']);
  await shown[1].click();
  assert.deepEqual(change.mock.calls[0].arguments, ['svc_1']);
});

test('the records say how many tests are left out, show them on request, and keep that in the address and the CSV', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const listed = { ...row, origin: 'client', client: 'codex' }, tested = { ...row, request_id: 'tested', origin: 'test', tested: 'tool_call' };
  const ui = await mount(t, null, { api: path => {
    if (path === '/admin/api/directory/names') return Response.json({ people: [person] });
    if (path.startsWith('/admin/api/audit.csv')) return new Response('time_utc\n', { headers: { 'content-type': 'text/csv' } });
    if (!path.startsWith('/admin/api/audit')) return Response.json({ connections: [] });
    const origin = new URL(path, 'https://portal.invalid').searchParams.get('origin');
    const rows = origin === 'all' ? [tested, listed] : [listed];
    return Response.json({ rows, matched: rows.length, hidden_tests: origin ? 0 : 1, unknown_origin: 0, choices: { models: ['chat'], accounts: [] },
      summary: { calls: rows.length, failed: 0, unknown: 0, buckets: [{ time: row.time, end: '2026-12-05T08:01:00Z', calls: rows.length, failed: 0, unknown: 0 }] } });
  } });
  const paths = [];
  ui.win.history = { ...ui.win.history, replaceState: (_, __, to) => paths.push(to) };
  await ui.render(h(Traces, { hash: '#traces' }));
  await act(async () => {});
  const line = () => ui.el.by('data-testid', 'hidden-tests');
  assert.equal(line().textContent, '1 administrator test in this period is not shown.Show');
  assert.doesNotMatch(ui.find('table').textContent, /Administrator test/);
  const button = line().tags('button')[0];
  await button.click();
  await act(async () => { await new Promise(done => setTimeout(done, 250)); });
  assert.equal(paths.at(-1), '/traces?origin=all');
  assert.match(ui.calls.at(-1).url, /[?&]origin=all/);
  assert.match(ui.find('table').textContent, /Administrator testTool use/);
  assert.equal(line().textContent, 'Administrator tests are shown.Hide');
  assert.ok(line().tags('button')[0] === button, 'the button keeps the focus');
  assert.equal(ui.find('button', n => n.getAttribute('data-filter') === 'origin').textContent, 'OriginAll, with administrator tests');
  // An address opens the same selection, with the other filters, and the CSV has it too.
  await ui.render(h(Traces, { key: 'link', hash: '#traces?origin=test&model=chat' }));
  await act(async () => {});
  assert.match(ui.calls.filter(c => c.url.includes('/admin/api/audit?')).at(-1).url, /model=chat&.*origin=test|origin=test&.*model=chat/);
  assert.equal(line(), undefined);
  globalThis.URL.createObjectURL ??= () => 'blob:x';
  await ui.click('Export CSV');
  await act(async () => {});
  const csvParams = new URL(ui.calls.filter(c => c.url.includes('audit.csv')).at(-1).url).searchParams;
  assert.equal(csvParams.get('model'), 'chat');
  assert.equal(csvParams.get('origin'), 'test');
  assert.ok(csvParams.get('from') && csvParams.get('to'), 'default bounded window carries into CSV export');
  assert.equal(csvParams.get('include_config'), null);
});

test('Show and Hide keep the selected bar, so they add and remove the tests that were counted', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const at = minute => new Date(Date.parse(row.time) + minute * 60000).toISOString();
  const all = [[0, 'client'], [0, 'test'], [1, 'client'], [1, 'test'], [1, 'test']]
    .map(([minute, origin], i) => ({ ...row, request_id: 'r' + i, time: at(minute), origin }));
  const ui = await mount(t, null, { api: path => {
    if (path === '/admin/api/directory/names') return Response.json({ people: [person] });
    if (!path.startsWith('/admin/api/audit')) return Response.json({ connections: [] });
    // The gateway's rules: the summary has the whole period, the rows and the number of tests one bar.
    const q = new URL(path, 'https://portal.invalid').searchParams, tests = q.get('origin') === 'all';
    const inBar = r => (!q.get('since') || r.time >= q.get('since')) && (!q.get('until') || r.time < q.get('until'));
    const kept = all.filter(r => tests || r.origin !== 'test'), rows = kept.filter(inBar);
    return Response.json({ rows, matched: rows.length, unknown_origin: 0, choices: { models: ['chat'], accounts: [] },
      hidden_tests: tests ? 0 : all.filter(r => r.origin === 'test' && inBar(r)).length,
      summary: { calls: kept.length, failed: 0, unknown: 0, buckets: [0, 1].map(m => ({ time: at(m), end: at(m + 1), calls: kept.filter(r => r.time === at(m)).length, failed: 0, unknown: 0 })) } });
  } });
  ui.win.history = { ...ui.win.history, replaceState() {} };
  await ui.render(h(Traces, { hash: '#traces' }));
  const settle = () => act(async () => { await new Promise(done => setTimeout(done, 250)); });
  await settle();
  const line = () => ui.el.by('data-testid', 'hidden-tests');
  const listed = () => ui.el.all(n => n.getAttribute?.('data-request-id')).length;
  const bars = () => ui.el.tags('figure')[0].tags('button').filter(n => n.getAttribute('aria-pressed') !== null);
  assert.match(line().textContent, /^3 administrator tests in this period/);
  await bars()[1].click();
  await settle();
  assert.match(line().textContent, /^2 administrator tests in the selected bar/);
  assert.equal(listed(), 1);
  await line().tags('button')[0].click();
  await settle();
  assert.equal(listed(), 3, 'the two tests of the bar join its request');
  assert.equal(bars()[1].getAttribute('aria-pressed'), 'true');
  await line().tags('button')[0].click();
  await settle();
  assert.equal(listed(), 1);
  assert.equal(bars()[1].getAttribute('aria-pressed'), 'true');
});

test('the address of a bar keeps working when the default period has moved on', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const bar = { time: row.time, end: '2026-12-05T08:01:00Z', calls: 1, failed: 0, unknown: 0 };
  const ui = await mount(t, null, { api: path => path === '/admin/api/directory/names' ? Response.json({ people: [person] })
    : !path.startsWith('/admin/api/audit') ? Response.json({ connections: [] })
    : Response.json({ rows: [row], matched: 1, choices: { models: ['chat'], accounts: [] }, summary: { calls: 1, failed: 0, unknown: 0, buckets: [bar] } }) });
  const paths = [];
  ui.win.history = { ...ui.win.history, replaceState: (_, __, to) => paths.push(to) };
  const settle = () => act(async () => { await new Promise(done => setTimeout(done, 250)); });
  const query = address => Object.fromEntries(new URL(address, 'https://portal.invalid').searchParams);
  const sent = () => query(ui.calls.filter(c => c.url.includes('/admin/api/audit?')).at(-1).url);
  const pick = () => ui.el.tags('figure')[0].tags('button').find(n => n.getAttribute('aria-pressed') !== null);
  const picked = { since: '2026-12-05T08:00:00.000Z', until: '2026-12-05T08:01:00.000Z' };
  await ui.render(h(Traces, { hash: '#traces' }));
  await settle();
  const { from, to } = sent();
  assert.ok(from && to);
  await pick().click();
  await settle();
  assert.deepEqual(query(paths.at(-1)), { range: '7d', from, to, ...picked });
  const { from: f, to: u, since, until } = sent();
  assert.deepEqual({ from: f, to: u, since, until }, { from, to, ...picked });
  // A link from before has only the bar. Its chart is about all dates, and stays so without the bar.
  await ui.render(h(Traces, { key: 'saved', hash: '#traces?' + new URLSearchParams(picked) }));
  await settle();
  assert.deepEqual([sent().from, sent().to, sent().since], [undefined, undefined, picked.since]);
  assert.match(ui.find('button', n => n.getAttribute('data-filter') === 'range').textContent, /All dates/);
  await pick().click();
  await settle();
  assert.deepEqual(query(paths.at(-1)), { range: 'all' });
  assert.deepEqual([sent().from, sent().to, sent().since], [undefined, undefined, undefined]);
});

test('the export of all request records in the settings has the tests too', async t => {
  const { Exports } = await load('pages/settings/instance.tsx');
  const ui = await mount(t, h(Exports), { api: () => new Response('time_utc\n', { headers: { 'content-type': 'text/csv' } }) });
  await ui.click('Request records');
  await act(async () => {});
  assert.deepEqual(ui.calls.map(c => c.url).filter(url => url.includes('audit')).map(url => url.replace(/^https?:\/\/[^/]+/, '')), ['/admin/api/audit.csv?origin=all']);
});

test('the overview counts and links the tests with any number of providers', async t => {
  const { RequestRoutes } = await load('pages/overview.tsx');
  const sankey = { nodes: [], links: [], rows: [], served: 0, unsent: [] };
  const ui = await mount(t, null, { api: () => Response.json({}) });
  const show = (served, count) => ui.render(h(RequestRoutes, { served, sankey, chart: null, single: () => 'One provider.', tests: { count, from: '2026-12-01', to: '2026-12-24' } }));
  for (const served of [[], [{ name: 'East', calls: 4 }]]) {
    await show(served, 3);
    const link = ui.el.by('data-testid', 'overview-tests');
    assert.equal(link.textContent, 'View 3 administrator tests');
    assert.equal(link.getAttribute('href'), '/traces?from=2026-12-01&to=2026-12-24&origin=test');
    await show(served, 0);
    assert.equal(ui.el.by('data-testid', 'overview-tests'), undefined);
  }
});

test('refreshing the records reads the options of the member filter again, and a search says what it may miss', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const services = [{ id: 'svc_1', name: 'Report job' }];
  let incomplete = true;
  const ui = await mount(t, null, { api: path => {
    if (path === '/admin/api/directory/names') return Response.json({ people: [], service_accounts: [...services] });
    if (!path.startsWith('/admin/api/audit')) return Response.json({ connections: [] });
    return Response.json({ rows: [], matched: 0, search_incomplete: incomplete, summary: { calls: 0, failed: 0, unknown: 0, buckets: [] }, choices: { models: [], accounts: [] } });
  } });
  await ui.render(h(Traces, { hash: '#traces?q=nightly' }));
  await act(async () => {});
  const reads = part => ui.calls.filter(c => c.url.includes(part)).length;
  const alerts = () => ui.el.all(n => n.nodeType === 1 && n.getAttribute('role') === 'alert').map(n => n.textContent).join();
  assert.match(alerts(), /Service account names could not be read/);
  const people = reads('/admin/api/directory/names'), records = reads('/admin/api/audit');
  services.push({ id: 'svc_2', name: 'Nightly' });
  incomplete = false;
  await ui.find('button', n => n.getAttribute('aria-label') === 'Refresh').click();
  await act(async () => {});
  assert.deepEqual([reads('/admin/api/directory/names'), reads('/admin/api/audit')], [people + 1, records + 1]);
  assert.equal(alerts(), '');
});

test('a link to one service account brings it into view and marks it, once', async t => {
  const { Services } = await load('pages/people/access.tsx');
  const account = (id, name) => ({ id, name, owner: 'local:opaque', disabled: false, revision: 1, groups: [], keys: [] });
  const list = [account('svc_1', 'Report job'), account('svc_2', 'Nightly')];
  const ui = await mount(t, null, { api: (path, request) => Response.json(path.endsWith('/disable') ? { ...list[1], disabled: true, revision: 2 } : { service_accounts: list }) });
  const Host = document.body.constructor, seen = [];
  t.mock.method(Host.prototype, 'scrollIntoView', function () { seen.push(this.getAttribute('data-service-account')); });
  await ui.render(h(Services, { people: [person], groups: [], linked: 'svc_2' }));
  const marked = () => ui.el.tags('article').filter(n => n.getAttribute('aria-current')).map(n => n.getAttribute('data-service-account'));
  assert.deepEqual(marked(), ['svc_2']);
  assert.deepEqual(seen, ['svc_2']);
  assert.equal(document.activeElement.getAttribute('data-service-account'), 'svc_2');
  await ui.find('button', n => n.getAttribute('data-testid') === 'sa-toggle-state-svc_2').click();
  assert.ok(ui.el.by('data-dialog', ''), 'disabling asks for confirmation');
  const confirm = ui.find('button', n => n.getAttribute('data-testid') === 'sa-disable-confirm');
  assert.equal(ui.calls.filter(c => c.url.endsWith('/disable')).length, 0);
  await confirm.click();
  assert.equal(ui.calls.filter(c => c.url.endsWith('/disable')).length, 1);
  assert.deepEqual(marked(), ['svc_2']);
  assert.deepEqual(seen, ['svc_2'], 'the list was read again and stays where it is');
  await ui.render(h(Services, { people: [person], groups: [] }));
  assert.deepEqual(marked(), []);
});

test('Escape closes the menu of a filter and puts the focus back on its chip', async t => {
  const { ListFilters } = await load('components/filters.tsx');
  const change = t.mock.fn();
  const ui = await mount(t, null);
  openable(t);
  await ui.render(h(ListFilters, { change, clear() {}, fields: [field('model', '', { options: [{ value: 'a', label: 'a' }] })] }));
  const chip = ui.find('button', n => n.getAttribute('data-filter') === 'model');
  const menu = () => document.body.by('role', 'listbox');
  chip.focus();
  await chip.click();
  assert.equal(chip.getAttribute('aria-expanded'), 'true');
  menu().focus();
  await document.emit('keydown', { key: 'Escape' }); // where the menu listens; events here stop at the body
  await act(async () => { await new Promise(done => setTimeout(done)); });
  assert.ok(!menu(), 'the menu is closed');
  assert.equal(chip.getAttribute('aria-expanded'), 'false');
  assert.ok(document.activeElement === chip, 'the focus is on the chip');
  assert.equal(change.mock.callCount(), 0);
});

test('the sheet closes only onto an address that the gateway accepted, and with a wider window', async t => {
  const { ListFilters } = await load('components/filters.tsx');
  const ui = await mount(t, null);
  openable(t);
  document.getElementById = id => document.body.by('id', id) ?? null;
  const phone = Object.assign(new EventTarget(), { matches: true });
  window.matchMedia = () => phone;
  const change = t.mock.fn(), retry = t.mock.fn();
  const show = (value, more) => ui.render(h(ListFilters, { change, clear() {}, action: 'Show 3', plain: 'Show', fields: [
    field('model', ''), field('ip', value, { kind: 'text', placeholder: '', ...more })] }));
  await show('');
  const sheet = () => document.body.by('data-slot', 'sheet-content');
  const get = match => { const found = sheet().all(match)[0]; assert.ok(found); return found; };
  const button = () => get(n => n.getAttribute('data-filter-show') !== null);
  const input = () => get(n => n.getAttribute('data-filter-input') === 'ip');
  const openSheet = () => ui.find('button', n => n.getAttribute('data-filter-sheet') !== null).click();
  await openSheet();
  for (const label of sheet().tags('label')) assert.ok(sheet().by('id', label.getAttribute('for')), label.textContent);
  assert.equal(button().textContent, 'Show 3');
  await input().input('999.1.1.1');
  assert.equal(button().textContent, 'Show', 'the count is about another address');
  await input().emit('focusout');
  assert.deepEqual(change.mock.calls.at(-1).arguments, ['ip', '999.1.1.1']);
  await show('999.1.1.1', { checking: true });
  await button().click();
  assert.equal(button().textContent, 'Checking…');
  await show('999.1.1.1', { error: 'not an IP address' });
  assert.match(sheet().textContent, /not an IP address/);
  await button().click();
  assert.ok(sheet(), 'it stays for a refusal that is already there');
  assert.ok(document.activeElement === input(), 'the field with the reason comes into view');
  await show('999.1.1.1', { retry });
  await button().click();
  assert.equal(retry.mock.callCount(), 1);
  assert.match(sheet().textContent, /could not be checked/);
  await show('203.0.113.7', { checking: true });
  await button().click();
  assert.ok(sheet());
  await show('203.0.113.7');
  assert.ok(!sheet(), 'an accepted address closes it');

  await ui.render(h(ListFilters, { change, clear() {}, action: 'Show 3', plain: 'Show', fields: [
    field('model', '', { none: 'All except tests' }), field('user', '')] }));
  await openSheet();
  assert.ok(sheet());
  assert.deepEqual(sheet().tags('option').map(n => n.textContent), ['All except tests', 'All'], 'no value reads as what it means');
  phone.matches = false;
  await act(async () => { phone.dispatchEvent(new Event('change')); });
  assert.ok(!sheet(), 'a wider window closes it');
});

test('the focus stays in the bar when a filter goes away with its value, and nothing takes it later', async t => {
  const { useState } = require('../web/node_modules/react');
  const { ListFilters } = await load('components/filters.tsx');
  const ui = await mount(t, null);
  openable(t);
  const phone = Object.assign(new EventTarget(), { matches: false });
  window.matchMedia = () => phone;
  // `task` comes only with a link; the others are always there.
  let set;
  const List = ({ always = [] }) => {
    const [values, change] = useState({ task: 'a1' });
    set = next => act(async () => { change(next); });
    return h(ListFilters, { period: h('button', { 'data-period': '' }, 'This week'),
      fields: [...always, ...values.task ? ['task'] : []].map(id => field(id, values[id] ?? '', { options: [{ value: 'a1', label: 'a1' }] })),
      change: (id, value) => change(old => ({ ...old, [id]: value })), clear: () => change({}) });
  };
  const button = (name, value = '') => ui.find('button', n => n.getAttribute(name) === value);
  const focused = () => document.activeElement;

  await ui.render(h(List, { key: 1, always: ['team', 'tests'] }));
  await button('data-remove', 'task').click();
  assert.ok(focused() === button('data-filter', 'team'), 'the first of the others has it');
  await set({ tests: 'a1' });
  await button('data-remove', 'tests').click();
  assert.ok(focused() === button('data-filter', 'tests'), 'a filter that stays keeps it');
  document.activeElement = document.body;
  await set({ task: 'a1' }); // another link; the last chips are drawn anew
  assert.ok(focused() === document.body, 'a later change takes no focus');

  await ui.render(h(List, { key: 2 }));
  await button('data-remove', 'task').click();
  assert.ok(focused() === button('data-period'), 'without a filter it goes to the rest of the bar');

  // On a phone the button that opens the filters has it, and goes away with the last filter.
  phone.matches = true;
  await ui.render(h(List, { key: 3 }));
  button('data-filter-sheet', 'true').getClientRects = () => [{}];
  await button('data-remove', 'task').click();
  assert.ok(focused() === button('data-period'));
  await ui.render(h(List, { key: 4 }));
  await button('data-filter-sheet', 'true').click();
  const sheet = () => document.body.by('data-slot', 'sheet-content');
  const opened = sheet(), choice = opened.by('data-filter-input', 'task');
  opened.dispatchEvent = e => { for (const fn of opened.listeners.get(e.type + 'false') ?? []) fn(e); }; // Radix says so when it closed
  choice.focus();
  choice.value = '';
  await choice.emit('change');
  await act(async () => { await new Promise(done => setTimeout(done)); });
  assert.ok(!sheet(), 'nothing is left to choose there');
  assert.ok(focused() === button('data-period'));
});

test('a refused address is explained once: beside its field while that is open, else in place of the list', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const ui = await mount(t, null, { api: path => path.startsWith('/admin/api/audit') ? Response.json({ error: { param: 'ip' } }, { status: 400 })
    : Response.json(path === '/admin/api/directory/names' ? { people: [] } : { connections: [] }) });
  openable(t);
  await ui.render(h(Traces, { hash: '#traces?ip=999.1.1.1' }));
  const alerts = () => document.body.all(n => n.getAttribute('role') === 'alert' && /not an IP/.test(n.textContent));
  const chip = ui.find('button', n => n.getAttribute('data-filter') === 'ip');
  assert.equal(alerts().length, 1);
  assert.equal(alerts()[0].closest('form'), null);
  await chip.click();
  assert.equal(alerts().length, 1);
  assert.ok(alerts()[0].closest('form'), 'beside the field');
  assert.doesNotMatch(chip.parentNode.getAttribute('class'), /border-primary/);
  await document.emit('keydown', { key: 'Escape' });
  assert.equal(alerts().length, 1);
  assert.equal(alerts()[0].closest('form'), null);
});

test('the header of a record has room for its title after the link was copied', async t => {
  const { TraceSheet } = await load('pages/traces/detail.tsx');
  const ui = await mount(t, null, { api: () => Response.json({ rows: [], matched: 0 }) });
  openable(t);
  const rows = [row, { ...row, request_id: 'b' }];
  const show = id => ui.render(h(TraceSheet, { id, rows, names: new Map(), select() {}, restore() {} }));
  await show('b');
  const header = () => document.body.by('data-slot', 'sheet-header');
  const said = () => header().parentNode.children.find(n => n.getAttribute('role') === 'status');
  const words = header().textContent;
  const copy = () => header().tags('button').find(n => n.getAttribute('aria-label') === 'Copy link').click();
  await copy();
  assert.equal(header().textContent, words);
  assert.deepEqual([said().textContent, said().getAttribute('class')], ['Link copied', 'sr-only']);
  assert.match(ui.copies.at(-1), /\/traces\?id=b$/);
  navigator.clipboard.writeText = async () => { throw new Error('refused'); };
  await copy();
  assert.equal(header().textContent, words);
  assert.match(said().textContent, /address bar/);
  assert.notEqual(said().getAttribute('class'), 'sr-only');
  await show(row.request_id);
  assert.equal(said().textContent, '', 'it was about the other record');

  let finish;
  navigator.clipboard.writeText = () => new Promise(done => { finish = done; });
  await copy();
  await show('b');
  await act(async () => finish());
  assert.equal(said().textContent, '', 'a copy that ends late was about the other record');
});

test('the back button returns to the filters before, and not to the ones that were changed there', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const ui = await mount(t, null, { api: path => path === '/admin/api/directory/names' ? Response.json({ people: [person] })
    : path.startsWith('/admin/api/audit') ? new Promise(() => {}) : Response.json({ connections: [] }) });
  const status = () => ui.find('button', n => n.getAttribute('data-filter') === 'status').getAttribute('data-value');
  const at = query => ui.render(h(Traces, { hash: '#traces' + query }));
  await at('?status=error');
  await ui.find('button', n => n.getAttribute('data-remove') === 'status').click();
  assert.equal(status(), '');
  await at('');
  await at('?status=error');
  assert.equal(status(), 'error');
});

test('choosing why a cost is unknown narrows the list and keeps the reasons on screen', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const reasons = [
    { reason: 'unpriced', requests: 1204, held: 0, items: [{ model: 'chat', can_set_price: true, requests: 1200 }, { model: 'mcp:docs', requests: 2 },
      { model: 'mcp:files', requests: 1 }, { model: 'mcp:tickets', requests: 1 }] },
    { reason: 'ended', requests: 2, held: 1, items: [{ model: 'chat', account: 'First', requests: 2 }] },
  ];
  let answer = true;
  const ui = await mount(t, null, { api: path => {
    if (path === '/admin/api/directory/names') return Response.json({ people: [person] });
    if (!path.startsWith('/admin/api/audit')) return Response.json({ connections: [] });
    if (!answer) return new Promise(() => {});
    return Response.json({ rows: [], matched: 0, summary: { calls: 0, failed: 0, unknown: 0, buckets: [] },
      choices: { models: [], accounts: [] }, cost_reasons: path.includes('cost=') ? reasons : [] });
  } });
  await ui.render(h(Traces, { hash: '#traces?cost=unknown&from=2026-12-01&to=2026-12-05' }));
  assert.ok(ui.calls.some(c => c.url.includes('cost=unknown') && c.url.includes('from=2026-12-01') && !c.url.includes('capability')));
  const chip = () => ui.find('button', n => n.getAttribute('data-filter') === 'cost').getAttribute('data-value');
  const reason = name => ui.find('li', n => n.getAttribute('data-reason') === name);
  assert.equal(chip(), 'unknown');
  assert.match(reason('unpriced').textContent, /Unpriced1,204Set a price for chat \(1,200\)mcp:docs \(2\)mcp:files \(1\)and 1 moreA new price counts for new requests only/);
  assert.equal(reason('unpriced').tags('a').length, 1);
  assert.equal(reason('unpriced').tags('a')[0].getAttribute('href'), '/models?model=chat');
  await reason('unpriced').tags('button')[1].click();
  assert.match(reason('unpriced').textContent, /mcp:files \(1\)mcp:tickets \(1\)Show fewer/);
  assert.equal(reason('unpriced').tags('button')[1].getAttribute('aria-expanded'), 'true');
  assert.equal(chip(), 'unknown', 'showing more is no choice');
  assert.match(reason('ended').textContent, /1 still holds money/);
  answer = false;
  await reason('ended').tags('button')[0].click();
  assert.equal(chip(), 'ended');
  assert.equal(reason('ended').tags('button')[0].getAttribute('aria-pressed'), 'true');
  assert.equal(reason('unpriced').tags('button')[0].getAttribute('aria-pressed'), 'false');
  await ui.find('button', n => n.textContent === 'Show all 1,206').click();
  assert.equal(chip(), 'unknown');
  await reason('ended').tags('button')[0].click();
  await reason('ended').tags('button')[0].click();
  assert.equal(chip(), 'unknown', 'the chosen reason is a switch');
  await ui.find('button', n => n.getAttribute('data-remove') === 'cost').click();
  assert.equal(ui.el.tags('li').filter(n => n.getAttribute('data-reason')).length, 0);
});

test('the address filter sends what was typed and shows the refusal of the gateway beside the field', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const { FilterMenu } = await load('components/filters.tsx');
  const change = t.mock.fn(), close = t.mock.fn();
  let param = 'ip';
  const show = (value, more) => h(FilterMenu, { change, close, field: field('ip', value, { kind: 'text', placeholder: '', ...more }) });
  const ui = await mount(t, show(''), {
    api: path => path.startsWith('/admin/api/audit') ? Response.json({ error: { param, message: 'private detail' } }, { status: 400 })
      : Response.json(path === '/admin/api/directory/names' ? { people: [] } : { connections: [] }),
  });
  const send = async text => { await ui.find('input').input(text); await ui.find('form').emit('submit'); };
  // The page has no opinion on what an address is.
  for (const text of ['fe80::1%eth0', ' ::1 ', '999.1.1.1']) await send(text);
  assert.deepEqual(change.mock.calls.map(c => c.arguments[0]), ['fe80::1%eth0', '::1', '999.1.1.1']);
  assert.equal(ui.el.tags('p').length, 0);

  await ui.render(show('999.1.1.1', { checking: true }));
  await ui.render(show('999.1.1.1', { error: 'not an IP address' }));
  assert.equal(close.mock.callCount(), 0, 'the menu stays open for the answer');
  assert.match(ui.find('p').textContent, /not an IP address/);
  const input = ui.find('input');
  assert.equal(input.getAttribute('aria-invalid'), 'true');
  assert.equal(input.getAttribute('aria-describedby'), ui.find('p').getAttribute('id'));
  await input.input('10.0.0.1');
  assert.equal(ui.el.tags('p').length, 0, 'the answer was about another text');
  await ui.find('form').emit('submit');
  await ui.render(show('10.0.0.1', { checking: true }));
  assert.equal(close.mock.callCount(), 0);
  await ui.render(show('10.0.0.1'));
  assert.equal(close.mock.callCount(), 1, 'an accepted address closes the menu');

  // Another failure is no acceptance. Applying the same address asks again.
  const retry = t.mock.fn();
  await send('10.0.0.2');
  await ui.render(show('10.0.0.2', { checking: true }));
  await ui.render(show('10.0.0.2', { retry }));
  assert.equal(close.mock.callCount(), 1);
  assert.match(ui.find('p').textContent, /could not be checked/);
  await ui.find('form').emit('submit');
  assert.equal(retry.mock.callCount(), 1);
  await ui.render(show('10.0.0.2', { checking: true }));
  await ui.render(show('10.0.0.2'));
  assert.equal(close.mock.callCount(), 2);

  // The list says the same, instead of a general error, only for this field.
  for (const [name, text] of [['ip', /not an IP address/], [null, /Try again/]]) {
    param = name;
    await ui.render(h('div'));
    await ui.render(h(Traces, { key: String(param), hash: '#traces?ip=999.1.1.1' }));
    assert.match(ui.el.textContent, text);
    assert.equal(/not an IP address/.test(ui.el.textContent), param === 'ip');
    assert.doesNotMatch(ui.el.textContent, /private detail/);
  }
});

test('every key of a member shows its last client and address', async t => {
  const { Keys } = await load('pages/people/access.tsx');
  const keys = [{ id: 'k1', name: 'laptop', prefix: 'tla_a…', last_client: 'claude-code', last_used_ip: '203.0.113.7', last_used_ip_location: { country: 'US', operator: 'Example Net' }, last_used_at: '2026-12-05T08:00:00Z' },
    { id: 'k2', name: 'script', prefix: 'tla_b', last_client: 'other', last_used_ip: '2001:db8::9', last_used_ip_location: {} }, { id: 'k3', name: 'old', prefix: 'tla_c' }];
  const ui = await mount(t, h(Keys, { keys, path: '/admin/api/people/m/keys', reload() {} }), { api: () => failure(500, 'req-other') });
  assert.deepEqual(ui.el.tags('span').filter(n => /font-mono/.test(n.getAttribute('class') ?? '')).map(n => n.textContent), ['203.0.113.7', '2001:db8::9']);
  assert.match(ui.el.textContent, /laptop.*Claude Code · 203\.0\.113\.7 · .*2026.*United States · Example Net \(approximate\).*script.*Other client · 2001:db8::9No location data.*old/);
  // The shared time: a tap or focus shows both zones.
  assert.ok(ui.find('button', n => n.tags('time').length === 1));
  assert.equal(ui.el.tags('code')[0].textContent, 'tla_a…');
  await ui.el.button('Revoke').click();
  assert.match(ui.el.textContent, /Revoke laptop · tla_a…[?]/);
});

test('account links distinguish unauthenticated, forbidden and stale writes and clear single-use values', async t => {
  const { AccountLink } = await load('pages/people/actions.tsx');
  const link = { url: 'https://portal.invalid/invite/accept#temporary', expires_at: '2030-01-01T00:00:00Z' };
  const replies = [401, 403, 409].map(status => failure(status, 'req-' + status));
  replies.push(Response.json(link), Response.json(link));
  const close = t.mock.fn();
  const ui = await mount(t, h(AccountLink, { groups: [group, { ...group, admin: true, name: 'hidden' }], close }), {
    api: () => replies.shift(),
  });
  const submit = async () => {
    const form = ui.find('form');
    form.tags('input')[0].value = person.email;
    form.tags('select')[0].value = group.name;
    await form.emit('submit');
  };
  for (const hint of [/session expired.*req-401/, /don't have access.*req-403/, /item changed.*req-409/]) {
    await submit();
    assert.match(ui.el.textContent, hint);
    assert.doesNotMatch(ui.el.textContent, /private detail|temporary|hidden/i);
  }
  await submit();
  assert.equal(ui.find('code').textContent, link.url);
  await ui.click('Close');
  assert.equal(close.mock.callCount(), 1);
  assert.doesNotMatch(ui.el.textContent, /temporary/);
  await submit();
  assert.equal(ui.find('code').textContent, link.url);
  await act(async () => { ui.win.dispatchEvent(new Event('pagehide')); });
  assert.doesNotMatch(ui.el.textContent, /temporary/);
  assert.equal(ui.calls.length, 5);
  for (const request of ui.calls) {
    assert.equal(request.method, 'POST');
    assert.ok(request.url.endsWith('/admin/api/invites'));
    assert.deepEqual(JSON.parse(request.body), { email: person.email, group: group.name });
  }
  assert.doesNotMatch(JSON.stringify(ui.writes), /temporary/);
});

test('member refresh keeps a single invite action and reports a limit the gateway did not give', async t => {
  const { default: People } = await load('pages/people.tsx');
  const members = key => h(People, { key, hash: '#people' });
  const answers = {
    '/admin/api/people': { people: [person] }, '/portal/api/me': { principal: { user: 'operator', admin: true } },
    '/admin/api/entitlements': { groups: [group], grants: [] }, '/auth/info': { password: true },
    '/admin/api/limits/groups/product_team': { revision: 1, limits: [], paused: false },
  };
  const ui = await mount(t, members('before'), {
    api: path => Response.json(answers[path]),
  });
  await ui.render(members('after'));
  assert.equal(ui.el.tags('button').filter(n => n.textContent === 'Invite').length, 1);
  assert.equal(ui.el.button('Invite').getAttribute('aria-haspopup'), 'dialog');
  assert.match(ui.el.textContent, /Member <mail>.*member@example.test.*Limit could not be read.*Never used/);
  assert.doesNotMatch(ui.find('table').textContent, /No limit/);
  assert.match(ui.find('p', n => n.textContent === person.email).getAttribute('class'), /truncate/);
  await ui.render(h(People, { hash: '#people?groups' }));
  assert.ok(ui.el.textContent.includes(attack));
  assert.equal(ui.el.tags('img').length, 0);
});

test('the list counts members without a limit and names what limits the others', async t => {
  const { default: People } = await load('pages/people.tsx');
  const limit = { layer: 'group', group: 'product_team', label: 'Product', period: 'daily', currency: 'USD', limit: 10_000_000,
    spent: 6_000_000, held: 2_500_000, used_percent: 85, state: 'near', unpriced_requests: 0 };
  const listed = { ...person, limits: [limit], limit_state: 'near', group_sources: { product_team: ['sign_in'] } };
  const free = { ...person, user: 'free', name: 'Free', groups: [], limits: [], limit_state: 'none' };
  const answers = {
    '/admin/api/people': { people: [free, listed], everyone_limit_set: false },
    '/portal/api/me': { principal: { user: 'operator', admin: true } }, '/auth/info': {},
    '/admin/api/entitlements': { groups: [group], grants: [] }, '/admin/api/budget-pools': { pools: [] },
  };
  const ui = await mount(t, h(People, { hash: '#people' }), { api: path => Response.json(answers[path]) });
  assert.match(ui.el.textContent, /1 member has no limit.*Set default limit/);
  assert.match(ui.find('table').textContent, /Member <mail>.*\$8\.50 \/ \$10\.00.*85% Near limit.*Today · Limit per member · Product Team.*Free.*No limit/);
});

test('held money is one line while requests run and explains itself when a cost is unconfirmed', async t => {
  const { Holds } = await load('pages/people/actions.tsx');
  const held = (id, state, amount) => ({ request_id: id, state, amount, currency: 'USD', model: 'm-a',
    started_at: '2026-12-22T04:00:00Z', held_until: '2026-12-23T04:00:00Z' });
  let holds = Array.from({ length: 20 }, (_, i) => held('run-' + i, 'running', 61_500));
  const path = '/admin/api/limits/members/erin/holds', released = t.mock.fn();
  const ui = await mount(t, h(Holds, { key: 1, path, onReleased: released }), {
    api: (url, { method }) => {
      if (method !== 'DELETE') return Response.json({ holds });
      const [gone] = holds;
      holds = [];
      return Response.json({ released: gone });
    },
  });
  const show = key => ui.render(h(Holds, { key, path, onReleased: released }));
  assert.equal(ui.el.textContent, '$1.23 held for requests in progress; settled at actual cost when they finish');
  assert.equal(ui.el.tags('button').length, 0);

  holds = [held('a/1', 'unconfirmed', 520_000), held('b', 'unconfirmed', 280_000)];
  await show(2);
  assert.equal(ui.el.tags("h3")[0].textContent, '2 requests with unconfirmed cost are holding $0.80');
  assert.deepEqual(ui.el.tags('a').map(n => n.getAttribute('href')), ['/traces?id=a%2F1', '/traces?id=b']);

  holds = [held('a/1', 'unconfirmed', 1_500)];
  await show(3);
  assert.equal(ui.el.tags('details').length, 0);
  assert.match(ui.el.textContent, /1 request with unconfirmed cost.*m-a.*Holding < \$0\.01, released automatically/);
  await ui.click('Release');
  assert.match(ui.el.textContent, /no longer count against the limit.*does not cancel the provider/);
  assert.equal(ui.calls.filter(c => c.method === 'DELETE').length, 0);
  await ui.click('Release');
  assert.ok(ui.calls.at(-2).url.endsWith(path + '/a%2F1'));
  assert.equal(released.mock.callCount(), 1);
  assert.equal(ui.el.textContent, '');
});

test('pausing is its own write, keeps the limits on screen and needs a review after an old pause', async t => {
  const { Limits } = await load('pages/people/actions.tsx');
  const path = '/admin/api/limits/groups/product_team';
  const kept = [{ period: 'monthly', currency: 'USD', amount: 50_000_000 }];
  let doc = { revision: 4, limits: kept, paused: false };
  const ui = await mount(t, h(Limits, { key: 1, path, group }), {
    api: (url, { method, body }) => {
      if (method !== 'PUT') return Response.json(doc);
      const { revision, ...change } = JSON.parse(body);
      assert.equal(revision, doc.revision);
      doc = { ...doc, ...change, revision: revision + 1 };
      return Response.json(doc);
    },
  });
  ui.win.dispatchEvent ??= () => true;
  const resume = () => ui.find('button', n => n.textContent === 'Resume spending');
  const writes = () => ui.calls.filter(c => c.method === 'PUT').map(c => [c.url.split(path)[1], JSON.parse(c.body)]);
  const show = key => ui.render(h(Limits, { key, path, group }));
  assert.doesNotMatch(ui.el.textContent, /refused|Resume spending/);

  await ui.click('Pause spending');
  assert.match(ui.el.textContent, /The limits are kept/);
  assert.deepEqual(writes(), []);
  await ui.click('Pause spending');
  assert.deepEqual(writes(), [['/pause', { revision: 4, paused: true }]]);
  assert.match(ui.el.textContent, /New model requests are refused\. The limits below apply/);
  await ui.click('Resume spending');
  assert.deepEqual(writes().at(-1), ['/pause', { revision: 5, paused: false }]);
  assert.deepEqual(doc.limits, kept);

  doc = { revision: 1, limits: null, paused: true };
  await show(2);
  assert.match(ui.el.textContent, /without keeping the limits/);
  assert.equal(resume().disabled, true);
  // Nobody can spend before it resumes, so there is nobody to warn about.
  await ui.el.tags('form')[0].emit('submit');
  assert.deepEqual(writes().at(-1), ['', { revision: 1, limits: [] }]);
  assert.equal(doc.paused, true);
  assert.equal(resume().disabled, false);
});

test('the spending chart reports malformed data', async t => {
  const { SpendChart } = await load('pages/overview/spend-chart.tsx');
  const broken = h(SpendChart, { days: [null], bucket: 'day' });
  const ui = await mount(t, broken);
  assert.match(ui.el.by('role', 'alert').textContent, /Could not display the spending chart/);
});

function visibility(doc) {
  const target = new EventTarget();
  doc.addEventListener = target.addEventListener.bind(target);
  doc.removeEventListener = target.removeEventListener.bind(target);
  return hidden => act(async () => {
    doc.hidden = hidden;
    target.dispatchEvent(new Event('visibilitychange'));
  });
}

test('live strip refreshes on demand, skips hidden reads and stops on denial or navigation', async t => {
  const { LiveStrip } = await load('pages/status/live-strip.tsx');
  const data = { from: '2026-12-05T08:00:00Z', to: '2026-12-05T09:00:00Z', bucket_seconds: 60,
    overall: Array.from({ length: 60 }, () => ({ requests: 0, errors: 0, failovers: 0 })),
    requests: Array.from({ length: 60 }, () => ({ requests: 0, errors: 0, failovers: 0 })) };
  data.requests[59] = { requests: 100, errors: 6, failovers: 2 };
  let status = 200;
  const ui = await mount(t, null, { api: () => Response.json(data, { status }) });
  const hide = visibility(ui.doc);
  const timers = new Set();
  const { setTimeout, clearTimeout } = globalThis;
  t.mock.method(globalThis, 'setTimeout', (fn, ms, ...args) => {
    if (ms !== 30000) return setTimeout(fn, ms, ...args);
    timers.add(fn);
    return fn;
  });
  t.mock.method(globalThis, 'clearTimeout', id => { if (!timers.delete(id)) clearTimeout(id); });
  const tick = () => act(async () => {
    assert.equal(timers.size, 1);
    const [load] = timers;
    timers.delete(load);
    await load();
  });
  // The refresh button of the page counts up.
  let turn = 0;
  const refresh = () => ui.render(h(LiveStrip, { refresh: ++turn }));
  await refresh();
  assert.equal(ui.calls.length, 1);
  assert.equal(ui.find('tbody').tags('tr').length, 60);
  assert.match(ui.el.textContent, /100.*6%.*2/);
  // The figures open the requests of the same hour, by the rule that counted them,
  // with the tests that they count.
  const hour = 'from=2026-12-05T08%3A00%3A00Z&to=2026-12-05T09%3A00%3A00Z&origin=all';
  assert.deepEqual(ui.el.tags('a').map(n => n.getAttribute('href')), ['/traces?' + hour, '/traces?status=failure&' + hour]);
  // A figure that is zero or not known has no list to open.
  const { requests } = data, idle = { requests: 0, errors: 0, failovers: 0 };
  for (const [last, links] of [[{ ...idle, requests: 3 }, ['/traces?' + hour]], [idle, []], [{ ...idle, requests: -1 }, []]]) {
    data.requests = [...requests.slice(0, 59), last];
    await refresh();
    assert.deepEqual(ui.el.tags('a').map(n => n.getAttribute('href')), links);
  }
  data.requests = requests;
  ui.calls.splice(1);
  await refresh();
  assert.equal(ui.calls.length, 2);
  await tick();
  assert.equal(ui.calls.length, 3);
  await hide(true);
  assert.equal(timers.size, 0);
  assert.equal(ui.calls.length, 3);
  await hide(false);
  assert.equal(ui.calls.length, 4);
  await ui.render(null);
  assert.equal(timers.size, 0);
  for (status of [403, 404]) {
    await ui.render(h(LiveStrip, { key: status }));
    assert.equal(timers.size, 0);
    assert.doesNotMatch(ui.el.textContent, /Refresh|100/);
    if (status === 403) assert.equal(ui.el.textContent, '');
    else assert.match(ui.el.textContent, /Live data is not available/);
    const denied = ui.calls.length;
    await hide(false);
    assert.equal(ui.calls.length, denied);
  }
  assert.ok(ui.calls.every(c => c.url.endsWith('/admin/api/stats/upstreams?window=1h&bucket=1m')));
});

test('settings distinguish empty and missing method lists without inferring methods from flags', async t => {
  const { default: Settings } = await load('pages/settings.tsx');
  for (const lang of ['en', 'zh-CN']) await t.test(lang, async t => {
    const data = {
      '/admin/api/entitlements': { groups: [] }, '/portal/api/me': { public_url: 'https://portal.invalid/' },
      '/admin/api/settings/member-visibility': { show_providers: true, revision: 1 },
      '/admin/api/settings/currency': { settings: { display_currency: 'USD', exchange_rates: {} }, revision: 1 },
      '/admin/api/proxies': { echo_configured: false, proxies: [{
        id: 'custom', name: 'Test proxy', address: 'example.test:8080', scheme: 'https',
        read_only: false, has_auth: false, configured: false, revision: 1, connections: [],
      }] },
    };
    const ui = await mount(t, null, {
      prefs: { 'tollarch-lang': lang }, api: path => Response.json(data[path]),
    });
    const expected = lang === 'en' ? ['Password · Gateway key', 'None', 'Unknown'] : ['密码 · 网关密钥', '无', '未知'];
    for (const [index, methods] of [['password', 'gateway_key'], [], undefined].entries()) {
      data['/auth/info'] = { methods, oidc: true, session_keys: true };
      await ui.render(h(Settings, { key: index }));
      // The value comes first; the note under it names the install setting that controls it.
      const dds = ui.el.tags('dd');
      const urlDD = dds.find(el => /TOLLARCH_PUBLIC_URL/.test(el.textContent));
      const methodsDD = dds.find(el => /TOLLARCH_OIDC_ISSUER/.test(el.textContent));
      assert.ok(urlDD && methodsDD);
      assert.equal(methodsDD.firstChild.textContent, expected[index]);
      assert.match(methodsDD.textContent, /TOLLARCH_OIDC_ISSUER.*oidc\.issuer/);
      assert.match(urlDD.textContent, /TOLLARCH_PUBLIC_URL.*publicURL/);
      assert.doesNotMatch(ui.el.textContent, /Single sign-on|单点登录|网关托管/);
    }
    ui.win.location.search = '?tab=proxies';
    await ui.render(h(Settings, { key: 'proxies' }));
    assert.match(ui.el.textContent, lang === 'en' ? /Test proxy.*Unavailable/ : /Test proxy.*不可用/);
  });
});

test('invite groups show a readable name without persisting the single-use link', async t => {
  const { default: Invite } = await load('pages/invite.tsx');
  const groups = ['product_team', 'tollarch-local-admin'];
  const ui = await mount(t, null, { api: () => Response.json({ email: person.email, group: groups.shift() }) });
  ui.win.location.pathname = '/invite/accept';
  let status;
  ui.win.setTimeout = fn => { status = fn; return 1; };
  const open = async key => {
    const token = { current: 'one-time-token' };
    await ui.render(h(Invite, { key, token }));
    await act(status);
    assert.doesNotMatch(ui.el.textContent, /product_team|tollarch-local-admin|one-time-token/);
    return token;
  };
  await open(1);
  assert.match(ui.el.textContent, /Group · Product Team/);
  await ui.click('中文');
  const link = await open(2);
  assert.match(ui.el.textContent, /成员组 · 管理员/);
  const password = ui.find('input', field => field.type === 'password');
  password.value = 'secret-for-setup';
  await act(async () => { ui.win.dispatchEvent(new Event('pagehide')); });
  assert.equal(link.current, '');
  assert.equal(password.value, '');
  assert.doesNotMatch(JSON.stringify([ui.writes, ui.win.location.href]), /one-time-token/);
  assert.equal(ui.calls.length, 2);
  for (const call of ui.calls) {
    assert.ok(call.url.endsWith('/auth/account-link/status'));
    assert.equal(call.method, 'POST');
    assert.deepEqual(JSON.parse(call.body), { token: 'one-time-token', kind: 'invite' });
  }
});

test('current alerts name the provider, then who is affected, count a cooldown down and stop while the page is hidden', async t => {
  const { Alerts } = await load('pages/status.tsx');
  const alert = { connection: 'research', name: 'Research account', model: 'm', state: 'cooldown', reason: 'rate_limited', remaining_seconds: 42, direct_fails: true, fixed_names: [], backups: [], members_affected: true };
  const alerts = [alert, { ...alert, connection: '', name: 'Backup account', state: 'disabled', reason: undefined, remaining_seconds: 0, direct_fails: false, backups: [{ connection: 'peer', name: 'Peer' }], members_affected: false }];
  for (const lang of ['en', 'zh-CN']) await t.test(lang, async t => {
    const ui = await mount(t, null, { prefs: { 'tollarch-lang': lang } });
    const hide = visibility(ui.doc);
    let now = Date.parse('2026-12-05T09:02:44Z');
    t.mock.method(Date, 'now', () => now);
    const timers = new Set();
    t.mock.method(globalThis, 'setInterval', (fn, ms) => {
      assert.equal(ms, 1000);
      timers.add(fn);
      return fn;
    });
    t.mock.method(globalThis, 'clearInterval', fn => timers.delete(fn));
    await ui.render(h(Alerts, { alerts }));
    const [cooling, off] = ui.el.tags('li');
    assert.match(cooling.textContent, lang === 'en' ? /^Research account.*Cooldown.*0:42 left.*Requests to m fail/ : /^Research account.*冷却中.*剩余 0:42.*调用 m 会失败/);
    assert.match(off.textContent, lang === 'en' ? /^Backup account.*Disabled.*Member requests for m can go to Peer\. Service accounts need approval to use subscriptions\./ : /^Backup account.*已停用.*m 的成员请求可由 Peer 接替。服务账号使用订阅需获批准。/);
    assert.equal(off.by('data-remaining', '0'), undefined);
    // One main action each: the provider, by its ID or else by its name.
    assert.deepEqual([cooling, off].map(row => row.tags('a').at(-1).getAttribute('href')), ['/vendors?connection=research', '/vendors?q=Backup+account']);
    assert.equal(timers.size, 1);
    now += 3000;
    await act(async () => { for (const tick of timers) tick(); });
    assert.match(cooling.textContent, /0:39/);
    await hide(true);
    assert.equal(timers.size, 0);
    await hide(false);
    assert.equal(timers.size, 1);
    await ui.render(null);
    assert.equal(timers.size, 0);
  });
});

test('invalid daily data shows an inline chart error while pending days retain their requests', async () => {
  const { SpendChart } = await load('pages/overview/spend-chart.tsx');
  const day = { day: '2026-12-08', calls: 2, errors: 1, cost: { USD: .005 }, pending_cost_rows: 1,
    by_capability: { 'model:managed/chat': .002, 'model:legacy': .003 } };
  const render = (days, lang) => markup(SpendChart, { days, bucket: 'day' }, lang);
  const invalid = [null, {}, [null], [day, {}], [{ ...day, day: '2026-02-30' }], [{ ...day, cost: { USD: '0' } }],
    [{ ...day, errors: 3 }], [{ ...day, pending_cost_rows: 3 }], [{ ...day, by_capability: { 'model:a': NaN } }]];
  for (const days of invalid) {
    assert.match(render(days, 'en'), /role="alert".*Could not display the spending chart\./);
    assert.match(render(days, 'zh-CN'), /role="alert".*无法显示花费趋势图。/);
    assert.doesNotMatch(render(days, 'en'), /<table|\$0\.00|No requests/);
  }
  const pending = render([{ ...day, cost: {}, by_capability: {} }], 'en');
  assert.match(pending, /<td>No confirmed amount<\/td><td>2<\/td><td>1<\/td>/);
  assert.doesNotMatch(pending, /role="alert"|No requests|\$0\.00/);
  assert.match(render([day], 'en'), /&lt; \$0\.01<\/td><td>2<\/td><td>1<\/td>/);
  assert.match(render([], 'en'), /No requests in this range/);
});

test('chart hover retains model segments, fractional dollars and pending requests', async t => {
  const { SpendChart } = await load('pages/overview/spend-chart.tsx');
  const day = { day: '2026-12-08', calls: 2, errors: 1, cost: { USD: .005 }, pending_cost_rows: 1,
    by_capability: { 'model:managed/chat': .002, 'model:legacy': .003 } };
  const descriptor = Object.getOwnPropertyDescriptor(globalThis, 'ResizeObserver');
  globalThis.ResizeObserver = class {
    observe(node) { node.clientWidth = 640; }
    disconnect() {}
  };
  t.after(() => {
    if (descriptor) Object.defineProperty(globalThis, 'ResizeObserver', descriptor);
    else delete globalThis.ResizeObserver;
  });
  const ui = await mount(t, h(SpendChart, { days: [day], bucket: 'day' }));
  const bucket = ui.find('g', node => node.tags('title').length > 0);
  assert.equal(bucket.tags('rect').filter(node => node.getAttribute('fill')?.startsWith('var(--chart-')).length, 2);
  await bucket.emit('mouseover');
  assert.match(ui.el.textContent, /< \$0\.01 · 2 requests · 1 failed.*legacy< \$0\.01.*chat< \$0\.01.*1 requests? with unknown cost/);
  assert.doesNotMatch(ui.el.textContent, /managed\/chat/);
});

test('billing by group reconciles totals per currency, drills into a group, filters by task, and downloads the exact matching CSV', async t => {
  const { default: Traces } = await load('pages/traces.tsx');
  const fullRun = 'a1b2c3d4e5f60718293a4b5c6d7e8f90a1b2c3d4e5f60718293a4b5c6d7e8f90';
  const baseReport = {
    totals: { settled_micros: { USD: 90_000_000 }, requests: { settled: 2, zero: 1, not_billed: 1, unpriced: 1, running: 1 } },
    by_group: {
      eng: { settled_micros: { USD: 84_200_000 }, requests: { settled: 1 } },
      design: { settled_micros: { USD: 4_800_000 }, requests: { settled: 1, zero: 1 } },
      '': { settled_micros: { USD: 1_000_000 }, requests: { not_billed: 1, unpriced: 1, running: 1 } },
    },
    requests: [
      {
        request_id: 'req-1', billing_group_id: 'eng', run_id: fullRun, user_id: 'svc_1', principal_kind: 'service',
        state: 'settled', started_at: '2026-12-10T10:00:00Z', cost_micros: 84_200_000, currency: 'USD',
        native_cost_micros: 673_600_000, native_currency: 'CNY', fx_rate_bps: 1250, admin_test: false, quota_exempt: false,
      },
      {
        request_id: 'req-2', billing_group_id: 'design', run_id: fullRun, user_id: 'svc_1', principal_kind: 'service',
        state: 'settled', started_at: '2026-12-10T10:05:00Z', cost_micros: 4_800_000, currency: 'USD',
        native_cost_micros: 4_800_000, native_currency: 'USD', fx_rate_bps: 10000, admin_test: false, quota_exempt: false,
      },
    ],
    count: 6,
  };
  let releasePending = null;
  let holdNextBilling = false;
  let dirStatus = 200;
  let omitServices = false;
  let serviceNames = [{ id: 'svc_1', name: 'Runner' }];
  const csvBody = 'BilledCost,BillingCurrency,x_tollarch_request_id,x_tollarch_billing_group_id\r\n84.200000,USD,req-1,eng\r\n';
  const ui = await mount(t, null, {
    api: path => {
      if (path === '/admin/api/directory/names') {
        if (dirStatus !== 200) return Response.json({ error: { message: 'names down' } }, { status: dirStatus });
        return Response.json(omitServices ? { people: [person] } : { people: [person], service_accounts: serviceNames });
      }
      if (path === '/admin/api/entitlements') return Response.json({ groups: [{ name: 'eng', admin: false, members: [], allow: [] }, { name: 'design', admin: false, members: [], allow: [] }], grants: [] });
      if (path.startsWith('/admin/api/usage/billing?')) {
        if (holdNextBilling) {
          holdNextBilling = false;
          return new Promise(resolve => { releasePending = () => resolve(Response.json(baseReport)); });
        }
        return Response.json(baseReport);
      }
      if (path.startsWith('/admin/api/usage/export.csv?')) return new Response(csvBody, { status: 200, headers: { 'Content-Type': 'text/csv; charset=utf-8' } });
      return Response.json({}, { status: 404 });
    },
  });
  panelHistory(ui.win, '/traces?view=billing&from=2026-12-01T00:00:00Z&to=2027-01-01T00:00:00Z&page=9');
  await ui.render(h(Traces, { hash: '' }));
  assert.ok(ui.el.by('data-testid', 'billing-view'));
  assert.equal(new URL(ui.win.location.href).searchParams.get('page'), null);
  assert.match(ui.el.by('data-testid', 'billing-stat-settled').textContent, /90\.000000 USD/);
  assert.equal(ui.el.by('data-testid', 'billing-summary').textContent,
    'Settled total90.000000 USD6 requestsNo charge: 1 not billed · 1 known zeroNot in this total: 1 unpriced · 1 in progress', 'and nothing else');
  assert.match(ui.el.by('data-testid', 'billing-not-in-total').textContent, /Not in this total: 1 unpriced · 1 in progress$/);
  assert.match(ui.el.by('data-testid', 'billing-groups-table').textContent, /Design.*4\.800000 USD.*Eng.*84\.200000 USD.*Unallocated.*1\.000000 USD/);
  assert.match(ui.el.by('data-testid', 'native-cost-req-1').textContent, /673\.600000 CNY · rate 0\.1250/);

  // The keyboard reaches a named switch in each group row. A row that opens a record has a link instead.
  const filter = () => ui.el.by('data-billing-group', 'eng').by('aria-label', 'Filter requests by Eng');
  assert.equal(filter().tagName, 'BUTTON');
  assert.equal(filter().getAttribute('aria-pressed'), 'false');

  // Clicking the group row filters both JSON and CSV by billing_group_id=eng, keeping last good data mounted during load.
  holdNextBilling = true;
  await ui.el.by('data-billing-group', 'eng').click();
  assert.ok(ui.el.by('data-testid', 'billing-groups-table'), 'last good data stays visible while next loads');
  assert.equal(ui.el.by('data-state', 'ready').getAttribute('aria-busy'), 'true');
  await act(async () => { releasePending(); });
  assert.equal(new URL(ui.win.location.href).searchParams.get('billing_group_id'), 'eng');
  assert.equal(filter().getAttribute('aria-pressed'), 'true');

  await ui.click('Export CSV');
  const billingCalls = ui.calls.filter(c => c.url.includes('/admin/api/usage/billing?'));
  const latestBilling = billingCalls.at(-1);
  const csvCall = ui.calls.find(c => c.url.includes('/admin/api/usage/export.csv?'));
  assert.ok(latestBilling && csvCall, 'expected both billing JSON and FOCUS CSV requests');
  assert.equal(new URL(latestBilling.url).searchParams.get('billing_group_id'), 'eng');
  assert.equal(new URL(csvCall.url).searchParams.get('billing_group_id'), 'eng');
  assert.equal(new URL(csvCall.url).search, new URL(latestBilling.url).search);

  // Summary counts narrow the same selection as the chip, including the export.
  for (const state of ['not_billed', 'zero', 'unpriced', 'running']) {
    const count = () => ui.el.by('data-billing-state', state);
    assert.equal(count().getAttribute('aria-pressed'), 'false');
    await count().click();
    assert.equal(count().getAttribute('aria-pressed'), 'true');
    assert.equal(ui.el.by('data-filter', 'billing_state').getAttribute('data-value'), state);
    const report = new URL(ui.calls.filter(c => c.url.includes('/admin/api/usage/billing?')).at(-1).url);
    assert.equal(report.searchParams.get('billing_state'), state);
    assert.equal(report.searchParams.get('billing_group_id'), 'eng');
    assert.equal(report.searchParams.get('subscription_zeros'), state === 'zero' ? 'exclude' : null);
    await ui.click('Export CSV');
    const csv = new URL(ui.calls.filter(c => c.url.includes('/admin/api/usage/export.csv?')).at(-1).url);
    assert.equal(csv.search, report.search);
    await count().click();
    assert.equal(new URL(ui.win.location.href).searchParams.has('billing_state'), false);
    assert.equal(count().getAttribute('aria-pressed'), 'false');
  }

  // Clicking a task in Requests shows the removable chip with full hash in title.
  await ui.el.by('aria-label', 'Filter by task #a1b2c3d4').click();
  const taskChip = ui.el.by('data-filter', 'run_id');
  assert.ok(taskChip);
  assert.equal(taskChip.getAttribute('title'), fullRun);
  await ui.el.by('data-remove', 'run_id').click();
  assert.equal(!!ui.el.by('data-filter', 'run_id'), false);
  assert.equal(ui.doc.activeElement?.getAttribute('data-filter'), 'team', 'the focus stays among the filters');

  // An account without a name is shown by its ID, also when the list was read. The list says nothing about deletion.
  assert.match(ui.el.by('data-testid', 'billing-requests-table').textContent, /Runner/);
  serviceNames = [];
  await ui.el.by('aria-label', 'Refresh').click();
  const requests = () => ui.el.by('data-testid', 'billing-requests-table').textContent;
  assert.match(requests(), /Service account · svc_1/);
  assert.doesNotMatch(requests(), /Deleted/);
  assert.equal(!!ui.el.by('role', 'alert'), false, 'the names were read');
  dirStatus = 503;
  await ui.el.by('aria-label', 'Refresh').click();
  assert.match(requests(), /Service account · svc_1/);
  assert.doesNotMatch(requests(), /Deleted/);
  assert.ok(ui.el.by('role', 'alert'), 'the failed read of the names is shown');
  dirStatus = 200;
  omitServices = true;
  await ui.el.by('aria-label', 'Refresh').click();
  assert.doesNotMatch(requests(), /Deleted/);
  assert.match(ui.el.by('role', 'alert').textContent, /names of service accounts could not be read/);
});

test('switching from Billing to Task sessions then Individual requests does not bounce back to Billing', async t => {
  const { SessionSwitch } = await load('pages/sessions/view.tsx');
  let pushed = null;
  let backed = 0;
  const ui = await mount(t, null, {});
  panelHistory(ui.win, '/traces?view=billing');
  globalThis.PopStateEvent ??= class extends Event {};
  const prevHistory = globalThis.history;
  globalThis.history = ui.win.history;
  t.after(() => { globalThis.history = prevHistory; });
  const origPush = ui.win.history.pushState.bind(ui.win.history);
  ui.win.history.pushState = (state, title, url) => { pushed = state; return origPush(state, title, url); };
  ui.win.history.back = () => { backed++; };
  await ui.render(h(SessionSwitch, { active: false, billing: true, showBilling: true }));
  await ui.click('Task sessions');
  assert.equal(pushed, null, 'entering Task sessions from Billing must not set sessionList: true');
  assert.equal(new URL(ui.win.location.href).searchParams.get('view'), 'sessions');

  await ui.render(h(SessionSwitch, { active: true, billing: false, showBilling: true }));
  await ui.click('Individual requests');
  assert.equal(backed, 0, 'returning to Individual requests must not call history.back() to Billing');
  assert.equal(new URL(ui.win.location.href).searchParams.get('view'), null);
});

test('a service account billing group guards unsaved edits, re-reads on revision change, and saves cleanly', async t => {
  const { Services } = await load('pages/people/access.tsx');
  let account = { id: 'svc_2', name: 'Nightly', owner: 'local:opaque', disabled: false, revision: 1, groups: ['eng'], keys: [] };
  const other = { ...account, id: 'svc_3', name: 'Weekly' };
  let release;
  let bg = { primary_billing_group_id: 'eng', revision: 'sa-rev-1' };
  const writes = [];
  let getCount = 0;
  const ui = await mount(t, null, {
    api: (path, req = {}) => {
      if (path === '/admin/api/service-accounts') return Response.json({ service_accounts: [account, other] });
      if (path === '/admin/api/billing-groups/svc_3') return Response.json({ primary_billing_group_id: '', revision: 'other-1' });
      if (path === '/admin/api/service-accounts/svc_2/disable' && req.method === 'POST') {
        account = { ...account, disabled: true, revision: 2 };
        bg = { primary_billing_group_id: 'eng', revision: 'sa-rev-2' };
        return Response.json(account);
      }
      if (path === '/admin/api/billing-groups/svc_2' && req.method === 'PUT') {
        const body = JSON.parse(req.body);
        writes.push(body);
        bg = { primary_billing_group_id: body.primary_billing_group_id, revision: 'sa-rev-3' };
        return new Promise(done => { release = () => done(Response.json(bg)); });
      }
      if (path === '/admin/api/billing-groups/svc_2') {
        getCount++;
        return Response.json(bg);
      }
      return Response.json({});
    },
  });
  openable(t);
  let selectedNext = null;
  let confirms = 0;
  let question = '';
  let answer = false;
  ui.win.confirm = text => { confirms++; question = text; return answer; };
  panelHistory(ui.win, '/people?services=svc_2');
  const props = (id = 'svc_2') => ({
    people: [person],
    groups: [{ name: 'eng', admin: false, members: [], allow: [] }, { name: 'design', admin: false, members: [], allow: [] }],
    linked: id,
    servicePanel: { id, select: (next) => { selectedNext = next; } },
  });
  await ui.render(h(Services, props()));
  const select = ui.doc.body.by('data-testid', 'billing-group-select-svc_2');
  assert.ok(select, 'billing group select should render for expanded service account');
  const initialGets = getCount;

  // Selecting a new group registers dirty with the leave guard and Next/close panel switch.
  select.value = 'design';
  await select.emit('change');
  const nav = new CustomEvent('tollarch:before-navigate', {
    cancelable: true,
    detail: { to: '/overview', go: () => { selectedNext = '/overview'; } },
  });
  await act(async () => { ui.win.dispatchEvent(nav); });
  assert.equal(confirms, 1);
  assert.equal(nav.defaultPrevented, true);
  assert.equal(selectedNext, null, 'declining confirm keeps the user in the panel');
  const next = () => ui.doc.body.by('aria-label', 'Next service account');
  await next().click();
  assert.equal(confirms, 2);
  assert.match(question, /unsaved/i);
  assert.equal(selectedNext, null, 'Next asks as well');

  // Disabling the service account in the same panel bumps account.revision and triggers a re-read of billing group.
  await ui.doc.body.by('data-testid', 'sa-toggle-state-svc_2').click();
  await ui.doc.body.by('data-testid', 'sa-disable-confirm').click();
  assert.ok(getCount > initialGets, 'account revision change re-reads billing group without losing draft');

  assert.equal(!!ui.doc.body.by('data-testid', 'billing-group-conflict-svc_2'), false, 'an own action is no conflict');
  await ui.doc.body.by('data-testid', 'billing-group-save-svc_2').click();
  assert.deepEqual(writes, [{ primary_billing_group_id: 'design', revision: 'sa-rev-2' }]);

  // A save in progress asks before leaving too.
  const during = new CustomEvent('tollarch:before-navigate', { cancelable: true, detail: { to: '/overview', go: () => {} } });
  await act(async () => { ui.win.dispatchEvent(during); });
  assert.equal(during.defaultPrevented, true);
  assert.match(question, /saving|saved|progress/i);
  await next().click();
  assert.equal(selectedNext, null, 'Next waits for the save');
  await act(async () => { release(); });
  assert.match(ui.doc.body.by('data-testid', 'sa-saved-svc_2').textContent, /Saved/);

  // A yes to the question drops the choice, also when the panel stays open.
  answer = true;
  const back = ui.doc.body.by('data-testid', 'billing-group-select-svc_2');
  back.value = 'eng';
  await back.emit('change');
  assert.equal(!!ui.doc.body.by('data-testid', 'billing-group-save-svc_2'), true);
  await ui.doc.body.by('data-testid', 'sa-edit-groups-svc_2').click();
  await ui.doc.body.button('Cancel').click();
  assert.equal(!!ui.doc.body.by('data-testid', 'billing-group-save-svc_2'), false);

  // After a yes the next account starts with its own group and no choice of the last one.
  const again = ui.doc.body.by('data-testid', 'billing-group-select-svc_2');
  again.value = 'eng';
  await again.emit('change');
  await next().click();
  assert.equal(selectedNext, 'svc_3');
  await ui.render(h(Services, props('svc_3')));
  assert.ok(ui.doc.body.by('data-testid', 'billing-group-select-svc_3'));
  assert.equal(!!ui.doc.body.by('data-testid', 'billing-group-save-svc_3'), false);
  // A panel gives the focus back a moment after it closes, which needs the document.
  await ui.render(() => null);
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
});

// The Billing tab with one request, which the selection of a group replaces with `later`.
async function billingTab(t, { address = '', first = {}, later = first, pools }) {
  const { default: Traces } = await load('pages/traces.tsx');
  const report = change => {
    const request = { request_id: 'req-1', billing_group_id: 'eng_team', user_id: 'svc_1', principal_kind: 'service', state: 'settled', started_at: '2026-12-10T10:00:00Z',
      cost_micros: 5_000_000, currency: 'USD', admin_test: false, quota_exempt: false, ...change };
    const totals = { settled_micros: { USD: 5_000_000 }, requests: { settled: 1 } };
    return { totals, by_group: { [request.billing_group_id]: totals }, requests: [request], count: 1 };
  };
  const ui = await mount(t, null, {
    api: path => {
      if (path === '/admin/api/directory/names') return Response.json({ people: [person], service_accounts: [{ id: 'svc_1', name: 'Runner' }] });
      if (path === '/admin/api/entitlements') return Response.json({ groups: [{ name: 'eng_team', admin: false, members: [], allow: [] }], grants: [] });
      if (path === '/admin/api/budget-pools') return pools();
      if (path.startsWith('/admin/api/usage/billing?')) return Response.json(report(path.includes('billing_group_id=') ? later : first));
      return Response.json({}, { status: 404 });
    },
  });
  panelHistory(ui.win, '/traces?view=billing&from=2026-12-01T00:00:00Z&to=2027-01-01T00:00:00Z' + address);
  await ui.render(h(Traces, { hash: '' }));
  return { ...ui, part: name => ui.el.by('data-testid', name) };
}
const noPools = () => Response.json({ pools: [] });

test('billing shows a service account that is newer than the list of names by its ID, not as deleted', async t => {
  const ui = await billingTab(t, { pools: noPools, later: { user_id: 'svc_new' } });
  assert.match(ui.part('billing-requests-table').textContent, /Runner Service account/);
  await ui.el.by('data-billing-group', 'eng_team').click();
  assert.equal(ui.calls.filter(c => c.url.endsWith('/admin/api/directory/names')).length, 1, 'the names are from before the account');
  assert.match(ui.part('billing-requests-table').textContent, /Service account · svc_new/);
  assert.doesNotMatch(ui.el.textContent, /Deleted/);
});

test('billing calls a group by the name it was given, in the totals, the requests, the filter and its chip', async t => {
  const pool = { group_id: 'eng_team', name: 'Platform crew', shared_pool_enabled: false, shared_pool_daily_micros: 0, shared_pool_weekly_micros: 0, shared_pool_monthly_micros: 0 };
  let name = 'Platform crew';
  let status = 200;
  const ui = await billingTab(t, { address: '&billing_group_id=eng_team', pools: () => Response.json({ pools: [{ ...pool, name }] }, { status }) });
  assert.match(ui.part('billing-groups-table').textContent, /Platform crew/);
  assert.match(ui.part('billing-requests-table').textContent, /Platform crew/);
  const chip = () => ui.find('button', n => n.getAttribute('data-filter') === 'team');
  assert.equal(chip().textContent, 'Billing groupPlatform crew');
  assert.doesNotMatch(ui.el.textContent, /Eng Team/);
  openable(t);
  await chip().click();
  const listed = () => ui.doc.body.all(n => n.getAttribute('role') === 'option').map(n => n.textContent);
  assert.deepEqual(listed(), ['Platform crew', 'Unallocated']);
  await chip().click();

  // Refresh reads the names again. Without an answer the ID stands in words and the tab still works.
  name = 'Platform team';
  await ui.el.by('aria-label', 'Refresh').click();
  assert.match(ui.part('billing-groups-table').textContent, /Platform team/);
  status = 503;
  await ui.el.by('aria-label', 'Refresh').click();
  assert.match(ui.part('billing-groups-table').textContent, /Eng Team/);
  assert.match(ui.part('billing-requests-table').textContent, /Eng Team.*5\.000000 USD/);
  assert.equal(!!ui.el.by('role', 'alert'), false);
});

// A service account under Manage. An answer named in `hold` waits for `release` and
// carries what was true when the gateway got the question; a write counts when it is released.
async function billingField(t) {
  const { Services } = await load('pages/people/access.tsx');
  const keys = ['k1', 'k2', 'k3'].map(id => ({ id, name: id, prefix: 'tla_' + id }));
  // With `aborts` a cancelled read fails at once, as in a browser. Without it the answer still comes.
  const server = { group: 'eng', revision: 1, account: 1, keys, hold: [], puts: [], status: 200, readStatus: 200, aborts: false, reads: [] };
  const waiting = [];
  const reply = (name, make, signal) => {
    if (!server.hold.includes(name)) return make();
    return new Promise((done, fail) => {
      waiting.push({ name, go: () => done(make()) });
      signal?.addEventListener('abort', () => { if (server.aborts) fail(signal.reason); });
    });
  };
  const state = () => ({ primary_billing_group_id: server.group, revision: 'r' + server.revision });
  const ui = await mount(t, null, {
    api: (path, { method = 'GET', body, signal } = {}) => {
      if (path === '/admin/api/service-accounts') {
        const account = { id: 'svc_2', name: 'Nightly', owner: 'local:opaque', disabled: false, revision: server.account, groups: ['eng'], keys: server.keys };
        return reply('list', () => Response.json({ service_accounts: [account] }));
      }
      if (method === 'DELETE') {
        server.keys = server.keys.slice(1);
        server.account++; // The key is no part of the record that the billing group is in.
        return Response.json({ id: path.split('/').at(-1), revoked: true, revision: server.account });
      }
      if (method === 'PUT') return reply('put', () => {
        const write = JSON.parse(body);
        server.puts.push(write);
        if (server.status !== 200) return Response.json({}, { status: server.status });
        if (write.revision !== state().revision) return Response.json({}, { status: 409 });
        server.group = write.primary_billing_group_id;
        server.revision++;
        return Response.json(state());
      });
      if (path === '/admin/api/billing-groups/svc_2') {
        const now = state(), status = server.readStatus;
        server.reads.push(signal);
        return reply('get', () => Response.json(status === 200 ? now : {}, { status }), signal);
      }
      return Response.json({});
    },
  });
  openable(t);
  panelHistory(ui.win, '/people?services=svc_2');
  const groups = ['eng', 'design', 'ops'].map(name => ({ name, admin: false, members: [], allow: [] }));
  await ui.render(h(Services, { people: [person], groups, linked: 'svc_2', servicePanel: { id: 'svc_2', select() {} } }));
  const part = name => ui.doc.body.by('data-testid', `billing-group-${name}-svc_2`);
  return {
    server, part,
    // The value that React shows. The options of this host do not deselect each other.
    selected: () => part('select')[Object.keys(part('select')).find(key => key.startsWith('__reactProps'))].value,
    /** A panel gives the focus back a moment after it closes, which needs the document. */
    close: async () => { await ui.render(null); await act(async () => { await new Promise(done => setTimeout(done, 20)); }); },
    choose: async value => { part('select').value = value; await part('select').emit('change'); },
    /** Another action on the account, which makes the field read again. */
    revoke: async () => { await ui.doc.body.button('Revoke').click(); await ui.doc.body.button('Revoke').click(); },
    retry: () => ui.doc.body.by('data-testid', 'billing-group-svc_2').button('Try again').click(),
    asked: name => waiting.filter(w => w.name === name).length,
    /** Answers the oldest question that waits, or the one `after` it. */
    release: (name, after = 0) => act(async () => {
      const next = waiting.filter(w => w.name === name)[after];
      assert.ok(next, 'nothing waits for ' + name);
      waiting.splice(waiting.indexOf(next), 1);
      next.go();
    }),
  };
}

test('a read that was sent during a save does not put the old billing group back', async t => {
  const ui = await billingField(t);
  const { server, part } = ui;
  server.hold = ['list', 'put', 'get'];
  await ui.revoke();
  await ui.choose('design');
  await part('save').click();
  assert.deepEqual([ui.asked('put'), ui.asked('get')], [1, 0]);
  await ui.release('list');
  assert.equal(ui.asked('get'), 1, 'the new revision of the account is read during the save');
  await ui.release('put');
  assert.equal(server.group, 'design');
  assert.ok(part('saved'));
  await ui.release('get');
  assert.equal(ui.selected(), 'design');
  assert.ok(part('saved'));
  assert.equal(!!part('conflict'), false);
  await ui.close();
});

test('a read that was sent during a refused save does not replace the newer one', async t => {
  const ui = await billingField(t);
  const { server, part } = ui;
  server.hold = ['list', 'put', 'get'];
  await ui.revoke();
  await ui.choose('design');
  await part('save').click();
  await ui.release('list');
  assert.equal(ui.asked('get'), 1);
  server.group = 'ops';
  server.revision++;
  server.hold = ['put'];
  await ui.release('put');
  assert.match(part('conflict').textContent, /Saved now: Ops\. Your choice: Design\./);
  await ui.release('get');
  assert.match(part('conflict').textContent, /Saved now: Ops\. Your choice: Design\./);
  await ui.close();
});

test('a billing group cannot be saved while its account is read again', async t => {
  const ui = await billingField(t);
  const { server, part } = ui;
  await ui.choose('design');
  server.status = 503;
  await part('save').click();
  assert.equal(server.puts.length, 1);
  server.status = 200;
  server.hold = ['get'];
  server.revision = 2;
  await ui.revoke();
  assert.equal(ui.asked('get'), 1);
  assert.equal(part('save').disabled, true);
  await ui.retry();
  assert.equal(server.puts.length, 1, 'Try again waits as well');
  await ui.release('get');
  assert.equal(part('save').disabled, false);
  await part('save').click();
  assert.deepEqual(server.puts.at(-1), { primary_billing_group_id: 'design', revision: 'r2' });
  assert.ok(part('saved'));
  await ui.close();
});

test('Saved goes away when a later read brings another billing group, and the field says so', async t => {
  const ui = await billingField(t);
  const { server, part } = ui;
  await ui.choose('design');
  await part('save').click();
  await ui.revoke();
  assert.ok(part('saved'), 'the same group is still the saved one');
  assert.equal(!!part('conflict'), false);
  server.group = 'ops';
  server.revision++;
  await ui.revoke();
  assert.equal(ui.selected(), 'ops');
  assert.equal(!!part('saved'), false);
  assert.equal(part('conflict').textContent, "This caller's billing group was changed since you opened it. Saved now: Ops.");
  // It stays until it was read, and with a new choice it names both.
  await ui.revoke();
  assert.match(part('conflict').textContent, /Saved now: Ops\.$/);
  await ui.choose('eng');
  assert.match(part('conflict').textContent, /Saved now: Ops\. Your choice: Eng\./);
  await part('reset').click();
  assert.equal(!!part('conflict'), false);
  assert.equal(ui.selected(), 'ops');
  await ui.close();
});

test('an older answer after a refused save does not replace the newer read of the account', async t => {
  const ui = await billingField(t);
  const { server, part } = ui;
  server.hold = ['list', 'get'];
  await ui.revoke();
  await ui.choose('design');
  server.revision = 2;
  await part('save').click();
  assert.deepEqual(server.puts, [{ primary_billing_group_id: 'design', revision: 'r1' }]);
  assert.equal(ui.asked('get'), 1, 'the refused save reads again');
  server.group = 'ops';
  server.revision = 3;
  await ui.release('list');
  assert.equal(ui.asked('get'), 2, 'the new revision of the account is read as well');
  await ui.release('get', 1);
  assert.match(part('conflict').textContent, /Saved now: Ops\. Your choice: Design\./);
  await ui.release('get');
  assert.match(part('conflict').textContent, /Saved now: Ops\. Your choice: Design\./);
  assert.equal(ui.selected(), 'design');
  await part('save').click();
  assert.deepEqual(server.puts.at(-1), { primary_billing_group_id: 'design', revision: 'r3' });
  assert.ok(part('saved'));
  await ui.close();
});

test('an older read that fails does not hide the newer one', async t => {
  const ui = await billingField(t);
  const { server, part } = ui;
  await ui.choose('design');
  server.revision = 2;
  server.readStatus = 503;
  await part('save').click();
  assert.match(part('conflict').textContent, /could not be read/);
  server.hold = ['list', 'get'];
  await ui.revoke();
  await part('reread').click();
  assert.equal(ui.asked('get'), 1);
  server.group = 'ops';
  server.revision = 3;
  server.readStatus = 200;
  await ui.release('list');
  assert.equal(ui.asked('get'), 2);
  await ui.release('get', 1);
  assert.match(part('conflict').textContent, /Saved now: Ops\. Your choice: Design\./);
  await ui.release('get');
  assert.match(part('conflict').textContent, /Saved now: Ops\. Your choice: Design\./);
  assert.equal(part('save').disabled, false);
  await part('save').click();
  assert.deepEqual(server.puts.at(-1), { primary_billing_group_id: 'design', revision: 'r3' });
  await ui.close();
});

// A save that was refused, with its read cancelled by the newer one of the account, which waits.
async function refusedSave(t, readStatus) {
  const ui = await billingField(t);
  const { server, part } = ui;
  server.aborts = true;
  server.hold = ['list', 'get'];
  await ui.revoke();
  await ui.choose('design');
  server.revision = 2;
  await part('save').click();
  server.revision = 3;
  server.readStatus = readStatus;
  await ui.release('list');
  assert.equal(server.reads.at(-2)?.aborted, true, 'the older read is cancelled');
  await ui.release('get', 1);
  return ui;
}

test('the read that takes over from the one of a refused save still says that the save was refused', async t => {
  const ui = await refusedSave(t, 200);
  const { server, part } = ui;
  assert.match(part('conflict').textContent, /billing group is still Eng\. Your choice: Design\./);
  await part('save').click();
  assert.deepEqual(server.puts.at(-1), { primary_billing_group_id: 'design', revision: 'r3' });
  await ui.close();
});

test('a refused save whose group could not be read offers to read it again, and that read ends with the field', async t => {
  const ui = await refusedSave(t, 503);
  const { server, part } = ui;
  assert.match(part('conflict').textContent, /could not be read/);
  assert.equal(part('save').disabled, true);
  await part('reread').click();
  assert.equal(server.reads.at(-1).aborted, false);
  await ui.close();
  assert.equal(server.reads.at(-1).aborted, true);
});

test('closing Manage with an unsaved billing group asks once', async t => {
  const { default: People } = await load('pages/people.tsx');
  const account = { id: 'svc_2', name: 'Nightly', owner: person.user, disabled: false, revision: 1, groups: ['eng'], keys: [] };
  const answers = {
    '/admin/api/people': { people: [person], everyone_limit_set: true, limits_timezone: 'UTC' },
    '/admin/api/entitlements': { groups: ['eng', 'design'].map(name => ({ ...group, name })), grants: [] },
    '/admin/api/budget-pools': { pools: [] },
    '/admin/api/service-accounts': { service_accounts: [account] },
    '/admin/api/billing-groups/svc_2': { primary_billing_group_id: 'eng', revision: 'r1' },
    '/portal/api/me': { principal: { user: 'operator', admin: true } },
  };
  const ui = await mount(t, null, { api: path => answers[path] ? Response.json(answers[path]) : Response.json({}, { status: 404 }) });
  openable(t);
  panelHistory(ui.win, '/people?services');
  // A browser goes back after the click: the click is on screen by then, but not
  // yet what an effect of the page has set in answer to it.
  const { history } = ui.win;
  const back = history.back;
  history.back = () => queueMicrotask(() => back.call(history));
  const questions = [];
  ui.win.confirm = text => { questions.push(text); return true; };
  await ui.render(h(People, { hash: '' }));
  await ui.el.by('data-testid', 'sa-manage-svc_2').click();
  assert.equal(ui.win.location.search, '?services=svc_2');
  const select = ui.doc.body.by('data-testid', 'billing-group-select-svc_2');
  select.value = 'design';
  await select.emit('change');
  await ui.doc.body.by('aria-label', 'Close').click();
  await act(async () => { await new Promise(done => setTimeout(done, 330)); });
  assert.deepEqual(questions, ['Discard unsaved changes?']);
  assert.equal(ui.win.location.pathname + ui.win.location.search, '/people?services');
  assert.equal(!!ui.doc.body.by('data-testid', 'billing-group-select-svc_2'), false);
});

test('the invitation panel shows the chosen group models and per-member limit', async t => {
  const { AccountLink } = await load('pages/people/actions.tsx');
  const limited = { ...group, access: { all_models: false, providers: [], patterns: [], models: ['managed/a', 'managed/b'], configured: [], other: [], revision: 'r' },
    member_limits: [
      { layer: 'group', group: 'product_team', period: 'monthly', currency: 'USD', amount: 20_000_000 },
      { layer: 'everyone', period: 'daily', currency: 'USD', amount: 5_000_000 },
    ] };
  const ui = await mount(t, h(AccountLink, { groups: [limited] }), { api: () => failure(404, 'unused') });
  const access = ui.el.by('data-testid', 'invite-group-access');
  assert.match(access.textContent, /Models.*2 models/);
  assert.match(access.textContent, /Limit per member/);
  assert.match(ui.el.by('data-testid', 'invite-group-limit').textContent, /\$20\.00\s*Monthly/);
  assert.match(ui.el.by('data-testid', 'invite-group-limit').textContent, /Daily default for everyone: \$5\.00/);
  assert.equal(ui.el.button('Set limit for each member').getAttribute('aria-expanded'), 'false');
  assert.equal(ui.el.by('data-testid', 'invite-group-limits'), undefined);
});

test('the invitation panel edits and saves a per-member limit in place', async t => {
  const { AccountLink } = await load('pages/people/actions.tsx');
  const path = '/admin/api/limits/groups/product_team';
  let doc = { revision: 1, paused: false, limits: [] };
  const puts = [];
  const reload = t.mock.fn();
  const ui = await mount(t, h(AccountLink, { groups: [group], reloadAccess: reload, close() {} }), {
    api: (url, { method, body }) => {
      if (url.startsWith(path + '/preview')) return Response.json({ affected: 0, refused: 0, newly_refused: 0, unlimited: 0, unknown: 0, members: [] });
      if (url !== path) return failure(404, 'other');
      if (method === 'GET') return Response.json(doc);
      const sent = JSON.parse(body);
      puts.push(sent);
      doc = { ...doc, revision: 2, limits: sent.limits };
      return Response.json(doc);
    },
  });
  await ui.el.button('Set limit for each member').click();
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
  assert.ok(ui.el.by('data-testid', 'group-limits-editor'));
  const editor = ui.el.by('data-testid', 'invite-group-limits');
  const monthly = editor.tags('input').find(n => n.name === 'monthlyUSD');
  await monthly.input('15');
  await act(async () => { await new Promise(done => setTimeout(done, 360)); });
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
  assert.equal(ui.el.button('Create invite link').disabled, true, 'unsaved limit edits wait for Save limits');
  const hide = ui.el.by('data-testid', 'invite-group-access').button('Hide limit editor');
  assert.equal(hide.disabled, true);
  const save = editor.button('Save limits');
  assert.equal(save.disabled, false);
  await save.closest('form').emit('submit');
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
  assert.deepEqual(puts, [{ revision: 1, limits: [{ period: 'monthly', currency: 'USD', amount: 15e6 }] }]);
  assert.equal(reload.mock.callCount(), 1);
  assert.equal(ui.el.button('Create invite link').disabled, false);
  assert.equal(hide.disabled, false);
});

test('unsaved limit edits keep the invitation group unchanged', async t => {
  const { AccountLink } = await load('pages/people/actions.tsx');
  const path = '/admin/api/limits/groups/product_team';
  const design = { ...group, name: 'design', member_limits: [] };
  let doc = { revision: 1, paused: false, limits: [] };
  const ui = await mount(t, h(AccountLink, { groups: [group, design], close() {} }), {
    api: (url, { method, body }) => {
      if (url.startsWith(path + '/preview')) return Response.json({ affected: 0, refused: 0, newly_refused: 0, unlimited: 0, unknown: 0, members: [] });
      if (url !== path) return failure(404, 'other');
      if (method === 'GET') return Response.json(doc);
      doc = { ...doc, revision: 2, limits: JSON.parse(body).limits };
      return Response.json(doc);
    },
  });
  const select = ui.el.tags('select')[0];
  select.value = group.name;
  await select.emit('change');
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
  await ui.el.button('Set limit for each member').click();
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
  const monthly = () => ui.el.by('data-testid', 'invite-group-limits').tags('input').find(n => n.name === 'monthlyUSD');
  await monthly().input('15');
  await act(async () => { await new Promise(done => setTimeout(done, 360)); });
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
  assert.equal(select.disabled, true, 'changing the group would discard unsaved limit edits');
  select.value = design.name;
  await select.emit('change');
  await act(async () => { await new Promise(done => setTimeout(done, 20)); });
  assert.equal(monthly().value, '15');
  assert.equal(ui.el.button('Create invite link').disabled, true);
  assert.equal(select.disabled, true);
});

test('creating an invitation copies its link in the same click', async t => {
  const { AccountLink } = await load('pages/people/actions.tsx');
  const link = { url: 'https://portal.invalid/invite/accept#temporary', expires_at: '2030-01-01T00:00:00Z' };
  const ui = await mount(t, h(AccountLink, { groups: [group] }), { api: () => Response.json(link) });
  const form = ui.find('form');
  form.tags('input')[0].value = person.email;
  form.tags('select')[0].value = group.name;
  await form.emit('submit');
  assert.equal(ui.find('code').textContent, link.url);
  assert.deepEqual(ui.copies, [link.url]);
  assert.ok(ui.find('button', n => n.textContent === 'Copied'), 'the copy button reports the automatic copy');
});
