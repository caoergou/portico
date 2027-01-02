const assert = require('node:assert/strict');
const { readdirSync, readFileSync } = require('node:fs');
const { join } = require('node:path');
const test = require('node:test');
const { h, load, mount } = require('./member-fixture.cjs');

function parity(dictionaries) {
  const problems = [];
  const English = dictionaries.en;
  for (const [code, messages] of Object.entries(dictionaries)) {
    const missing = Object.keys(English).filter(key => !Object.hasOwn(messages, key)).sort();
    const extra = Object.keys(messages).filter(key => !Object.hasOwn(English, key)).sort();
    if (missing.length) problems.push(code + ' missing keys: ' + missing.join(', '));
    if (extra.length) problems.push(code + ' unexpected keys: ' + extra.join(', '));
  }
  return problems;
}

test('locale parity reports the exact missing keys for each affected locale', async () => {
  const { LOCALES } = await load('i18n/index.ts');
  assert.deepEqual(parity(LOCALES), []);
  const zh = { ...LOCALES['zh-CN'] };
  const extra = { ...LOCALES.en, unexpected: 'fixture' };
  delete zh['signin.title'];
  delete zh['status.close'];
  delete extra['shell.language_name'];
  assert.deepEqual(parity({ en: LOCALES.en, 'zh-CN': zh, 'fr-XA': extra }), [
    'zh-CN missing keys: signin.title, status.close',
    'fr-XA missing keys: shell.language_name',
    'fr-XA unexpected keys: unexpected',
  ]);
  const banned = /渠道|连接|部署|上游|\b(?:channels?|connections?|deployments?|upstreams?|quota multiplier|model group alias|balance token|wallet balance|points ?\/ ?quota)\b/i;
  for (const [code, messages] of Object.entries(LOCALES)) {
    assert.equal(Intl.getCanonicalLocales(code)[0], code);
    for (const [key, value] of Object.entries(messages)) assert.doesNotMatch(value, banned, code + '.' + key);
  }
});

test('browser matching rejects invalid tags and stale preferences, then uses the next preference', async () => {
  const { pickLocale } = await load('i18n/index.ts');
  assert.equal(pickLocale(['not_a_locale', 'de-DE', 'zH-hAnS']), 'zh-CN');
  assert.equal(pickLocale(['zh', 'en-US']), 'zh-CN');
  assert.equal(pickLocale(['not_a_locale', null, 'de']), 'en');
  assert.equal(pickLocale(['en-US', 'zh-TW']), 'en');
});

function localeComparisons(source, codes) {
  const variable = String.raw`\b(?:lang|languages?|locale)\b`;
  const primary = [...new Set(codes.map(code => code.split('-')[0]))];
  const literal = `['"\x60](?:${primary.join('|')})(?:-[a-z0-9]+)*['"\x60]`;
  const optionalNavigator = String.raw`(?:navigator\s*\.\s*)?`;
  const localeValue = String.raw`(?:${optionalNavigator}${variable}|(?:[\w$]+\??\.)*locale\??\.code\b)`;
  const patterns = [
    String.raw`${variable}\s*[!=]={1,2}(?:\s*['"\x60][a-z0-9-]+['"\x60])?`,
    String.raw`(?:[!=]={1,2}|\.startsWith\s*\()\s*${literal}`,
    String.raw`${literal}\s*[!=]={1,2}`,
    String.raw`\bswitch\s*\(\s*${optionalNavigator}${variable}`,
    String.raw`\bcase\s+${literal}\s*:`,
    String.raw`\.(?:includes|indexOf)\s*\(\s*(?:${optionalNavigator}${variable}|${literal})`,
    String.raw`\.(?:test|exec)\s*\(\s*${localeValue}`,
    String.raw`${localeValue}(?:\s*\.\s*split\s*\([^)]*\)(?:\s*\[\s*\d+\s*\])?)?\s*\.\s*match\s*\(`,
    String.raw`(?:${variable}\s*\?(?![.:])|\?\s*${literal}\s*:)`,
    String.raw`\w\[\s*${variable}\s*(?:\]|\.\s*split\b)`,
    String.raw`\[\s*(?:[\w$]+\??\.)*locale\??\.code\b`,
    String.raw`\b(?:const|let|var)\s+[\w$]+\s*=\s*(?:[\w$]+\??\.)*locale\??\.code\b`,
    String.raw`\b(?:const|let|var)\s*\{[^}]*\bcode\b[^}]*\}\s*=`,
    String.raw`(?:${localeValue}|${literal})\s+in\s+[\w$]`,
  ];
  return [...source.matchAll(new RegExp(patterns.join('|'), 'gi'))].map(match => match[0]);
}

