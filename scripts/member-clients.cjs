const test = require('node:test');
const assert = require('node:assert/strict');
const { spawnSync } = require('node:child_process');
const { mkdirSync, mkdtempSync, readFileSync, rmSync } = require('node:fs');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { act, choose, h, load, markup, mount, openable, options } = require('./member-fixture.cjs');
const { panelHistory } = require('./portal-react.cjs');

const base = 'https://gateway.test';
const hostile = 'team/a\' "$HOME $(echo ran) `echo ran`';
const prompt = 'Hello "there" ' + hostile + ' <img onerror=1>';
const config = { client: 'gemini-cli', protocol: 'gemini', model: hostile, base, platform: 'unix' };
// The gateway's download list for the setup tool.
const manifest = { available: true, targets: ['linux/amd64', 'windows/amd64'].map(target => {
  const [os, arch] = target.split('/');
  return { os, arch, filename: `tollarch-${os}-${arch}${os === 'windows' ? '.exe' : ''}`, url: '/connect/bin/' + target };
}) };

// Run the exact copyable snippets in isolation. Only shell builtins and the
// recording functions are available; no real client or network is involved.
function shell(source, HOME = '') {
  const result = spawnSync('bash', ['-c', 'PATH=\n' + source], {
    env: { TOLLARCH_API_KEY: "test'$value", HOME }, encoding: 'utf8', timeout: 5000,
  });
  assert.equal(result.error, undefined);
  assert.equal(result.status, 0, result.stderr);
  return result;
}

test('the copied key command saves any key as text and leaves the caller shell running', async t => {
  const { keyCommand, manual } = await load('pages/tools/presets.ts');
  const home = mkdtempSync(join(tmpdir(), 'tollarch-key-'));
  t.after(() => rmSync(home, { recursive: true }));
  mkdirSync(join(home, '.gemini'));
  const script = ['mkdir() { :; }; touch() { :; }; chmod() { :; }', keyCommand(config, "test'$value"),
    'echo "SHELL_ALIVE:$GEMINI_API_KEY:$GOOGLE_GEMINI_BASE_URL"'].join('\n');
  assert.equal(shell(script, home).stdout, 'SHELL_ALIVE::\n');
  assert.equal(readFileSync(join(home, '.gemini/.env'), 'utf8'), `\nGEMINI_API_KEY=test'$value\nGOOGLE_GEMINI_BASE_URL=${base}\n`);
  assert.equal(JSON.parse(manual(config)).model.name, hostile);
});

test('Gemini payload, URL and API key survive hostile model names without shell expansion', async () => {
  const { example, gateway } = await load('pages/reference/examples.ts');
  assert.equal(gateway(base + "/x'$(echo)"), null);
  const script = 'curl() { printf "%s\\0" "$@"; }\n' + example(base, 'gemini', hostile, 'curl', prompt);
  const args = shell(script).stdout.split('\0');
  assert.ok(args.includes(base + '/v1beta/models/team/' + encodeURIComponent(hostile.slice(5)) + ':generateContent'));
  assert.ok(args.includes("x-goog-api-key: test'$value"));
  assert.doesNotMatch(script, /\?key=|&lt;|&quot;/);
  assert.deepEqual(JSON.parse(args[args.indexOf('--data') + 1]), {
    contents: [{ role: 'user', parts: [{ text: prompt }] }], generationConfig: { maxOutputTokens: 256 },
  });
  const sdk = example(base, 'gemini', hostile, 'python', prompt);
  for (const part of ['from google import genai', '"api_version": "v1beta"', '"base_url": "' + base + '"',
    'model=' + JSON.stringify(hostile), 'contents=' + JSON.stringify(prompt), '"max_output_tokens": 256',
    'os.environ["TOLLARCH_API_KEY"]']) assert.ok(sdk.includes(part), part);
});

test('assistant prompts use only the guide and client while manual setup follows the system and locale', async () => {
  const { Setup } = await load('pages/tools/manual.tsx');
  const { setPortalKey } = await load('lib/portal.ts');
  const render = (client, protocol, locale, platform = 'unix', path = 'agent') => markup(Setup, {
    config: { ...config, client, protocol, model: 'team/model', platform, os: platform === 'windows' ? 'windows' : 'linux' }, prefs: { path }, issued: { keyFor: () => undefined }, manifest: { data: manifest },
  }, locale);
  const en = render('codex', 'openai-responses', 'en', 'unix', 'manual');
  for (const part of ['https://gateway.test/v1', 'model = &quot;team/model&quot;', 'save these settings as a new file',
    '~/.codex/tollarch.config.toml', 'export TOLLARCH_API_KEY=', 'YOUR_TOLLARCH_API_KEY', 'name = &quot;Tollarch&quot;']) assert.ok(en.includes(part), part);
  assert.doesNotMatch(en, /%USERPROFILE%|\$env:/);
  assert.match(en, /Command line.*Ask an assistant.*Manual setup/s);
  const windows = render('codex', 'openai-responses', 'en', 'windows', 'manual');
  for (const part of ['%USERPROFILE%\\.codex\\tollarch.config.toml', 'Set-Content &quot;$HOME\\.codex\\tollarch.env&quot;']) assert.ok(windows.includes(part), part);
  assert.doesNotMatch(windows, /~\/\.codex|export TOLLARCH_API_KEY/);
  const zh = render('claude', 'anthropic', 'zh-CN', 'unix', 'manual');
  for (const part of ['team/model', '~/.claude/settings.json', '保留其他设置', 'YOUR_TOLLARCH_API_KEY']) assert.ok(zh.includes(part), part);
  assert.doesNotMatch(zh, /%USERPROFILE%/);
  try {
    setPortalKey('private-marker');
    const guide = base + '/connect/agent.md';
    const assistant = render('codex', 'openai-responses', 'en');
    assert.ok(assistant.includes('Follow ' + guide + ' to set up Codex with Tollarch.'));
    assert.ok(assistant.includes('Follow ' + guide + ' to remove Tollarch from Codex.'));
    const chinese = render('claude', 'anthropic', 'zh-CN');
    assert.ok(chinese.includes('请按 ' + guide + ' 的说明，为 Claude Code 配置 Tollarch。'));
    assert.ok(chinese.includes('请按 ' + guide + ' 的说明，从 Claude Code 移除 Tollarch 并恢复原有设置。'));
    for (const text of [assistant, chinese]) {
      assert.doesNotMatch(text, /private-marker|\/keys|YOUR_TOLLARCH_API_KEY|ANTHROPIC_AUTH_TOKEN|config\.toml|settings\.json/);
    }
    const manual = render('claude', 'anthropic', 'en', 'unix', 'manual');
    assert.match(manual, /Merge.*ANTHROPIC_BASE_URL.*ANTHROPIC_MODEL/s);
    assert.doesNotMatch(manual, /Get connect code|private-marker/);
  } finally { setPortalKey(''); }
});

async function manualSetup(t, { client = 'codex', os = 'linux', existing = false, issue, recent, usage, ids = ['code'] } = {}) {
  const { default: Tools } = await load('pages/tools.tsx');
  const answers = {
    '/portal/api/me': { public_url: base },
    '/portal/api/models': { models: ids.map(id => ({ id, availability: 'ready', client_protocols: ['openai-responses', 'anthropic'] })) },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/usage?n=20': { recent: [] },
    '/portal/api/keys': { keys: existing ? [{ id: 'first' }] : [] },
    '/connect/bin/manifest.json': manifest,
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=' + client + '&os=' + os }), {
    api: (path, { method }) => {
      if (method === 'POST') {
        assert.equal(path, '/portal/api/keys');
        return issue ? issue() : Response.json({ key: 'manual-marker' }, { status: 201 });
      }
      if (path.startsWith('/portal/api/usage?n=20')) return usage ? usage() : Response.json({ recent: recent ?? [] });
      return Response.json(answers[path]);
    },
  });
  await ui.click('Manual setup');
  return ui;
}

