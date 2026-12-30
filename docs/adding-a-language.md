# How to add a language

Tollarch keeps the portal and server locale registries in sync. Use a BCP 47 code such as `fr` or `pt-BR`. English (`en`) is the fallback for missing copy.

## 1. Register the portal copy

1. Create `web/src/i18n/<code>.ts` using `en.ts` and `zh-CN.ts` as examples. Include the page dictionaries as well as shell copy. Match every English key and numbered placeholder. Set `shell.language_name` to the language’s own name.
2. Import the dictionary in `web/src/i18n/index.ts` and add it to `LOCALES`. The `Locale` type and the language controls follow that registry. Keep English first and use the same ordering on the server.
3. Add matching cases under `locales` in `scripts/fixtures/portal-contract.json`. Cover both a saved preference and a browser language tag. Keep an unsupported tag in the fallback tests if the new language makes an existing example supported.

The portal checks saved preferences before browser languages and falls back to English. Use the registry and `Intl` for language selection and formatting. Keep language-specific branches out of components.

## 2. Add the server copy

1. Add the same code to `serverLocales` in `internal/gateway/locale.go`.
2. In `internal/gateway/errors_catalog.go`, add that locale to every entry in `errorCatalog` and `requestHints`, plus `consoleInvalidRequest`.
3. Add translations for the dynamic-message tables in the same file: exchange-rate and recovery messages, unsupported-translation formats, message separators, budget names and formats, and the locale-keyed names in `unsupportedTranslationItems`.

`localized` returns English when a table has no entry for the negotiated locale. Keep user-visible sentences and placeholders in tables; do not add `if locale == ...` or a language switch.

`Accept-Language` negotiation uses these registry entries and q-values. An exact match wins first, then the primary language subtag is matched, so `zh`, `zh-Hans`, and `zh-CN` resolve to the registered `zh-CN` copy. Primary-subtag matching currently applies to every Chinese variant: `zh-TW` also resolves to `zh-CN` until a more specific locale is registered. Missing or unknown languages resolve to English.

## 3. Run the checks

Run the focused server tests from the repository root.

```sh
go test -race ./internal/gateway -run 'Test(ServerLocalesMatchPortalRegistry|ServerLocaleNegotiation|PseudoServerLocaleFallsBackToEnglish|ProductionPseudoServerLocaleFallsBackToEnglish|ServerErrorCopyHasEveryLocale)$'
```

These tests compare the two registries, exercise negotiation and English fallback, and require every registered locale in every server catalog entry.

Build the web console to install its pinned dependencies. The native suites check dictionary parity, locale negotiation and language selection.

```sh
make web
npm --prefix web test -- src/i18n/i18n.test.ts src/test/contract.test.ts
node --test scripts/test_portal_onboarding.cjs
node --test scripts/test_admin_onboarding.cjs
node --test scripts/test_portal_contract.cjs
```

Verify the new language on the sign-in, setup and signed-in pages in a browser. Finish with the repository gate.

```sh
make check-fast
```