test('locale guard detects alternate spellings of concrete locale branches and lookups', () => {
  const codes = ['en', 'zh-CN', 'fr-XA'];
  const examples = [
    "code === 'fr-XA'",
    "locale === 'en'",
    "switch (LANG) { default: break; }",
    "switch (code) { case 'zh-CN': break; }",
    "['zh','en'].includes(language)",
    "LANG.includes('zh')",
    "['zh','en'].indexOf(lang)",
    "LANG.indexOf('zh')",
    "/^zh/i.test(navigator.language)",
    "language ? label : other",
    "ready ? 'zh' : 'en'",
    "copy[LANG]",
    "LANG===getLocale()",
    "T[locale.code]",
    "T[locale.code.split('-')[0]]",
    "/zh/.exec(lang)",
    "/zh/.exec(locale.code)",
    "lang.match(/^zh/)",
    "locale.code.split('-')[0].match(/^zh/)",
    "LANG in copy",
    "'zh' in copy",
    "const c = locale.code; T[c]",
    "const {code} = locale; T[code]",
    "T[LANG.split('-')[0]]",
    "T[lang.split('-')[0]]",
    "T[this.locale.code]",
    "T[state.locale.code]",
    "/^zh/.test(navigator.languages[0])",
  ];
  for (const sample of examples) assert.ok(localeComparisons(sample, codes).length, sample);
  assert.deepEqual(localeComparisons("new Intl.NumberFormat(LANG); portalLocales.get(code); for (const key in copy) {} url.match(/x/);", codes), []);
});

test('native portal pages and account screens do not branch on a concrete locale', async () => {
  const { LOCALES } = await load('i18n/index.ts');
  const src = join(__dirname, '../web/src');
  const files = readdirSync(src, { recursive: true }).filter(name =>
    /\.tsx?$/.test(name) && !name.endsWith('.test.ts') && !name.startsWith('test/') &&
    !['i18n/index.ts', 'i18n/calendar.ts'].includes(name));
  for (const file of ['App.tsx', 'pages/setup.tsx', 'pages/invite.tsx', 'pages/signin/account.tsx']) assert.ok(files.includes(file));
  const found = files.flatMap(file => localeComparisons(readFileSync(join(src, file), 'utf8'), Object.keys(LOCALES)).map(value => file + ' ' + value));
  assert.deepEqual(found, []);
});

test('a third registered locale participates in selection, persistence and fallback', async t => {
  const { LOCALES, pickLocale, translate } = await load('i18n/index.ts');
  const { default: Setup } = await load('pages/setup.tsx');
  const last = Object.keys(LOCALES).at(-1);
  assert.ok(!Object.hasOwn(LOCALES, 'fr-XA'));
  t.after(() => { delete LOCALES['fr-XA']; });
  LOCALES['fr-XA'] = {
    ...LOCALES.en,
    'shell.language_name': 'Pseudo',
    'shell.request_id': '[{0}]',
    'setup.title': 'Pseudo setup',
  };
  assert.deepEqual(parity(LOCALES), []);
  assert.equal(pickLocale(['fR-xa']), 'fr-XA');
  assert.equal(translate('fr-XA', 'shell.request_id', 10), '[10]');
  delete LOCALES['fr-XA']['setup.intro'];
  const ui = await mount(t, h(Setup), { prefs: { 'tollarch-lang': last } });
  const button = ui.find('button', node => node.getAttribute('lang') === 'fr-XA');
  assert.equal(button.textContent, 'Pseudo');
  await button.click();
  assert.equal(ui.doc.documentElement.lang, 'fr-XA');
  assert.equal(ui.prefs['tollarch-lang'], 'fr-XA');
  assert.equal(ui.find('h1').textContent, 'Pseudo setup');
  assert.equal(ui.find('p').textContent, LOCALES.en['setup.intro']);
  await ui.click('English');
  assert.equal(ui.find('h1').textContent, 'Set up Tollarch');
  assert.equal(ui.prefs['tollarch-lang'], 'en');
  assert.equal(ui.calls.length, 0);
});