test('manual setup explains the existing key and how to start and stop verification', async t => {
  const ui = await manualSetup(t, { client: 'claude', existing: true });
  const checks = () => ui.calls.filter(c => c.url.endsWith('/usage?n=20&key=first'));
  const timers = new Set();
  ui.win.setTimeout = (_, delay) => { timers.add(delay); return delay; };
  ui.win.clearTimeout = delay => timers.delete(delay);
  assert.match(ui.el.textContent, /Replace YOUR_TOLLARCH_API_KEY with your saved key.*ANTHROPIC_AUTH_TOKEN/s);
  assert.doesNotMatch(ui.el.textContent, /already have a ready key/);
  const intro = /Start checking, then send a message from Claude Code using code.*within seconds/;
  assert.match(ui.el.textContent, intro);
  assert.equal(checks().length, 0);
  await ui.click('Start checking');
  assert.doesNotMatch(ui.el.textContent, intro);
  assert.match(ui.el.textContent, /Checking for up to 10 minutes/);
  assert.equal(checks().length, 1);
  assert.ok(timers.has(4000));
  await ui.click('Stop');
  assert.equal(timers.size, 0);
  assert.match(ui.el.textContent, intro);
  assert.equal(checks().length, 1);
});

test('manual Codex setup keeps the same key through a failed copy, and copies TOML separately', async t => {
  for (const existing of [false, true]) {
    for (const clipboard of ['granted', 'denied', 'unavailable']) {
      await t.test((existing ? 'additional' : 'first') + ' key, clipboard ' + clipboard, async t => {
        const os = existing ? 'windows' : 'linux';
        const ui = await manualSetup(t, { existing, os });
        const granted = navigator.clipboard;
        if (clipboard === 'denied') navigator.clipboard = { writeText: async () => { throw new Error('denied'); } };
        if (clipboard === 'unavailable') delete navigator.clipboard;
        const create = () => ui.el.by('data-testid', 'tools-one-click-setup');
        const checking = () => ui.calls.some(c => c.url.endsWith('/usage?n=20'));
        const marker = 'manual-marker';
        await create().click();
        assert.ok(ui.el.textContent.includes(marker));
        assert.ok(!create() || create().disabled);
        assert.equal(checking(), false);
        if (clipboard !== 'granted') {
          assert.equal(ui.copies.length, 0);
          assert.match(ui.el.textContent, /could not copy/i);
          assert.doesNotMatch(ui.el.textContent, /copied/i);
          navigator.clipboard = granted;
          await ui.click('Retry copy');
        }
        assert.equal(ui.copies.length, 1);
        assert.match(ui.copies[0], existing ? /Set-Content "\$HOME\\\.codex\\tollarch\.env" 'manual-marker'$/ : /'manual-marker' > ~\/\.codex\/tollarch\.env/);
        assert.equal(ui.calls.filter(c => c.method === 'POST').length, 1);
        assert.equal(checking(), false);
        assert.doesNotMatch(ui.el.textContent, /could not copy/i);
        await ui.click(existing ? 'Copy %USERPROFILE%\\.codex\\tollarch.config.toml' : 'Copy ~/.codex/tollarch.config.toml');
        assert.match(ui.copies[1], /^model = "code"\n.*\[model_providers\.tollarch\.auth\]/s);
        assert.doesNotMatch(ui.copies[1], /manual-marker|export |\$env:/);
        assert.equal(checking(), true);
        assert.ok(!JSON.stringify([ui.writes, ui.calls, ui.win.location.href, ui.el.all(() => true).map(n => [...n.attrs])]).includes(marker));
        if (clipboard === 'granted') await ui.click('I saved it, hide the key');
        if (clipboard === 'denied') await ui.click('Ask an assistant');
        if (clipboard === 'unavailable') await act(async () => ui.win.dispatchEvent(new Event('pagehide')));
        assert.ok(!ui.el.textContent.includes(marker));
      });
    }
  }
});

test('manual setup ignores late issuance and can clear the reveal while the clipboard is pending', async t => {
  const delayed = Promise.withResolvers();
  let attempt = 0;
  const ui = await manualSetup(t, { client: 'claude', issue: () => ++attempt === 1 ? delayed.promise : Response.json({ key: 'late-marker' }, { status: 201 }) });
  const create = () => ui.el.by('data-testid', 'tools-one-click-setup');
  await create().click();
  assert.ok(create().disabled);
  await act(async () => {
    ui.win.dispatchEvent(new Event('pagehide'));
    delayed.resolve(Response.json({ key: 'late-marker' }, { status: 201 }));
  });
  assert.ok(!ui.el.textContent.includes('late-marker'));
  assert.equal(ui.copies.length, 0);
  const pending = Promise.withResolvers();
  navigator.clipboard.writeText = () => pending.promise;
  await create().click();
  assert.ok(ui.el.textContent.includes('late-marker'));
  await ui.click('I saved it, hide the key');
  await act(async () => pending.resolve());
  assert.ok(!ui.el.textContent.includes('late-marker'));
  assert.doesNotMatch(ui.el.textContent, /copied/i);
  assert.ok(!ui.calls.some(c => c.url.endsWith('/usage?n=20')));
});

test('manual setup retries inline credentials without replacing the key or verifying a failed write', async t => {
  const ui = await manualSetup(t, { client: 'claude' });
  const granted = navigator.clipboard;
  delete navigator.clipboard;
  await ui.el.by('data-testid', 'tools-one-click-setup').click();
  assert.match(ui.el.textContent, /could not copy/i);
  assert.ok(!ui.calls.some(c => c.url.endsWith('/usage?n=20')));
  navigator.clipboard = granted;
  await ui.click('Retry copy');
  assert.equal(JSON.parse(ui.copies[0]).env.ANTHROPIC_AUTH_TOKEN, 'manual-marker');
  assert.equal(ui.calls.filter(c => c.method === 'POST').length, 1);
  assert.ok(ui.calls.some(c => c.url.endsWith('/usage?n=20')));
  // Another system keeps the key, so the next copy has it as well.
  await ui.click('Windows');
  await ui.click('Copy %USERPROFILE%\\.claude\\settings.json');
  assert.equal(JSON.parse(ui.copies.at(-1)).env.ANTHROPIC_AUTH_TOKEN, 'manual-marker');
});

test('a new key, copied or not, survives another system, model, way and client', async t => {
  const ui = await manualSetup(t, { client: 'claude', ids: ['one', 'two'] });
  const granted = navigator.clipboard;
  delete navigator.clipboard;
  const create = () => ui.el.by('data-testid', 'tools-one-click-setup');
  await create().click();
  const kept = step => {
    assert.ok(ui.el.textContent.includes('manual-marker'), step);
    assert.equal(create(), undefined, 'no second key: ' + step);
  };
  await ui.click('Windows');
  kept('system');
  await choose(ui, 'Default model', 'two');
  kept('model');
  await ui.click('Ask an assistant');
  assert.ok(!ui.el.textContent.includes('manual-marker'), 'the prompt never shows a key');
  await ui.click('Manual setup');
  kept('way');
  await ui.el.by('data-client-pick', 'codex').click();
  await ui.click('Manual setup');
  assert.ok(!ui.el.textContent.includes('manual-marker'), 'a key belongs to one client');
  await ui.el.by('data-client-pick', 'claude').click();
  kept('client');
  navigator.clipboard = granted;
  await ui.click('Copy %USERPROFILE%\\.claude\\settings.json');
  const { env } = JSON.parse(ui.copies[0]);
  assert.deepEqual([env.ANTHROPIC_AUTH_TOKEN, env.ANTHROPIC_MODEL], ['manual-marker', 'two']);
  assert.equal(ui.calls.filter(c => c.method === 'POST').length, 1);
  // A copied key stays too: the template without it would replace it on the clipboard.
  await ui.click('Linux');
  kept('system after the copy');
});

