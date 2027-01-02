const assert = require('node:assert/strict');
const { readdirSync, readFileSync } = require('node:fs');
const { join } = require('node:path');
const test = require('node:test');
const { h, load, markup, mount } = require('./member-fixture.cjs');

const src = join(__dirname, '../web/src');
const read = file => readFileSync(join(src, file), 'utf8');
const css = read('index.css');
const files = readdirSync(src, { recursive: true });

function theme(block) {
  const entries = [...block.matchAll(/--([\w-]+):\s*([^;]+);/g)].map(m => [m[1], m[2]]);
  assert.equal(new Set(entries.map(([name]) => name)).size, entries.length, 'duplicate token');
  return Object.fromEntries(entries);
}
const light = theme(css.match(/\n:root\s*\{([^}]*)\}/)[1]);
const dark = theme(css.match(/\n\.dark\s*\{([^}]*)\}/)[1]);

test('single token source enforces DESIGN.md tokens without duplicate overrides', () => {
  assert.equal((css.match(/\n:root\s*\{/g) ?? []).length, 1);
  assert.equal((css.match(/\n\.dark\s*\{/g) ?? []).length, 1);
  assert.match(css, /--breakpoint-md:\s*40rem;/);
  assert.match(css, /--breakpoint-lg:\s*56\.25rem;/);
  assert.match(css, /prefers-reduced-motion:\s*reduce/);
  assert.match(css, /max-width:\s*639\.98px[\s\S]*min-height:\s*44px/);
  assert.doesNotMatch(css, /\bclamp\s*\(|#5145a6|--warnLine|--badLine/);
  for (const file of files.filter(n => n.endsWith('.css') && n !== 'index.css')) {
    assert.doesNotMatch(read(file), /:root\b|--[\w-]+\s*:|#[a-f\d]{3,8}\b|\bclamp\s*\(/i, file);
  }
  for (const file of files.filter(n => /^pages\/(connect|tools|reference|usage|keys)(\/|\.)/.test(n) && n.endsWith('.tsx'))) {
    assert.doesNotMatch(read(file), /\bstyle=|\bshadow-(?!none)|dangerouslySetInnerHTML/, file);
  }
  const expected = {
    background: ['#fcfcfa', '#101013'], foreground: ['#252421', '#f4f4f6'],
    primary: ['#534aa6', '#b6adff'], 'primary-foreground': ['#ffffff', '#15122b'],
    ring: ['#534aa6', '#b6adff'], 'muted-foreground': ['#67635b', '#9898a3'],
    border: ['#e3e0d9', '#2a2a32'], input: ['#c9c5bc', '#3c3c46'],
    destructive: ['#b0302f', '#ff9a98'], 'destructive-soft': ['#fdeeee', '#321c1e'],
    success: ['#1f6b42', '#7fcb9d'], 'success-soft': ['#e9f5ee', '#16281f'],
    warning: ['#8a5a00', '#eec06d'], 'warning-soft': ['#fdf3dc', '#2c2415'],
    'sidebar-accent': ['#efedf8', '#2a2646'],
  };
  for (const [key, pair] of Object.entries(expected)) assert.deepEqual([light[key], dark[key]], pair, key);
});

function luminance(hex) {
  assert.match(hex, /^#[a-f\d]{6}$/i);
  const linear = hex.match(/[a-f\d]{2}/gi).map(v => parseInt(v, 16) / 255)
    .map(v => v <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4);
  return .2126 * linear[0] + .7152 * linear[1] + .0722 * linear[2];
}

test('all chart colors have 3:1 contrast against the page in both themes', () => {
  for (const palette of [light, dark]) {
    const tokens = Object.keys(palette).filter(name => name.startsWith('chart-'));
    for (const token of ['chart-1', 'chart-2', 'chart-3', 'chart-4', 'chart-5', 'chart-6', 'chart-other']) {
      assert.ok(tokens.includes(token), token);
    }
    for (const token of [...tokens, 'muted-foreground', 'warning', 'destructive']) {
      const fg = luminance(palette[token]);
      for (const surface of [palette.background, palette.card]) {
        const bg = luminance(surface);
        const contrast = (Math.max(fg, bg) + .05) / (Math.min(fg, bg) + .05);
        assert.ok(contrast >= 3, token + ' on ' + surface + ': ' + contrast);
      }
    }
  }
});

test('the Other legend uses the chart color at full opacity', async () => {
  const { SpendChart } = await load('pages/overview/spend-chart.tsx');
  const day = { day: '2026-12-08', calls: 1, errors: 0, cost: { USD: 2 }, pending_cost_rows: 0,
    by_capability: { 'tool:web-search': 2 } };
  const html = markup(SpendChart, { days: [day], bucket: 'day' });
  const dot = html.match(/<span [^>]*bg-chart-other[^>]*>/)?.[0];
  assert.ok(dot);
  assert.doesNotMatch(dot, /opacity-|bg-chart-other\//);
});

test('rendered account badge tokens retain WCAG AA contrast in both themes', async () => {
  const { Mark } = await load('pages/vendors/artwork.tsx');
  const tokens = new Set();
  for (const color of ['slate', 'indigo', 'blue', 'teal', 'emerald', 'amber', 'coral', 'plum']) {
    const html = markup(Mark, { icon: 'shape:circle:' + color });
    const [, token] = html.match(/\btext-([\w-]+)/);
    tokens.add(token);
    for (const palette of [light, dark]) {
      const fg = luminance(palette[token]);
      const bg = luminance(palette.background);
      assert.ok((Math.max(fg, bg) + .05) / (Math.min(fg, bg) + .05) >= 4.5, color);
    }
  }
  assert.equal(tokens.size, 8);
});

test('keyboard search keeps a visible focus indicator and opaque placeholder', async () => {
  const { SearchBox } = await load('components/portal.tsx');
  const html = markup(SearchBox, { value: '', label: 'Search', onChange() {} });
  assert.match(html, /type="search"/);
  assert.match(html, /aria-label="Search"/);
  assert.match(html, /focus-visible:ring-[1-9]/);
  assert.match(html, /placeholder:text-muted-foreground\s/);
  assert.doesNotMatch(html, /placeholder:opacity/);
});

test('setup and invitation pages share language, theme and account mark across navigation', async t => {
  const { default: Setup } = await load('pages/setup.tsx');
  const { default: Invite } = await load('pages/invite.tsx');
  const ui = await mount(t, h(Setup), { prefs: { 'tollarch-lang': 'zh' }, dark: true });
  assert.equal(ui.doc.documentElement.lang, 'zh-CN');
  assert.equal(ui.find('h1').textContent, '初始化 Tollarch');
  assert.equal(ui.doc.documentElement.style.colorScheme, 'dark');
  assert.equal(ui.find('img').getAttribute('src'), '/tollarch-dark.svg');
  assert.equal(ui.prefs['tollarch-theme'], undefined);
  const { LOCALES } = await load('i18n/index.ts');
  const codes = Object.keys(LOCALES);
  for (const code of [...codes.slice(codes.indexOf('zh-CN') + 1), 'en']) {
    await ui.click(LOCALES[code]['shell.language_name']);
    assert.equal(ui.prefs['tollarch-lang'], code);
  }
  assert.equal(ui.prefs['tollarch-lang'], 'en');
  assert.equal(ui.find('h1').textContent, 'Set up Tollarch');
  await ui.click('Switch to light theme');
  assert.equal(ui.prefs['tollarch-theme'], 'light');
  assert.equal(ui.doc.documentElement.style.colorScheme, 'light');
  ui.win.setTimeout = () => 1;
  await ui.render(h(Invite, { token: { current: '' } }));
  assert.equal(ui.find('h1').textContent, 'Accept invitation');
  assert.equal(ui.find('img').getAttribute('src'), '/tollarch-light.svg');
  await ui.click('Switch to dark theme');
  assert.equal(ui.prefs['tollarch-theme'], 'dark');
  await ui.click('中文');
  assert.equal(ui.prefs['tollarch-lang'], 'zh-CN');
  assert.equal(ui.find('h1').textContent, '接受邀请');
});

test('chart dates keep their UTC day west of UTC and use the selected locale', async () => {
  const { SpendChart } = await load('pages/overview/spend-chart.tsx');
  const previous = process.env.TZ;
  try {
    process.env.TZ = 'America/Los_Angeles';
    const day = { day: '2025-01-01', calls: 1234, errors: 1, cost: { USD: .005 }, pending_cost_rows: 1 };
    for (const [locale, date] of [['en', 'January 1, 2025'], ['zh-CN', '2025 年 1 月 1 日']]) {
      const html = markup(SpendChart, { days: [day], bucket: 'day' }, locale);
      assert.ok(html.includes(date), date);
      assert.ok(html.includes(new Intl.NumberFormat(locale).format(day.calls)));
      assert.match(html, /&lt; \$0\.01/);
    }
  } finally {
    if (previous === undefined) delete process.env.TZ;
    else process.env.TZ = previous;
  }
});

test('every built-in supplier uses bundled geometry or a local generic fallback', async () => {
  const { Mark } = await load('pages/vendors/artwork.tsx');
  const standalone = ['deepseek', 'openai', 'anthropic', 'gemini', 'qwen', 'openrouter'];
  for (const provider of standalone) {
    const path = '/provider-icons/' + provider + '.svg';
    assert.ok(markup(Mark, { provider }).includes('src="' + path + '"'), provider);
    assert.match(read('../public' + path), /<svg\b/);
  }
  const catalog = ['azure', 'xai', 'mistral', 'moonshotai-cn', 'minimax-cn', 'groq', 'volcengine',
    'tencent-tokenhub', 'siliconflow-cn', 'zhipuai', 'togetherai', 'fireworks-ai'];
  for (const provider of catalog) {
    const path = '/provider-icons/catalog/' + provider[0] + '.svg';
    assert.ok(markup(Mark, { provider }).includes('href="' + path + '#' + provider + '"'), provider);
    assert.ok(read('../public' + path).includes('id="' + provider + '"'), provider);
  }
  for (const provider of ['qianfan', 'atomic-chat', '../remote']) {
    const html = markup(Mark, { provider });
    assert.match(html, /<svg\b/);
    assert.doesNotMatch(html, /<img|href=|provider-icons/);
  }
});

test('vendor search and status restore the visible model without selecting a stale account', async t => {
  const { AccountList } = await load('pages/vendors/list.tsx');
  const ui = await mount(t, null, { api: () => Response.json({ upstreams: [], pairs: [] }) });
  ui.win.location.search = '?q=team+code&state=active&connection=other';
  const route = { public_model: 'Team Code', upstream_model: 'x', enabled: true };
  const accounts = [
    { id: 'a', name: 'Right', provider: 'openrouter', icon: 'brand:openai', deployments: [{ ...route, id: 'a1' }] },
    { id: 'other', name: 'Other', deployments: [{ ...route, id: 'a2', public_model: 'Elsewhere' }] },
    { id: 'off', name: 'Inactive', deployments: [{ ...route, id: 'a3', enabled: false }] },
  ];
  const directory = { presets: [{ id: 'openrouter', name: 'OpenRouter' }], channel_status: { a1: { state: 'ready' } } };
  const opened = [];
  await ui.render(h(AccountList, { accounts, directory, history: { data: { upstreams: [] } }, open: id => opened.push(id) }));
  assert.equal(ui.find('input').value, 'team code');
  assert.doesNotMatch(ui.find('tbody').textContent, /Other|Inactive/);
  assert.match(ui.find('tbody').textContent, /Right.*OpenRouter/);
  assert.equal(ui.find('tbody').tags('img')[0].getAttribute('src'), '/provider-icons/openai.svg');
  assert.deepEqual(opened, []);
  await ui.find('a', n => n.textContent === 'Right').click();
  assert.deepEqual(opened, ['a']);
});

test('pausing a shared account requires confirmation and undo restores only active routes', async t => {
  const { AccountDetail } = await load('pages/vendors/detail.tsx');
  const directory = { presets: [], protocols: [], channel_status: {}, groups: [] };
  const deployments = ['one', 'two', 'off'].map(id => ({
    id, name: 'route-' + id, public_model: 'team', upstream_model: 'provider/' + id,
    enabled: id !== 'off', priority: 4, revision: 9, protocol: 'anthropic',
  }));
  const account = { id: 'acme', name: 'Acme', default_groups: ['team'], base_url: 'https://example.test/v1',
    revision: 17, deployments, has_secret: true, masked_hint: 'masked', icon: 'brand:openai' };
  const saved = t.mock.fn();
  const changed = t.mock.fn();
  const detail = value => h(AccountDetail, { account: value, directory, saved, changed, refresh() {} });
  const ui = await mount(t, detail(account), { api: (_, options) => {
    const body = JSON.parse(options.body);
    return Response.json({ ...body, revision: body.revision + 1 });
  } });
  await ui.click('Pause provider');
  const dialog = () => document.body.by('data-slot', 'dialog-content');
  assert.match(dialog().textContent, /disable 2 active routes/);
  await dialog().button('Cancel').click();
  assert.equal(ui.calls.length, 0);
  await ui.click('Pause provider');
  await dialog().button('Confirm and save').click();
  assert.equal(ui.calls.length, 1);
  await ui.render(detail(saved.mock.calls[0].arguments[0]));
  assert.match(ui.el.textContent, /Provider paused/);
  await ui.click('Undo');
  assert.equal(changed.mock.callCount(), 2);
  assert.equal(ui.calls.length, 2);
  for (const [index, call] of ui.calls.entries()) {
    assert.equal(call.method, 'PUT');
    assert.ok(call.url.endsWith('/admin/api/connections/acme'));
    const body = JSON.parse(call.body);
    assert.equal(body.revision, 17 + index);
    assert.equal(body.api_key, undefined);
    assert.deepEqual(body.default_groups, ['team']);
    assert.deepEqual(body.deployments, index ? deployments : deployments.map(row => ({ ...row, enabled: false })));
  }
});

test('CopyID uses entity aria-label and resets copied state automatically', async t => {
  const { CopyID, COPY_RESET_MS } = await load('components/copy-id.tsx');
  const timers = [];
  const origSetTimeout = globalThis.window?.setTimeout;
  const ui = await mount(t, h(CopyID, { id: 'tgt-123', copyLabel: 'Copy target ID', manualLabel: 'Select and copy the target ID.' }));
  const origWinTimeout = ui.win.setTimeout;
  const origWinClear = ui.win.clearTimeout;
  ui.win.setTimeout = (fn, ms) => {
    const id = timers.length + 1;
    timers.push({ id, fn, ms, cleared: false });
    return id;
  };
  ui.win.clearTimeout = id => {
    const entry = timers.find(item => item.id === id);
    if (entry) entry.cleared = true;
  };
  t.after(() => {
    ui.win.setTimeout = origWinTimeout;
    ui.win.clearTimeout = origWinClear;
    if (origSetTimeout) globalThis.window.setTimeout = origSetTimeout;
  });

  await ui.click('Copy target ID');
  assert.deepEqual(ui.copies, ['tgt-123']);
  assert.equal(ui.el.by('role', 'status').textContent, 'Copied');
  const firstTimer = timers.find(item => !item.cleared && item.ms === COPY_RESET_MS);
  assert.ok(firstTimer, 'expected auto-reset timer for CopyID');

  // Clicking again while copied clears the previous timer and starts a fresh window.
  await ui.click('Copy target ID');
  assert.equal(firstTimer.cleared, true, 'repeated click should clear old reset timer');
  const secondTimer = timers.filter(item => !item.cleared && item.ms === COPY_RESET_MS).at(-1);
  assert.ok(secondTimer && secondTimer !== firstTimer, 'expected fresh auto-reset timer');
  await require('./member-fixture.cjs').act(async () => { secondTimer.fn(); });
  assert.equal(ui.el.by('role', 'status').textContent, '');
});

test('PortalTabs uses manual activation, follows focused tab, and ignores modified keys', async t => {
  const { PortalTabs } = await load('components/portal.tsx');
  const tabs = [
    { id: 'one', label: 'One' },
    { id: 'two', label: 'Two' },
    { id: 'three', label: 'Three' },
  ];
  const changes = [];
  const ui = await mount(t, h(PortalTabs, {
    tabs,
    active: 'one',
    onChange: id => changes.push(id),
    label: 'Views',
  }));
  const list = ui.el.by('role', 'tablist');
  const focused = [];
  const tabEls = ui.el.tags('button').filter(n => n.getAttribute('role') === 'tab');
  for (const el of tabEls) {
    el.focus = () => focused.push(el.getAttribute('data-tab'));
  }
  const sendKey = async (key, target, mods = {}, expectPrevented = true) => {
    let prevented = false;
    await require('./member-fixture.cjs').act(async () => {
      list.emit('keydown', { key, target, ...mods, preventDefault: () => { prevented = true; } });
    });
    assert.equal(prevented, expectPrevented, key + ' preventDefault');
  };

  // Focus moves relative to the focused tab, never auto-activating.
  await sendKey('ArrowRight', tabEls[0]);
  await sendKey('ArrowRight', tabEls[1]);
  await sendKey('ArrowLeft', tabEls[2]);
  await sendKey('End', tabEls[0]);
  await sendKey('Home', tabEls[2]);
  assert.deepEqual(focused, ['two', 'three', 'two', 'three', 'one']);
  assert.deepEqual(changes, []);

  // Modified shortcuts must pass through untouched.
  await sendKey('ArrowRight', tabEls[0], { altKey: true }, false);
  await sendKey('ArrowLeft', tabEls[0], { ctrlKey: true }, false);
  await sendKey('Home', tabEls[0], { metaKey: true }, false);
  await sendKey('End', tabEls[0], { shiftKey: true }, false);
  assert.deepEqual(focused, ['two', 'three', 'two', 'three', 'one']);
  assert.deepEqual(changes, []);
});

test('clickable audit and session rows expose data-row-main and data-row-title', () => {
  const audit = read('pages/changes/audit.tsx');
  assert.match(audit, /<Button [^>]*\bdata-row-main=""[\s\S]{0,400}?<span data-row-title=""/);
  // The shared rule gives the pointer, and no control lies over the text of a row.
  assert.doesNotMatch(audit, /\bcursor-pointer\b|\binset-0\b/);
  const sessions = read('pages/sessions/view.tsx');
  assert.match(sessions, /<Button data-row-main="" data-session-id=/);
  assert.match(sessions, /<code data-row-title=""/);
});

test('a service key says copied only for a copy made just now, also after the list mounts again', async t => {
  const { ServiceKeyCopyButton } = await load('pages/people/access.tsx');
  const { COPY_RESET_MS } = await load('components/copy-id.tsx');
  const ui = await mount(t, h('div', null, [Date.now(), Date.now() - COPY_RESET_MS, 0].map((copiedAt, key) => h(ServiceKeyCopyButton, { key, value: 'synthetic-key', copiedAt }))));
  assert.deepEqual(ui.el.tags('button').map(button => button.textContent), ['Copied', 'Copy key', 'Copy key']);
});

test('one Tab key press leaves PortalTabs from any tab, and coming back lands on the open one', async t => {
  const { act } = require('./member-fixture.cjs');
  const { PortalTabs } = await load('components/portal.tsx');
  const ui = await mount(t, h(PortalTabs, { tabs: ['one', 'two', 'three'].map(id => ({ id, label: id })), active: 'two', onChange() {}, label: 'Views' }));
  const tabs = ui.el.tags('button');
  const stops = () => tabs.filter(tab => Number(tab.getAttribute('tabindex') ?? tab.tabIndex) === 0).map(tab => tab.getAttribute('data-tab'));
  assert.deepEqual(stops(), ['two']);
  await act(async () => tabs[0].emit('focusin', { target: tabs[0] }));
  assert.deepEqual(stops(), ['one']);
  await act(async () => tabs[0].emit('focusout', { target: tabs[0], relatedTarget: null }));
  assert.deepEqual(stops(), ['two']);
});

test('the page header stays above every raised control in a page, and a focused row button underlines its name', () => {
  const layer = text => Math.max(...[...text.matchAll(/\bz-(\d+)\b/g)].map(m => Number(m[1])), 0);
  const header = layer(read('components/portal.tsx').match(/<header className="([^"]*)"/)[1]);
  for (const file of files.filter(n => /^pages\/.*\.tsx$/.test(n))) {
    for (const [, classes] of read(file).matchAll(/"([^"]*\brelative z-\d+\b[^"]*)"/g)) assert.ok(layer(classes) < header, file + ': ' + classes);
  }
  assert.match(css, /& :focus-visible \[data-row-title\][^{]*\{\s*@apply underline/);
});