test('a key that could not be created is reported for the client that asked', async t => {
  const first = Promise.withResolvers();
  const ui = await manualSetup(t, { client: 'claude', issue: () => first.promise });
  const create = () => ui.el.by('data-testid', 'tools-one-click-setup');
  const failure = /Could not create/i;
  const label = create().textContent;
  await create().click();
  const busy = create().textContent;
  assert.notEqual(busy, label);
  await ui.el.by('data-client-pick', 'codex').click();
  await ui.click('Manual setup');
  assert.notEqual(create().textContent, busy);
  await act(async () => first.resolve(Response.json({ error: { message: 'no' } }, { status: 500 })));
  assert.doesNotMatch(ui.el.textContent, failure);
  assert.equal(create().disabled, false);
  await ui.el.by('data-client-pick', 'claude').click();
  assert.match(ui.el.textContent, failure);
});

test('a key that arrives after a change is shown for the new choice and copied on request only', async t => {
  const delayed = Promise.withResolvers();
  const ui = await manualSetup(t, { client: 'claude', issue: () => delayed.promise });
  await ui.el.by('data-testid', 'tools-one-click-setup').click();
  await ui.click('Windows');
  await act(async () => delayed.resolve(Response.json({ key: 'manual-marker' }, { status: 201 })));
  assert.ok(ui.el.textContent.includes('manual-marker'));
  assert.equal(ui.copies.length, 0, 'the settings of the earlier system are not copied');
  await ui.click('Copy %USERPROFILE%\\.claude\\settings.json');
  assert.equal(JSON.parse(ui.copies[0]).env.ANTHROPIC_AUTH_TOKEN, 'manual-marker');
});

test('tool status uses successful client calls and never displays key data', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const models = [
    { id: 'native', availability: 'ready', claude_code: true, client_protocols: ['anthropic'] },
    { id: 'code', availability: 'ready', client_protocols: ['openai-responses'] },
    { id: 'broken', availability: 'failed', client_protocols: ['gemini'] },
  ];
  const recent = [{ status: 'ok', capability: 'model:native', client: 'claude-code' },
    { status: 'denied', capability: 'model:code', client: 'codex' }];
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models },
    '/portal/api/usage?n=50': { recent }, '/portal/api/keys': { keys: [{ id: 'active', name: 'Laptop', prefix: 'private-prefix', key: 'private-key' }] },
    '/connect/bin/manifest.json': manifest,
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools' }), { api: path => Response.json(answers[path]) });
  // Without the shell each reader fetches its own profile; in the shell the session cache answers them all.
  assert.deepEqual([...new Set(ui.calls.map(c => c.url.split('.invalid')[1]))].sort(), Object.keys(answers).sort());
  assert.match(ui.el.textContent, /Choose a client.*Set up Claude Code.*https:\/\/gateway.test/s);
  assert.doesNotMatch(ui.el.textContent, /Personal keyReady|Replace YOUR_TOLLARCH_API_KEY/);
  assert.doesNotMatch(ui.el.textContent, /private-|broken/);
  const client = id => ui.el.by('data-client-pick', id);
  // Only a client with a successful call is marked; a denied call does not count.
  assert.match(client('claude').textContent, /Used before/);
  assert.doesNotMatch(client('claude').textContent, /Connected/);
  assert.doesNotMatch(client('codex').textContent, /Used before|Connected/);
  assert.equal(client('gemini-cli').getAttribute('data-compatible'), 'false');
  await client('gemini-cli').click();
  assert.match(ui.el.textContent, /Google Gemini.*Ask your administrator/);
  assert.doesNotMatch(ui.el.textContent, /Get connect code/);
  await client('codex').click();
  assert.match(ui.el.textContent, /Set up Codex/);
  // The tool comes first: one command, and a link to install it. Nothing else about the tool is repeated here.
  assert.match(ui.el.textContent, /tollarch setup codex --base 'https:\/\/gateway\.test' --model 'code'.*not installed yet\? Install it first/s);
  assert.doesNotMatch(ui.el.textContent, /connect\.sh|--install-only|tollarch (status|update|usage)|connect code/i);
  assert.equal(ui.find('a', n => n.textContent === 'Install it first').getAttribute('href'), '/cli?client=codex&model=code&os=linux');
  assert.equal(ui.el.tags('a').filter(n => n.getAttribute('href') === '/usage').length, 1);
});

test('switching clients preserves each compatible model and platform independently', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const models = ['one', 'two'].map(id => ({ id, availability: 'ready', client_protocols: ['gemini'] }));
  models.push({ id: 'chat', availability: 'ready', client_protocols: ['openai-chat'] });
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] }, '/connect/bin/manifest.json': manifest,
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=gemini-cli' }), { api: path => Response.json(answers[path]) });
  const pick = id => ui.el.by('data-client-pick', id).click();
  const change = (field, value) => choose(ui, field, value);
  assert.match(ui.el.textContent, /tollarch setup gemini-cli --base 'https:\/\/gateway\.test' --model 'one'/);
  await ui.click('Manual setup');
  assert.match(ui.el.textContent, /"name": "one"/);
  assert.deepEqual(options(ui, 'Default model').map(n => n.getAttribute('data-option')), ['one', 'two']);
  await change('Default model', 'two');
  await ui.click('Windows');
  assert.match(ui.el.textContent, /Add-Content.*GOOGLE_GEMINI_BASE_URL.*"name": "two"/s);
  await pick('cursor');
  assert.equal(ui.el.by('aria-label', 'System'), undefined, 'the settings of Cursor are the same on every system');
  assert.match(ui.el.textContent, /Override OpenAI Base URL: https:\/\/gateway.test\/v1.*Model: chat/s);
  await pick('gemini-cli');
  assert.match(ui.el.textContent, /Add-Content.*GOOGLE_GEMINI_BASE_URL.*"name": "two"/s);
  // Raw API examples live in the API reference only; old links still reach them.
  assert.equal(ui.el.by('data-client-pick', 'curl'), undefined);
  await ui.render(h(Tools, { hash: '#connect-tools?client=curl', key: 'api' }));
  assert.match(ui.el.textContent, /Example request.*curl -q 'https:\/\/gateway.test\/v1beta/s);
  models.splice(0, models.length, { id: 'new', availability: 'ready', client_protocols: ['future'] });
  await ui.render(h(Tools, { hash: '#connect-tools', key: 'next' }));
  assert.match(ui.el.textContent, /No models are available.*Ask your administrator/);
  assert.equal(ui.el.tags('pre').length, 0);
});

test('client setup preserves fixed names and never substitutes for a missing or incompatible explicit model', async () => {
  const { settings, manual } = await load('pages/tools/presets.ts');
  const models = [{ id: 'native', protocols: ['anthropic'], claude: true }];
  const prefs = { model: 'tollarch/coding' };
  assert.equal(settings('claude', models, prefs, 'unix', base), null);
  const backup = { id: prefs.model, protocols: ['anthropic'], claude: false };
  const choices = [...models, backup, { id: 'code', protocols: ['openai-responses'], claude: false }];
  assert.equal(settings('codex', choices, prefs, 'unix', base), null);
  const selection = settings('claude', choices, prefs, 'unix', base);
  assert.equal(selection.config.model, prefs.model);
  assert.equal(JSON.parse(manual(selection.config)).env.ANTHROPIC_MODEL, prefs.model);
  assert.equal(settings('claude', models, { model: '' }, 'unix', base).config.model, 'native');
});

test('reordered model snapshots retain manual selections and require a new choice for obsolete models', async t => {
  const { ClientSetup } = await load('pages/tools.tsx');
  const { availableModels } = await load('pages/reference/examples.ts');
  const rows = ['one', 'two', 'three'].map(id => ({ id, availability: 'ready', client_protocols: ['gemini'] }));
  rows.push({ id: 'chat', availability: 'ready', client_protocols: ['openai-chat'] });
  const page = models => h(ClientSetup, { base, hash: '#connect-tools?client=gemini-cli', models: availableModels(models) });
  const ui = await mount(t, page(rows), { api: path => Response.json(path === '/connect/bin/manifest.json' ? manifest : { recent: [] }) });
  const change = (label, value) => choose(ui, label, value);
  await ui.click('Manual setup');
  await change('Default model', 'two');
  await ui.click('Windows');
  await ui.el.by('data-client-pick', 'cursor').click();
  assert.equal(ui.el.by('data-option', 'chat').getAttribute('aria-selected'), 'true');
  assert.equal(ui.el.all(n => n.textContent === 'Ask an assistant').length, 0); // tollarch cannot write its settings
  await ui.el.by('data-client-pick', 'opencode').click();
  assert.equal(ui.el.by('data-option', 'chat').getAttribute('aria-selected'), 'true');
  await ui.click('Manual setup');
  assert.equal(ui.find('button', n => n.textContent === 'Linux').getAttribute('aria-checked'), 'true');
  await ui.click('Ask an assistant');
  assert.equal(ui.el.by('aria-label', 'System'), undefined);
  const guide = base + '/connect/agent.md';
  const setup = 'Follow ' + guide + ' to set up OpenCode with Tollarch. Use these options with tollarch setup: --model chat';
  const undo = 'Follow ' + guide + ' to remove Tollarch from OpenCode.';
  await ui.click('Copy Instructions (no key included)');
  await ui.click('Copy To undo it later');
  assert.deepEqual(ui.copies, [setup, undo]);
  await ui.el.by('data-client-pick', 'gemini-cli').click();
  await ui.render(page([...rows].reverse()));
  assert.equal(ui.find('button', n => n.textContent === 'Windows').getAttribute('aria-checked'), 'true');
  assert.match(ui.el.textContent, /Add-Content.*GOOGLE_GEMINI_BASE_URL.*"name": "two"/s);
  await ui.render(page(rows.filter(row => row.id !== 'two')));
  assert.match(ui.el.textContent, /two is unavailable for Gemini CLI/);
  assert.doesNotMatch(ui.el.textContent, /GOOGLE_GEMINI_BASE_URL|"name": "two"/);
  assert.deepEqual(options(ui, 'Default model').map(n => n.getAttribute('data-option')), ['one', 'three']);
  await change('Default model', 'one');
  assert.match(ui.el.textContent, /Add-Content.*GOOGLE_GEMINI_BASE_URL.*"name": "one"/s);
  assert.doesNotMatch(ui.el.textContent, /"name": "two"/);
  await ui.el.by('data-client-pick', 'opencode').click();
  assert.equal(ui.el.by('data-option', 'chat').getAttribute('aria-selected'), 'true');
  assert.ok(ui.el.textContent.includes(setup));
  assert.ok(ui.el.textContent.includes(undo));
});

test('the MCP and skills tab appears only when the installation serves an available one', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const tool = { id: 'mcp:docs', kind: 'mcp', name: 'Docs', plugin: 'mcp-docs', entitled: true, available: true, tools: [] };
  for (const [hub, capabilities, shown] of [
    [false, [tool], false], [true, [], false], [true, [{ kind: 'model', id: 'model:x' }], false], [true, [tool], true],
  ]) {
    await t.test(JSON.stringify({ hub, shown, capabilities: capabilities.length }), async t => {
      const answers = {
        '/portal/api/me': { principal: { user: 'bob' }, public_url: base, capability_hub: hub, capabilities },
        '/portal/api/models': { models: [] }, '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] },
      };
      const ui = await mount(t, h(Tools, { hash: '#member-connect?tab=mcp' }), { api: path => Response.json(answers[path]) });
      const tabs = ui.el.all(n => n.getAttribute('role') === 'tab').map(n => n.textContent);
      assert.equal(tabs.includes('MCP & skills'), shown, tabs.join(', '));
      assert.equal(ui.el.textContent.includes('Tools and skills'), shown);
    });
  }
});

test('installing and coming back keeps the client, model, tiers and system', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const { default: Cli } = await load('pages/cli.tsx');
  const models = ['one', 'two', 'three'].map(id => ({ id, availability: 'ready', client_protocols: ['anthropic'] }));
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] }, '/connect/bin/manifest.json': manifest,
  };
  const ui = await mount(t, h(Tools, { hash: '#member-connect?client=claude' }), { api: path => Response.json(answers[path]) });
  await choose(ui, 'Default model', 'two');
  await choose(ui, 'Opus (reasoning)', 'three');
  await ui.click('Windows');
  const command = ui.find('code', n => n.textContent.startsWith('tollarch setup')).textContent;
  assert.match(command, /--model 'two'.*--opus-model 'three'/s);
  const saved = [];
  window.history = { replaceState: (_state, _title, path) => saved.push(path) };
  const install = ui.find('a', n => n.textContent === 'Install it first');
  await install.click();
  const href = install.getAttribute('href');
  assert.equal(saved[0], href.replace('/cli', '/connect/tools'));

  await ui.render(h(Cli, { hash: '#cli' + href.slice(4), title: 'Command line', key: 'cli' }));
  assert.match(ui.el.textContent, /irm https:\/\/gateway\.test\/install\.ps1 \| iex/);
  const back = ui.find('a', n => n.textContent === 'Back to Client setup').getAttribute('href');
  await ui.render(h(Tools, { hash: '#member-connect' + back.slice('/connect/tools'.length), key: 'back' }));
  assert.equal(ui.find('code', n => n.textContent.startsWith('tollarch setup')).textContent, command);
});

test('the command line page says what tollarch is and installs it with one line', async t => {
  const { default: Cli } = await load('pages/cli.tsx');
  const { default: Tools } = await load('pages/tools.tsx');
  let list = { ...manifest, version: 'v1.2.3' };
  let keys = { keys: [], cli_computers: 0 };
  const answers = { '/portal/api/me': { public_url: 'http://gateway.test' } };
  const ui = await mount(t, h(Cli, { hash: '#cli', title: 'Command line' }), {
    api: path => Response.json(path.endsWith('manifest.json') ? list : path === '/portal/api/keys' ? keys : answers[path] ?? { recent: [], models: [], keys: [] }),
  });
  const show = key => ui.render(h(Cli, { hash: '#cli', title: 'Command line', key }));
  const code = text => ui.el.tags('code').some(n => n.textContent === text);
  const primary = () => ui.el.all(n => n.getAttribute('data-variant') === 'default' && n.getAttribute('data-slot') === 'button');
  // The introduction comes first, then the systems directly above the line they change.
  assert.match(ui.el.textContent, /Connect your coding tools.*Works with Claude Code, Codex.*Backs up.*macOSLinuxWindowscurl -fsS/s);
  assert.match(ui.el.textContent, /HTTP leaves your key visible/);
  assert.ok(code('curl -fsS http://gateway.test/install.sh | sh -s -- --allow-http'));
  const systems = ui.el.by('aria-label', 'System');
  assert.deepEqual(systems.tags('button').map(n => [n.textContent, n.getAttribute('aria-checked')]), [['macOS', 'false'], ['Linux', 'true'], ['Windows', 'false']]);
  assert.equal(systems.parentNode.children[1].tags('code')[0].textContent, 'curl -fsS http://gateway.test/install.sh | sh -s -- --allow-http');
  assert.deepEqual(primary().map(n => n.getAttribute('aria-label')), ['Copy Install command']);
  // One way to install. The download is behind a button.
  assert.equal(ui.el.all(n => n.getAttribute('download')).length, 0);
  assert.doesNotMatch(ui.el.textContent, /install -m 0755|connect\.sh|--install-only|Signed in on/);
  ui.find('button', n => n.textContent === 'Other ways to install');

  // A selected command shows its example.
  const terminal = () => ui.el.by('data-testid', 'cli-terminal').textContent;
  assert.match(terminal(), /tollarch status.*Gateway: http:\/\/gateway\.test\n/s);
  assert.deepEqual(terminal().split('\n').slice(-3), [
    'Spending limits:',
    '  Stops first: Monthly limit (Personal) — 213.80 CNY left of 300.00 CNY (Resets 2027-01-01 00:00 UTC)',
    '  - Monthly limit (Personal): 213.80 CNY left · 86.20 CNY of 300.00 CNY used · Resets 2027-01-01 00:00 UTC',
  ]);
  await ui.find('button', n => n.textContent.startsWith('tollarch models')).click();
  assert.match(terminal(), /tollarch models.*Input \/ output per 1M/s);
  assert.doesNotMatch(terminal(), /Spending limits/);
  assert.ok(code('tollarch setup claude --allow-http'));
  await choose(ui, 'Client', 'codex');
  assert.ok(code('tollarch setup codex --allow-http'));
  assert.ok(code('tollarch update --allow-http'));
  assert.match(ui.el.textContent, /This gateway offers v1\.2\.3/);
  assert.match(ui.el.textContent, /usually ~\/\.bashrc.*Added by the tollarch installer/);

  await ui.click('Windows');
  assert.ok(code('& ([scriptblock]::Create((irm http://gateway.test/install.ps1))) -AllowHttp'));
  await ui.click('macOS');
  assert.match(ui.el.textContent, /does not offer tollarch for macOS/);
  assert.equal(primary().length, 0);
  await ui.click('Linux');
  assert.equal(primary().length, 1);

  // With a sign-in the commands come first. An unknown count claims nothing.
  keys = { keys: [], cli_computers: 1 };
  await show('one');
  assert.match(ui.el.textContent, /What you can do.*Signed in on 1 computer.*tollarch status.*Install on another computer.*curl -fsS/s);
  assert.doesNotMatch(ui.el.textContent, /Connect your coding tools/);
  assert.equal(ui.find('a', n => n.textContent === 'View the keys').getAttribute('href'), '/keys?q=-tollarch');
  keys = { keys: [], cli_computers: 3 };
  await show('three');
  assert.match(ui.el.textContent, /Signed in on 3 computers/);
  for (const [name, answer] of [['absent', { keys: [] }], ['malformed', { keys: [], cli_computers: 'x' }]]) {
    keys = answer;
    await show(name);
    assert.match(ui.el.textContent, /Connect your coding tools/, name);
    assert.doesNotMatch(ui.el.textContent, /Signed in on/, name);
  }

  list = { available: false, targets: [] };
  await show('none');
  assert.equal(ui.el.all(n => n.getAttribute('aria-label') === 'System').length, 0);
  assert.match(ui.el.textContent, /This gateway does not offer tollarch\./);
  const other = ui.find('a', n => n.textContent === 'Set up a client another way');
  assert.equal(other.getAttribute('href'), '/connect/tools?client=claude&os=linux');
  answers['/portal/api/models'] = { models: [{ id: 'one', availability: 'ready', client_protocols: ['anthropic'] }] };
  await ui.render(h(Tools, { hash: '#member-connect?client=claude&os=linux', key: 'tools' }));
  assert.match(ui.el.textContent, /Create key & copy ready config/);
});

test('Client setup keeps keyboard focus and only offers available methods under Change', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'one', availability: 'ready', client_protocols: ['anthropic', 'openai-chat'] }] },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] }, '/connect/bin/manifest.json': manifest,
  };
  const ui = await mount(t, h(Tools, { hash: '#member-connect?client=claude' }), { api: path => Response.json(answers[path]) });
  const systems = () => ui.el.by('aria-label', 'System');
  const first = systems();
  const choices = ui.el.tags('details').find(item => item.tags('summary')[0]?.textContent.includes('Change'));
  assert.ok(choices);
  assert.equal(choices.by('aria-label', 'System'), first);
  assert.match(ui.find('code', n => n.textContent.startsWith('tollarch setup')).textContent, /^tollarch setup claude/);
  await ui.click('Windows');
  // The same element: a new one would lose the focus of the keyboard.
  assert.equal(systems(), first);
  await ui.click('macOS');
  assert.equal(systems(), first);
  assert.match(ui.el.textContent, /Create key & copy ready config/);
  assert.doesNotMatch(ui.el.textContent, /Command line|Ask an assistant|does not offer tollarch for this system/);
  assert.equal(ui.el.all(n => n.getAttribute('aria-label') === 'System').length, 1);
  await ui.click('Linux');
  assert.equal(systems(), first);
  await ui.click('Command line');
  assert.match(ui.el.textContent, /tollarch setup claude/);
  await ui.el.by('data-client-pick', 'cursor').click();
  assert.doesNotMatch(ui.el.textContent, /Command line|Ask an assistant/);
  assert.equal(systems(), undefined);
});

async function mountSetupHistory(t, models) {
  const { default: Tools } = await load('pages/tools.tsx');
  const answers = {
    '/portal/api/me': { principal: { user: 'bob' }, public_url: base }, '/portal/api/models': { models },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] }, '/connect/bin/manifest.json': manifest,
  };
  const ui = await mount(t, null, { api: path => Response.json(answers[path]) });
  const entries = [];
  const visit = path => { window.location = new URL(path, window.location); };
  window.history = {
    replaceState: (_, title, path) => visit(path),
    pushState: (_, title, path) => { entries.push(window.location.href); visit(path); },
  };
  const render = key => ui.render(h(Tools, { hash: '#member-connect' + window.location.search, key }));
  return { ui, visit, render, back: () => visit(entries.pop()) };
}

test('setup tabs retain the chosen public ID and compatible API format through reload and Back', async t => {
  const models = ['direct', 'tollarch/fast'].map(id => ({
    id, availability: 'ready', client_protocols: ['openai-chat', 'gemini'],
  }));
  const { ui, visit, render, back } = await mountSetupHistory(t, models);
  visit('/connect/tools?client=gemini-cli&model=tollarch%2Ffast');
  await render();
  await ui.click('API reference');
  assert.equal(window.location.searchParams.get('model'), 'tollarch/fast');
  assert.equal(window.location.searchParams.get('tab'), 'api');
  await render();
  const source = () => ui.find('pre').textContent;
  assert.match(source(), /\/v1beta\/models\/tollarch\/fast:generateContent/);
  await ui.click('Python');
  assert.match(source(), /model="tollarch\/fast"/);
  await ui.click('PowerShell');
  assert.match(source(), /\/v1beta\/models\/tollarch\/fast:generateContent/);
  await choose(ui, 'API format', 'openai-chat');
  await choose(ui, 'Model', 'direct');
  assert.match(source(), /"model": "direct"/);
  await ui.click('Client wizard');
  await render();
  assert.equal(window.location.searchParams.get('model'), 'direct');
  assert.equal(window.location.searchParams.get('client'), 'opencode');
  await choose(ui, 'Default model', 'tollarch/fast');
  await render('reload');
  assert.equal(window.location.searchParams.get('model'), 'tollarch/fast');
  back();
  await render('reload');
  assert.match(source(), /"model": "direct"/);
  back();
  await render('reload');
  assert.match(ui.el.textContent, /--model 'tollarch\/fast'/);
});

test('a missing explicit model never generates an example until a new model is chosen', async t => {
  const { default: Reference } = await load('pages/reference.tsx');
  const models = ['direct', 'team/old'].map(id => ({
    id, availability: id === 'direct' ? 'ready' : 'failed', client_protocols: ['openai-chat', 'gemini'],
  }));
  const answers = {
    '/portal/api/me': { principal: { user: 'bob' }, public_url: base }, '/portal/api/models': { models },
  };
  const ui = await mount(t, h(Reference, { hash: '#member-api?model=team%2Fold&protocol=gemini' }), { api: path => Response.json(answers[path]) });
  assert.match(ui.el.textContent, /team\/old/);
  assert.equal(ui.el.tags('pre').length, 0);
  assert.deepEqual(options(ui, 'Model').map(n => n.getAttribute('data-option')), ['direct']);
  await choose(ui, 'Model', 'direct');
  assert.match(ui.find('pre').textContent, /\/v1beta\/models\/direct:generateContent/);
});

test('new clients follow the replacement model while saved choices and unavailable URLs stay independent', async t => {
  const models = ['team/first', 'team/new'].map(id => ({
    id, availability: 'ready', client_protocols: ['anthropic', 'openai-responses'],
  }));
  const { ui, visit, render, back } = await mountSetupHistory(t, models);
  const pick = id => ui.el.by('data-client-pick', id).click();
  const check = (client, model, protocol) => {
    const query = window.location.searchParams;
    assert.deepEqual(['client', 'model', 'protocol'].map(key => query.get(key)), [client, model, protocol]);
  };
  visit('/connect/tools?client=claude&model=team%2Fold');
  await render();
  await choose(ui, 'Default model', 'team/new');
  await pick('codex');
  assert.match(ui.el.textContent, /setup codex .*--model 'team\/new'/s);
  check('codex', 'team/new', 'openai-responses');
  await choose(ui, 'Default model', 'team/first');
  await pick('claude');
  check('claude', 'team/new', 'anthropic');
  await pick('codex');
  check('codex', 'team/first', 'openai-responses');
  await ui.click('API reference');
  await render();
  assert.match(ui.find('pre').textContent, /\/v1\/responses.*"model": "team\/first"/s);
  back();
  await render();
  assert.match(ui.el.textContent, /setup codex .*--model 'team\/first'/s);

  visit('/connect/tools?client=claude&model=team%2Fold');
  await render('reload');
  await pick('codex');
  assert.match(ui.el.textContent, /team\/old is unavailable for Codex/);
  check('codex', 'team/old', 'openai-responses');
  await ui.click('API reference');
  await render('reload');
  assert.equal(ui.el.tags('pre').length, 0);
  back();
  await render('reload');
  assert.match(ui.el.textContent, /team\/old is unavailable for Codex/);
});

test('Client setup offers one copy action and describes the actual key in each manual state', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  for (const exists of [false, true]) await t.test(exists ? 'existing key' : 'no key yet', async t => {
    const answers = {
      '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
      '/portal/api/usage?n=50': { recent: [] }, '/portal/api/usage?n=20': { recent: [] },
      '/portal/api/keys': { keys: exists ? [{ id: 'previous' }] : [] },
      '/connect/bin/manifest.json': { available: false, targets: [] },
    };
    const ui = await mount(t, h(Tools, { hash: '#member-connect?client=claude&path=tool' }), {
      api: (path, { method }) => method === 'POST' ? Response.json({ key: 'fresh-example' }, { status: 201 }) : Response.json(answers[path]),
    });
    const primary = () => ui.el.all(n => n.getAttribute('data-variant') === 'default' && n.getAttribute('data-slot') === 'button');
    assert.doesNotMatch(ui.el.textContent, /Command line|Ask an assistant|already have a ready key|Personal keyReady/);
    assert.equal(ui.el.tags('a').filter(n => n.getAttribute('href') === '/keys').length, 0);
    assert.match(ui.el.textContent, /Choose a client.*Set up Claude Code.*Change.*Verify setup/s);
    assert.equal(primary().length, 1);
    const create = ui.el.by('data-testid', 'tools-one-click-setup');
    if (exists) {
      assert.match(ui.el.textContent, /Replace YOUR_TOLLARCH_API_KEY/);
      assert.match(ui.el.textContent, /Copy the template below/);
      assert.equal(primary()[0].textContent, 'Copy');
      assert.ok(ui.el.tags('details').some(d => d.textContent.includes('Lost your key?') && d.by('data-testid', 'tools-one-click-setup') === create));
      await primary()[0].click();
      assert.equal(JSON.parse(ui.copies[0]).env.ANTHROPIC_AUTH_TOKEN, 'YOUR_TOLLARCH_API_KEY');
      assert.equal(ui.calls.filter(c => c.method === 'POST').length, 0);
    } else {
      assert.equal(primary()[0], create);
      assert.match(ui.el.textContent, /The copy includes your new key/);
      assert.equal(ui.el.tags('button').filter(n => n.getAttribute('aria-label')?.startsWith('Copy ')).length, 0);
      assert.doesNotMatch(ui.el.textContent, /Replace YOUR_TOLLARCH_API_KEY/);
    }
    await create.click();
    assert.equal(JSON.parse(ui.copies.at(-1)).env.ANTHROPIC_AUTH_TOKEN, 'fresh-example');
    assert.doesNotMatch(ui.el.textContent, /YOUR_TOLLARCH_API_KEY|placeholder|Create new key/);
    assert.match(ui.el.textContent, /Copied the configuration with the key/);
    assert.ok(primary().length <= 1);
  });
});

test('manual setup waits for the first usage read before inviting a message', async t => {
  const first = Promise.withResolvers();
  const ui = await manualSetup(t, {
    client: 'claude', issue: () => Response.json({ key: 'test-key', meta: { id: 'issued' } }, { status: 201 }),
    usage: () => first.promise,
  });
  await ui.el.by('data-testid', 'tools-one-click-setup').click();
  assert.ok(ui.calls.some(c => c.url.endsWith('/usage?n=20&key=issued')));
  assert.doesNotMatch(ui.el.textContent, /Send a short request/);
  assert.match(ui.el.textContent, /Wait here before sending/);
  await act(async () => first.resolve(Response.json({ recent: [] })));
  assert.match(ui.el.textContent, /Send a short request/);
});

test('manual setup verifies only the issued key and follows a pending request to completion', async t => {
  const key = 'synthetic-copy-marker';
  const row = { time: new Date().toISOString(), client: 'claude-code', capability: 'model:code', status: 'ok' };
  const first = { ...row, request_id: 'first&one', key_id: 'issued', status: 'pending' };
  const ui = await manualSetup(t, {
    client: 'claude', existing: false,
    issue: () => Response.json({ key, meta: { id: 'issued' } }, { status: 201 }),
    recent: [{ ...row, request_id: 'unrelated', key_id: 'other' }, first],
  });
  const timers = new Map();
  ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
  ui.win.clearTimeout = ms => timers.delete(ms);
  const links = () => ui.el.tags('a').map(a => a.getAttribute('href')).filter(href => href?.startsWith('/usage'));
  await ui.el.by('data-testid', 'tools-one-click-setup').click();
  assert.equal(JSON.parse(ui.copies[0]).env.ANTHROPIC_AUTH_TOKEN, key);
  assert.deepEqual(links(), ['/usage?key=issued']);
  assert.ok(timers.has(4000));
  first.status = 'ok';
  await act(timers.get(4000));
  assert.deepEqual(links(), ['/usage?key=issued', '/usage?record=first%26one&key=issued']);
  const checks = ui.calls.filter(c => c.url.includes('/usage?n=20')).map(c => c.url);
  assert.deepEqual(checks, Array(2).fill('https://portal.invalid/portal/api/usage?n=20&key=issued'));
  assert.ok(!JSON.stringify([ui.writes, ui.calls, ui.win.location.href, ui.el.all(() => true).map(n => [...n.attrs])]).includes(key));
});

test('manual setup waits for the right saved key and forgets a cleared credential', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const keys = [{ id: 'a', name: 'Work' }, { id: 'b', name: 'Laptop' }];
  const row = { time: new Date().toISOString(), client: 'claude-code', capability: 'model:code', status: 'ok' };
  const recent = [{ ...row, request_id: 'other', key_id: 'b' }];
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys },
    '/connect/bin/manifest.json': { available: false, targets: [] },
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude' }), {
    api(path, { method }) {
      if (method === 'POST') {
        keys.push({ id: 'c', name: 'New' });
        return Response.json({ key: 'synthetic-value', meta: { id: 'c' } }, { status: 201 });
      }
      return Response.json(path.startsWith('/portal/api/usage?n=20') ? { recent } : answers[path]);
    },
  });
  const checks = () => ui.calls.filter(c => c.url.includes('/usage?n=20')).map(c => c.url.split('?')[1]);
  assert.match(ui.el.textContent, /Choose a key to start checking.*send a message from Claude Code using code/i);
  assert.ok(!ui.el.tags('a').some(n => n.getAttribute('href') === '/usage'));
  await ui.click('Copy ~/.claude/settings.json');
  assert.doesNotMatch(ui.el.textContent, /Verified Claude Code/);
  assert.deepEqual(checks(), []);
  await choose(ui, 'Which key did you use?', 'a');
  assert.deepEqual(checks(), ['n=20&key=a']);
  assert.doesNotMatch(ui.el.textContent, /Verified Claude Code/);
  await ui.el.by('data-testid', 'tools-one-click-setup').click();
  assert.deepEqual(checks(), ['n=20&key=a', 'n=20&key=c']);
  await ui.click('I saved it, hide the key');
  assert.doesNotMatch(ui.el.textContent, /synthetic-value|Verified Claude Code/);
  await choose(ui, 'Which key did you use?', 'b');
  assert.deepEqual(checks(), ['n=20&key=a', 'n=20&key=c', 'n=20&key=b']);
  assert.match(ui.el.textContent, /Verified Claude Code/);
  assert.match(ui.el.textContent, /recent request.*Check a new request/i);
  assert.ok(ui.el.tags('a').some(n => n.getAttribute('href') === '/usage?record=other&key=b'));
});

test('a pending download list cannot replace a manual setup already in use', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const delayed = Promise.withResolvers();
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] },
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude&os=linux' }), {
    api: path => path.endsWith('manifest.json') ? delayed.promise : Response.json(answers[path]),
  });
  assert.equal(!!ui.el.by('data-testid', 'tools-one-click-setup'), false);
  await act(async () => delayed.resolve(Response.json(manifest)));
  assert.match(ui.el.textContent, /tollarch setup/);
  assert.equal(!!ui.el.by('data-testid', 'tools-one-click-setup'), false);
});

test('an expired key cannot make an old template the primary action', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [{ id: 'old', name: 'Laptop', expires_at: '2020-01-01T00:00:00Z' }] },
    '/connect/bin/manifest.json': { available: false, targets: [] },
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude' }), { api: path => Response.json(answers[path]) });
  assert.equal(ui.el.by('data-testid', 'tools-one-click-setup').getAttribute('data-variant'), 'default');
  assert.doesNotMatch(ui.el.textContent, /your saved key|Start checking/);
});

test('an expiring choice cannot transfer a running check to another saved key', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const now = Date.now();
  t.mock.timers.enable({ apis: ['Date'], now });
  const clocks = new Set();
  t.mock.method(globalThis, 'setInterval', (fn, ms) => {
    if (ms === 30000) clocks.add(fn);
    return fn;
  });
  t.mock.method(globalThis, 'clearInterval', fn => clocks.delete(fn));
  const keys = [{ id: 'a', name: 'Work', expires_at: new Date(now + 2000).toISOString() }, { id: 'b', name: 'Laptop' }];
  const other = { time: new Date().toISOString(), request_id: 'other', key_id: 'b', client: 'claude-code', capability: 'model:code', status: 'ok' };
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys }, '/connect/bin/manifest.json': { available: false, targets: [] },
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude' }), {
    api: path => Response.json(path.startsWith('/portal/api/usage?n=20') ? { recent: [other] } : answers[path]),
  });
  const checks = () => ui.calls.filter(c => c.url.includes('/usage?n=20')).map(c => c.url.split('?')[1]);
  await choose(ui, 'Which key did you use?', 'a');
  assert.deepEqual(checks(), ['n=20&key=a']);
  t.mock.timers.setTime(now + 30000);
  assert.ok(clocks.size > 0);
  await act(async () => { for (const tick of clocks) tick(); });
  assert.deepEqual(checks(), ['n=20&key=a']);
  assert.doesNotMatch(ui.el.textContent, /Verified Claude Code/);
  await choose(ui, 'Which key did you use?', 'b');
  assert.match(ui.el.textContent, /Verified Claude Code/);
});

test('copying a CLI command does not verify it with a prior request', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const older = { time: new Date(Date.now() - 20000).toISOString(), request_id: 'last', key_id: 'b', client: 'claude-code', capability: 'model:code', status: 'ok' };
  const recent = [older];
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/usage?n=20': { recent }, '/portal/api/keys': { keys: [] }, '/connect/bin/manifest.json': manifest,
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude&os=linux' }), { api: path => Response.json(answers[path]) });
  const timers = new Map();
  ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
  ui.win.clearTimeout = ms => timers.delete(ms);
  await ui.click('Copy Setup command');
  assert.doesNotMatch(ui.el.textContent, /Verified Claude Code/);
  assert.ok(timers.has(4000));
  recent.unshift({ ...older, request_id: 'new', time: new Date().toISOString() });
  await act(timers.get(4000));
  assert.doesNotMatch(ui.el.textContent, /Verified Claude Code/);
  assert.match(ui.el.textContent, /Received a Claude Code request for code.*Check the key/);
  assert.ok(ui.el.tags('a').some(n => n.getAttribute('href') === '/usage?record=new'));
});

test('a first request started while the installer check is loading is still reported', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const delayed = Promise.withResolvers();
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] }, '/connect/bin/manifest.json': manifest,
  };
  const recent = [];
  let polls = 0;
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude&os=linux' }), {
    api: path => path === '/portal/api/usage?n=20' ? (++polls === 1 ? delayed.promise : Response.json({ recent })) : Response.json(answers[path]),
  });
  const timers = new Map();
  ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
  ui.win.clearTimeout = ms => timers.delete(ms);
  await ui.click('Copy Setup command');
  assert.equal(polls, 1);
  recent.push({ time: new Date().toISOString(), request_id: 'first', key_id: 'c', client: 'claude-code', capability: 'model:code', status: 'pending' });
  await act(async () => delayed.resolve(Response.json({ recent })));
  assert.ok(timers.has(4000));
  recent[0].status = 'ok';
  await act(timers.get(4000));
  assert.doesNotMatch(ui.el.textContent, /Verified Claude Code/);
  assert.ok(ui.el.tags('a').some(n => n.getAttribute('href') === '/usage?record=first'));
});

test('installer checks use the gateway clock when the browser is ahead or behind', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  for (const skew of [-30000, 30000]) await t.test(String(skew), async t => {
    const gatewayTime = Math.floor((Date.now() + skew) / 1000) * 1000;
    const row = { client: 'claude-code', status: 'ok', capability: 'model:code', key_id: 'work' };
    const recent = [{ ...row, request_id: 'old', time: new Date(gatewayTime - 5000).toISOString() }];
    const answers = {
      '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
      '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] }, '/connect/bin/manifest.json': manifest,
    };
    const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude&os=linux' }), {
      api: path => path === '/portal/api/usage?n=20'
        ? Response.json({ recent }, { headers: { Date: new Date(gatewayTime + (recent.length - 1) * 4000).toUTCString() } })
        : Response.json(answers[path]),
    });
    const timers = new Map();
    ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
    ui.win.clearTimeout = ms => timers.delete(ms);
    await ui.click('Copy Setup command');
    assert.ok(timers.has(4000));
    assert.doesNotMatch(ui.el.textContent, /Received a Claude Code request/);
    recent.unshift({ ...row, request_id: 'this-call', time: new Date(gatewayTime + 1500).toISOString() });
    await act(timers.get(4000));
    assert.ok(ui.el.tags('a').some(n => n.getAttribute('href') === '/usage?record=this-call'));
  });
});

test('manual download opens in the shared panel with ?download=manual across reload and Back (#494)', async t => {
  const { default: Cli } = await load('pages/cli.tsx');
  const answers = { '/portal/api/me': { public_url: base }, '/portal/api/keys': { keys: [], cli_computers: 0 }, '/connect/bin/manifest.json': manifest };
  const ui = await mount(t, null, { api: path => Response.json(answers[path]) });
  const proto = Object.getPrototypeOf(ui.doc.body);
  const { contains } = proto;
  openable(t);
  t.after(() => { proto.contains = contains; });
  panelHistory(ui.win, '/cli');
  const show = key => ui.render(h(Cli, { hash: '#cli' + ui.win.location.search, title: 'Command line', key }));
  await show('start');
  const trigger = ui.find('button', n => n.textContent === 'Other ways to install');
  await trigger.click();
  assert.equal(ui.win.location.search, '?download=manual');
  const instructions = ui.doc.body.tags('p').filter(n => n.textContent.startsWith('Download tollarch for '));
  assert.equal(instructions.filter(n => n.getAttribute('aria-hidden') !== 'true').length, 1);
  assert.equal(instructions.filter(n => !n.getAttribute('class')?.includes('sr-only')).length, 1);
  assert.ok(ui.doc.body.all(n => n.getAttribute('download') === 'tollarch-linux-amd64').length > 0);
  await show('reload');
  assert.ok(ui.doc.body.all(n => n.getAttribute('download') === 'tollarch-linux-amd64').length > 0);
  await act(async () => { ui.win.history.back(); });
  assert.equal(ui.win.location.search, '');
  assert.equal(ui.doc.body.all(n => n.getAttribute('download') === 'tollarch-linux-amd64').length, 0);
});

test('PortalTabs scrolls newly focused tabs into view on keyboard navigation (#494)', async t => {
  const { PortalTabs } = await load('components/portal.tsx');
  const ui = await mount(t, h(PortalTabs, { tabs: ['one', 'two', 'three'].map(id => ({ id, label: id })), active: 'one', onChange() {}, label: 'Views' }));
  const scrolled = [];
  const Host = ui.doc.body.constructor;
  t.mock.method(Host.prototype, 'scrollIntoView', function (opts) { scrolled.push([this.getAttribute('data-tab'), opts]); });
  const tabs = ui.el.tags('button');
  tabs[0].focus();
  await tabs[0].emit('keydown', { key: 'ArrowRight' });
  await tabs[1].emit('keydown', { key: 'End' });
  assert.deepEqual(scrolled, [
    ['two', { block: 'nearest', inline: 'nearest' }],
    ['three', { block: 'nearest', inline: 'nearest' }],
  ]);
});

test('an old CLI bookmark keeps a manual setup link on a download-list failure', async t => {
  const { default: Cli } = await load('pages/cli.tsx');
  const ui = await mount(t, h(Cli, { hash: '#cli?client=claude&os=linux', title: 'Command line' }), {
    api: path => path.includes('manifest.json') ? new Response(null, { status: 401 })
      : Response.json(path.includes('/me') ? { public_url: base } : { keys: [] }),
  });
  const link = ui.find('a', n => n.textContent === 'Set up a client another way');
  assert.equal(link.getAttribute('href'), '/connect/tools?client=claude&os=linux');
  assert.doesNotMatch(ui.el.textContent, /This gateway does not offer tollarch/);
  assert.doesNotMatch(ui.el.textContent, /session expired/i);
  assert.match(ui.el.textContent, /Could not load the download list/);
});

test('installer observation ignores calls in the same ambiguous second as the first poll', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const server = Math.floor(Date.now() / 1000) * 1000;
  const row = { client: 'claude-code', status: 'ok', capability: 'model:code', key_id: 'work' };
  const recent = [{ ...row, request_id: 'before-copy', time: new Date(server + 100).toISOString() }];
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] }, '/connect/bin/manifest.json': manifest,
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude&os=linux' }), {
    api: path => path === '/portal/api/usage?n=20'
      ? Response.json({ recent }, { headers: { Date: new Date(server).toUTCString() } })
      : Response.json(answers[path]),
  });
  const timers = new Map();
  ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
  ui.win.clearTimeout = ms => timers.delete(ms);
  await ui.click('Copy Setup command');
  assert.doesNotMatch(ui.el.textContent, /Received a Claude Code request/);
  assert.ok(timers.has(4000));
  recent.unshift({ ...row, request_id: 'after-copy', time: new Date(server + 1100).toISOString() });
  await act(timers.get(4000));
  assert.ok(ui.el.tags('a').some(n => n.getAttribute('href') === '/usage?record=after-copy'));
});

test('an unreadable key list cannot instruct members to create an unnecessary key', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const waiting = Promise.withResolvers();
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
    '/portal/api/usage?n=50': { recent: [] }, '/connect/bin/manifest.json': { available: false, targets: [] },
  };
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude' }), {
    api: path => path === '/portal/api/keys' ? waiting.promise : Response.json(answers[path]),
  });
  for (const status of ['loading', 'unavailable']) {
    if (status === 'unavailable') await act(async () => waiting.resolve(new Response(null, { status: 503 })));
    assert.doesNotMatch(ui.el.textContent, /After you create a key|Create key & copy|Lost your key/, status);
  }
});

test('a slow usage read keeps the request that started after the check, before the response Date', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  const start = Date.parse('2026-12-28T12:00:00.800Z');
  const row = { client: 'claude-code', status: 'ok', capability: 'model:code', key_id: 'work' };
  const recent = [{ ...row, request_id: 'before-copy', time: new Date(start - 100).toISOString() },
    { ...row, request_id: 'first', time: new Date(start + 1200).toISOString(), status: 'pending' }];
  const answers = {
    '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
    '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] }, '/connect/bin/manifest.json': manifest,
  };
  let polls = 0;
  const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude&os=linux' }), {
    api: path => path === '/portal/api/usage?n=20'
      ? Response.json({ recent }, { headers: {
        'X-Tollarch-Usage-Started': new Date(start + 4000 * polls++).toISOString(),
        Date: new Date(start + 5000).toUTCString(),
      } }) : Response.json(answers[path]),
  });
  const timers = new Map();
  ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
  ui.win.clearTimeout = ms => timers.delete(ms);
  await ui.click('Copy Setup command');
  assert.doesNotMatch(ui.el.textContent, /Received a Claude Code request/);
  assert.ok(timers.has(4000));
  recent[1].status = 'ok';
  await act(timers.get(4000));
  assert.ok(ui.el.tags('a').some(n => n.getAttribute('href') === '/usage?record=first'));
});

test('installer waits for a baseline and shows earlier activity without confirming a new call', async t => {
  const { default: Tools } = await load('pages/tools.tsx');
  for (const timing of ['no server clock', 'delayed first read']) await t.test(timing, async t => {
    const first = Promise.withResolvers();
    const start = Date.now() + 30000;
    const row = { client: 'claude-code', status: 'ok', capability: 'model:code', key_id: 'work' };
    const recent = [{ ...row, request_id: 'before-check', time: new Date(start - 100).toISOString() }];
    const headers = timing === 'no server clock' ? {} : { 'X-Tollarch-Usage-Started': new Date(start).toISOString() };
    const answers = {
      '/portal/api/me': { public_url: base }, '/portal/api/models': { models: [{ id: 'code', availability: 'ready', client_protocols: ['anthropic'] }] },
      '/portal/api/usage?n=50': { recent: [] }, '/portal/api/keys': { keys: [] }, '/connect/bin/manifest.json': manifest,
    };
    let polls = 0;
    const ui = await mount(t, h(Tools, { hash: '#connect-tools?client=claude&os=linux' }), {
      api: path => path === '/portal/api/usage?n=20'
        ? (++polls === 1 ? first.promise : Response.json({ recent }, { headers })) : Response.json(answers[path]),
    });
    const timers = new Map();
    ui.win.setTimeout = (fn, ms) => { timers.set(ms, fn); return ms; };
    ui.win.clearTimeout = ms => timers.delete(ms);
    await ui.click('Copy Setup command');
    assert.doesNotMatch(ui.el.textContent, /Send a short request from Claude Code/);
    await act(async () => first.resolve(Response.json({ recent }, { headers })));
    assert.doesNotMatch(ui.el.textContent, /Received a Claude Code request|Verified Claude Code/);
    assert.ok(ui.el.tags('a').some(n => n.getAttribute('href') === '/usage?record=before-check'));
    assert.match(ui.el.textContent, /Send a short request from Claude Code/);
    assert.ok(timers.has(4000));
    recent.unshift({ ...row, request_id: 'during-check', time: new Date(start + 1000).toISOString() });
    await act(timers.get(4000));
    assert.ok(ui.el.tags('a').some(n => n.getAttribute('href') === '/usage?record=during-check'));
    assert.match(ui.el.textContent, /Received a Claude Code request/);
    assert.doesNotMatch(ui.el.textContent, /Verified Claude Code/);
  });
});
