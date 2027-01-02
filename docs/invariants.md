# Invariants

Status: v1, 2026-12-02.

Contributors use these twenty rules to review changes in every package. A task card names the affected rules by ID. A pull request lists them under "Invariants touched".

Each entry has four fields:

- **Statement**: the rule. Some statements describe the target and are not fully true on `main` yet; the Guard field says which part is held today.
- **Guard**: tests that fail when the rule is broken. `known gap — <card>` means no test holds that part yet and the named card adds it.
- **Applies to**: packages or paths where the rule is enforced.
- **Why**: the kind of failure the rule prevents.

Rules for this file:

- IDs and names are fixed. Do not add, remove or rename an invariant in a task card; propose it to the designer.
- Known gaps are never expressed with `t.Skip`. Card H2c adds a `knownGaps` table: the guard asserts the gap still fails and turns red when the gap is fixed but its row remains.
- When your card closes a gap, replace the `known gap` text with the test name in the same pull request.
- If a statement and its guard test disagree, stop and report.

## INV-01 PIPELINE-ORDER

- **Statement:** Every capability call runs identify, authorize, reserve, route and attempt, settle, record, in that order, through one shared pipeline. A refused call still reaches record.
- **Guard:** `TestManagedChannelAuditBeforeSelectingUpstream` (`internal/gateway/channels_test.go`), `TestManagedDeniedModelIsTraceable`, `TestManagedFirstDispatchRechecksChannel` (`internal/gateway/model_failover_test.go`), `TestW2C_PreIntentSyncSettlementAndRestartRehydrate` (`internal/meter/meter_test.go`), `TestWave2_EndToEndVaultCooldownSettlementFOCUSAndMetrics` (`internal/gateway/failover_settlement_and_recovery_test.go`). known gap — D4 (reserve is check-then-count today), X0 (tools, MCP and skills on the same pipeline).
- **Applies to:** `internal/gateway` (`beginCall`, `dispatchModel`, `finish`), `internal/hooks`, `internal/meter`.
- **Why:** A skipped or reordered step sends a call out unauthorized, unreserved or unrecorded.

## INV-02 NO-REPLAY

- **Statement:** A request is not sent to another candidate once output reached the client, the upstream reported usage, or acceptance is unknown. A request with hosted tools or bound history goes to the first candidate only.
- **Guard:** `TestManagedFailoverHonorsErrorUsageAcrossProtocols`, `TestManagedFailoverKeepsInterruptedStreamOnOriginalDeployment`, `TestManagedFailoverPreservesUnconfirmedAcceptance`, `TestManagedFailoverDoesNotReplayBoundRequests`, `TestManagedFailoverDoesNotReplayImplicitHostedTools`, `TestManagedStructuredReasoningRequiresPin` (all `internal/gateway/model_failover_test.go`), `TestFormatRefusalWithUsageIsFinal`, `TestFormatRefusedBoundaries` (`internal/gateway/format_fallback_test.go`), `TestRetryHeaderSaysWhatTheProviderDid` (`internal/gateway/retry_advice_test.go`; a client is not told to replay either). known gap — H2a (three protocols by five failure kinds), S1 (static manifest models still fail over on 5xx).
- **Applies to:** `internal/gateway/model_dispatch.go`, `internal/gateway/routing.go`, `internal/model`.
- **Why:** Duplicate inference, duplicate tool execution and duplicate billing.

## INV-03 UNKNOWN-IS-NOT-ZERO

- **Statement:** A failed read, a failed parse, a missing price and missing usage are "unknown". Unknown is never zero, empty or success. When data that guards access cannot be read, the request is refused.
- **Interrupted stream exception:** For an interrupted stream with measurable output already forwarded to the caller, retain every reported quantity. Estimate only missing input or output tokens when the missing quantity can be measured locally and the result priced. Store a settled estimate with `cost_estimated`, include it once in spend and applicable limits, and distinguish it from a reported charge in totals and exports. Without output, usable measurements or a price, never invent an amount. The request remains interrupted. No replay or historical backfill.
- **Stream checks:** `TestInterruptedUsageAcrossProtocols`, `TestInterruptedUsageReceipts`, `TestInterruptedEstimateCountsAgainstLimits` in `internal/gateway`.
- **Guard:** `TestMissingPriceIsDistinctFromAnExplicitFreeRate`, `TestManifestTokenPricesPreserveMissingAndExplicitZero` (`internal/pricing/pricing_test.go`); `TestLegacyManagedPriceAndKnownFreeRemainDistinct`, `TestLedgerReportsDamagedStorage` (`internal/meter/meter_test.go`); `TestInvalidProviderCountsNeverReduceBillableDimensions` (`internal/model/token_usage_test.go`); `TestProviderRecordedGoldenFixtures` (`internal/model/provider_golden_test.go`); `TestProviderUsageAndCacheSettlement` (`internal/gateway/provider_usage_settlement_test.go`); `TestErrorReceiptBoundsAndUnknownUsage` (`internal/model/completion_errors_test.go`); `TestUseStoreRejectsInvalidState` (`internal/access/store_test.go`); `TestUnreadableStoreIsNotAnInvalidKey` (`internal/access/unreadable_store_test.go`); `TestUnreadableStoreDoesNotEndKeysOrSessions` (`internal/gateway/authentication_during_store_outage_test.go`); `TestUnreadableToolVersionsRefuseCalls`, `TestUnsavedToolChangeRefusesCalls`, `TestOlderListDoesNotUndoAToolChange` (`internal/gateway/tool_drift_read_test.go`). known gap — H2a (pricing golden: missing, explicit zero, partial dimensions).
- **Applies to:** `internal/pricing`, `internal/meter`, `internal/model`, `internal/access`, every reader of state files.
- **Why:** Go zero values turned "not provided" into "free" and "not verified" into "healthy".

## INV-04 USAGE-MONOTONIC

- **Statement:** Known usage only grows and is never dropped. Each outbound attempt is recorded separately. One logical request has one request ID.
- **Guard:** `TestChatUsageAccumulatesAcrossEventsIncludingError`, `TestRelayAccountsForIncompleteStream` (`internal/model/model_test.go`); `TestProviderRecordedGoldenFixtures` (`internal/model/provider_golden_test.go`); `TestManagedFailoverAttemptsShareOneRequestAndUsage` (`internal/gateway/model_failover_test.go`); `TestManagedProtocolMatrix` (`internal/gateway/protocol_matrix_test.go`). known gap — H2b (golden SSE: interleaved tool arguments, usage in error frames), S1 (static manifest fallback writes one row and one request ID per attempt).
- **Applies to:** `internal/model` usage structs and stream readers, `internal/gateway/model_dispatch.go`, `internal/meter`.
- **Why:** Partial usage frames overwrote each other and usage in an error frame was lost.

## INV-05 REQUEST-ID

- **Statement:** Every response, refusals included, carries a request ID (`X-Tollarch-Request-Id`) that the trace page can look up.
- **Guard:** `TestManagedDeniedModelIsTraceable` (`internal/gateway/model_failover_test.go`), `TestSelfhostModelFailuresUseGatewayDiagnostics` (`internal/gateway/model_failure_test.go`), `TestManagedChannelAuditBeforeSelectingUpstream` (`internal/gateway/channels_test.go`). known gap — K2b (every registered route, including 401, 403, portal and admin responses).
- **Applies to:** every HTTP handler and error writer.
- **Why:** Refusals and admin probes could not be traced.

## INV-06 NO-EGRESS-FALLBACK

- **Statement:** When a deployment's proxy is missing or its credential cannot be opened, that deployment is skipped. It never falls back to the system proxy or a direct connection.
- **Guard:** `TestChannelProxyProfiles` (`internal/model/egress_test.go`), `TestManagedProxyPersistenceAndFailClosedReload` and `TestProxyDiagnosticCannotAttributeForwardErrorsToUpstream` (`internal/gateway/proxies_test.go`), `TestEnvelopeBindsCredentialsToTheirScopeAndKey` (`internal/seal/seal_test.go`).
- **Applies to:** `internal/model/egress.go`, `internal/seal/seal.go`, `internal/gateway/proxies.go`, `internal/gateway/channels.go`, and the future `egress` / `secrets` packages.
- **Why:** A silent fallback sends organization traffic and credentials over a path the admin did not choose.

## INV-07 NO-SECRET-LEAK

- **Statement:** Secrets never appear in logs, the ledger, responses or error messages, and are never written to the data volume in plaintext.
- **Guard:** `TestChannelConfigurationBoundaries`, `TestManagedChannelDistribution` (`internal/gateway/channels_test.go`), `TestSelfServiceKeyPersistence` (`internal/gateway/auth_test.go`), `TestProbeRejectsFailedInference` (`internal/gateway/channel_probe_test.go`), `TestChannelProxyProfiles` (`internal/model/egress_test.go`). known gap — SEC2 (marker-secret scan over the data volume, logs, ledger and every API response).
- **Applies to:** all packages; most of all `internal/access`, `internal/auth`, `internal/model/egress.go`, admin handlers.
- **Why:** One leaked upstream key or proxy password exposes the whole organization's account.

## INV-08 NO-CONTENT-AT-REST

- **Statement:** Request and reply bodies are not written to disk and do not enter logs. One exception: the provider's error reply to a failed call is stored for administrators, at most 64 KiB, after secrets and every text it repeats from the member's request are removed. The removal happens before anything is written. When the comparison cannot be made, the body is not stored and the record says so. Every other value that the reply brings along (request ID, content type, retry time, error codes) passes through the same step. The text is written after the charge is settled, and a failed write never undoes the settlement. Model output is never stored. The request itself is stored only for an administrator's own test, which holds no member text. Logs never contain any of it.
- **Guard:** `TestMemberInputIsRemovedFromStoredReplies` (scans the data volume, the log and every page API for a marker prompt), `TestReplyBodyIsLeftOutWhenItMayHoldContent`, `TestStoredReplyKeepsTheProvidersReason` (`internal/gateway/stored_reply_test.go`), `TestReplyHeadersNeverRepeatTheMember`, `TestSettlementSurvivesAFailedTextWrite` (`internal/gateway/stored_reply_failure_test.go`), `TestProviderRequestIDIsCleaned`, `TestErrorInHTTP200HoldsNoAnswer` (`internal/model/evidence_test.go`), `TestQuotesAreFound`, `TestReplyIsNotComparedWhenItCannotBe`, `TestKnownLimits`, `FuzzFind` (`internal/echo`). known gap — SEC2 (the marker scan for tool arguments of the Capability Hub).
- **Applies to:** `internal/gateway`, `internal/echo`, `internal/model`, `internal/meter`, `internal/mcp`, every `slog` call.
- **Why:** Stored prompts turn the gateway into a second copy of everyone's work. Without the provider's own words, an administrator cannot tell why a call failed.

## INV-09 ONE-AUTHZ

- **Statement:** Authorization has one decision function. Listing and calling use the same decision, and it is rechecked before every outbound attempt.
- **Guard:** `TestManagedFirstDispatchRechecksChannel`, `TestManagedFailoverRechecksGrantAndStandbyRevision` (`internal/gateway/model_failover_test.go`), `TestEndedSessionStopsTheNextAttempt`, `TestNextAttemptUsesCurrentLimits` (`internal/gateway/recheck_before_attempt_test.go`). known gap — K1a (`authz.Decide` wrapping today's checks), K1b (lists and calls share the decision).
- **Applies to:** `internal/access`, `internal/gateway` (`checkDeployment`, `Capabilities`, `mcp_provider.go`).
- **Why:** The first attempt went out without the recheck that standby attempts had; lists and calls disagreed.

## INV-10 ADMIN-SURFACE

- **Statement:** Admin routes answer 401 to anonymous callers and 403 to member sessions and personal keys. Under the `selfhost` profile they accept only a signed-in session. Before initial setup completes, `/admin/api/*`, `/portal/api/*` and `/v1/*` return `503 setup_required`.
- **Guard:** `TestSelfhostKeysRequireOIDCSession` (`internal/gateway/auth_test.go`), `TestChannelConfigurationBoundaries` (`internal/gateway/channels_test.go`), `TestPlaneSplitCredentialMatrix`, `TestCookieCSRFAndJSONEnforcement` (`internal/gateway/security_test.go`), `TestSetupGate` and `TestSetupINV10AfterSetup` (`internal/gateway/setup_test.go`). known gap — H2c (matrix of today's behavior).
- **Applies to:** `internal/gateway/gateway.go` (`admin`), `channel_handlers.go` (`channelAdmin`), `auth_handlers.go` (`keyManagement`).
- **Why:** A leaked personal key of an admin-group member must not be an admin credential.
- **Operator socket:** `tollarch-server keys` reaches key create, list and revoke through a 0600 Unix socket inside the container, not through `/admin/api`. Opening it already requires running as the server's user, which can read the data volume; it accepts no network connection, and every write is audited as `operator-cli`. `tollarch-server requests` reads request records through the same socket; they never hold what a member sent or received. Guard: `TestOperatorSocketCreatesUsableAuditedKey`, `TestOperatorSocketPathHandling` (`internal/gateway/operator_socket_test.go`), `TestOperatorRequests` (`internal/gateway/upload_test.go`).

## INV-11 MEMBER-DTO

- **Statement:** Responses to members are built from allowlisted fields. Upstream error bodies never reach members, and neither does the stored copy that administrators read.
- **Guard:** `TestMemberUsageProjectsPublicFieldsAndCountsPendingCosts` (`internal/gateway/console_test.go`), `TestMemberUsageRowFieldAllowlist` (`internal/gateway/member_usage_facts_test.go`), `TestSelfhostModelFailuresUseGatewayDiagnostics` (`internal/gateway/model_failure_test.go`), `TestManagedFailoverHonorsErrorUsageAcrossProtocols` (`internal/gateway/model_failover_test.go`). known gap — H2c (field allowlist snapshot for every member endpoint), K2b (one error exit).
- **Applies to:** `/portal/api/*` and `/v1/*` handlers, all error writers.
- **Why:** A member endpoint serialized a full internal ledger row.

## INV-12 EGRESS-ONLY

- **Statement:** All outbound HTTP goes through `egress`. Requests that carry credentials do not follow redirects. Responses have a size limit.
- **Guard:** `TestChannelProxyProfiles`, `TestHTTP2PoolsAreIsolatedByEgress` (`internal/model/egress_test.go`), `TestErrorReceiptBoundsAndUnknownUsage` (`internal/model/completion_errors_test.go`), `TestModelCatalogBoundsAndErrors` (`internal/provider/models_test.go`). known gap — SEC0 (no redirects and bounded responses for MCP upstreams, tool vendors and catalog sync, plus a redirect test for the model client), K3b (one `egress` package with three address tiers).
- **Applies to:** `internal/model/egress.go` today; `internal/mcp/upstream.go`, `internal/category/vendors.go`, `internal/catalog/catalog.go` are the known exceptions.
- **Why:** A client outside the choke point skips proxy selection, origin checks and attempt records, and can carry a credential across a redirect.

## INV-13 ONE-RULE-ONE-IMPL

- **Statement:** One rule has one implementation, shared by every protocol.
- **Guard:** `TestManagedFailoverHonorsErrorUsageAcrossProtocols` (`internal/gateway/model_failover_test.go`), `TestChannelInputPolicyAcrossProtocols` (`internal/gateway/channel_inputs_test.go`), `TestManagedProtocolMatrix` (`internal/gateway/protocol_matrix_test.go`), `TestRetryHeaderSaysWhatTheProviderDid`, `TestDocumentedAdviceMatchesTheGateway` (`internal/gateway/retry_advice_test.go`). known gap — H2c (import matrix guard), K2a (five error-envelope writers become one), A1 (adapter contract suite).
- **Applies to:** `internal/model`, `internal/gateway/model_dispatch.go`, error writers.
- **Why:** The same detection lived in two places and disagreed; one fix had to be repeated in three protocol files.

## INV-14 FRONTEND-DISPLAYS

- **Statement:** The frontend displays the backend's verdict and never recomputes it. Interpolation is escaped by default. English and Chinese key sets are identical.
- **Guard:** `TestPortalsUseRoutableModelProtocols` and `TestMemberModelProfileFollowsAvailableRoutesAndAccess` in `internal/gateway/portal_models_test.go` check server verdicts. The locale test `have the same keys and placeholders` in `web/src/i18n/i18n.test.ts` covers dictionary parity. The shell test `writes no raw HTML` in `web/src/test/guards.test.ts` rejects unsafe interpolation. `FE-S escapes XSS payloads by default and blocks unsafe URL protocols` in `scripts/member-records.cjs` runs through `scripts/test_portal_onboarding.cjs`.
- **Applies to:** `web/`, `internal/gateway/portal_models.go`.
- **Why:** The page inferred available protocols from switches and disagreed with the server.

## INV-15 REVISION-CAS

- **Statement:** Configuration writes carry a revision number and a stale write is refused. The candidate set of one request is fixed on one snapshot.
- **Guard:** `TestSharedConnectionCASAndAtomicFailure` (`internal/gateway/connections_test.go`), `TestConcurrentChannelEditsAndRecovery` (`internal/gateway/channels_test.go`), `TestManagedCatalogRefreshKeepsQualifiedRoutes`, `TestManagedFailoverRechecksGrantAndStandbyRevision` (`internal/gateway/model_failover_test.go`), `TestModelGroupPermissionLifecycle` (`internal/access/model_groups_test.go`), `TestGroupModelsWrite`, `TestGroupModelsTwoReplicas` (`internal/gateway/group_models_test.go`; the revision of a group is a digest over its own grants). known gap — K4b (immutable routing snapshot), unassigned (revisions on admin writes other than channels, connections and model access).
- **Applies to:** `internal/gateway/connections.go`, `channels.go`, `internal/access/model_groups.go`, every `/admin/api` write.
- **Why:** Concurrent edits silently overwrote each other; a request must not mix two configurations.

## INV-16 EXT-RESTRICT-ONLY

- **Statement:** An extension can only narrow authorization. Every extension point declares what happens when it fails.
- **Guard:** The runners and adapters, called directly: `TestAuthzNarrowCannotElevateCoreDenial`, `TestFailClosedPanicAndTimeoutContainment`, `TestInputGuardCopyOnWritePreservesExactBytes`, `TestRouteNarrowDropsInjectedUnentitledCandidates`, `TestWebhookRequiresEgressClientAndBlocksSecretsAndRedirects`, `TestOTLPMeterSinkExportsContentFreeJSON` (`internal/ext/ext_test.go`). The meter event, on real requests: `TestMeterSinkFailureStaysOutOfTheRequest` (`internal/gateway/meter_event_isolation_test.go`). known gap — X3 (no request runs `AuthzNarrow`, `InputGuard` or `RouteNarrow` yet; `internal/gateway/ext_wiring_test.go` only calls their wiring functions directly).
- **Applies to:** `internal/ext`, `internal/gateway/ext_wiring.go`. Of the extension stages, only the meter event is connected ([plugin model](plugin-model.md)). Core authorization and quota run on `internal/hooks`.
- **Why:** An extension that can grant access, or that fails open on a security check, bypasses the one decision of INV-09.

## INV-17 CREDENTIAL-BOUND

- **Statement:** A credential is bound to the origin of its outbound destination. Changing the origin requires entering the credential again.
- **Guard:** `TestPresetCredentialsMatchRegistryOrigins`, `TestPresetOriginBoundaries` (`internal/provider/credential_origin_test.go`), `TestLegacyPresetOriginMismatchRemainsRepairable` (`internal/gateway/channels_test.go`), `TestKeyringV2MultiVersionResealAndOriginBinding` (`internal/seal/seal_test.go`), `TestW2B_KeyringV2OriginBinding` (`internal/gateway/vault_test.go`). known gap — SEC2 (custom credentials bound through the keyring across non-channel plugins).
- **Applies to:** `internal/provider/credential_origin.go`, `internal/model/egress.go` (`DoChannelRequest`), the future `secrets` package.
- **Why:** Editing a base URL would otherwise send an existing key to a different host.

## INV-18 AUDIT-EVERY-WRITE

- **Statement:** Every operation that changes configuration, authorization, credentials or identity state leaves exactly one audit record.
- **Guard:** `TestW2B_AtomicKeyRotationAndAudit`, `TestW2B_SQLiteCutoverAndAtomicAuditFailure` (`internal/gateway/vault_test.go`), `TestAccessNeedsAnAuditEvent` (`internal/access/requests_audit_test.go`), `TestOwnKeysAreRecorded` (`internal/access/key_audit_test.go`). known gap — AU1 (guard enumerates every write route and asserts exactly one record each).
- **Applies to:** every non-GET `/admin/api` route, `/portal/api/keys`, `/portal/api/vault`, sign-in and sign-out.
- **Why:** Without it nobody can answer who changed what and when; the usage ledger is not a configuration audit.

## INV-19 SIMPLE-BY-DEFAULT

- **Statement:** A create form has at most 3 required fields and at most 7 fields visible by default. The interface shows no internal concept.
- **Guard:** `admin_3field_minimal_surface` in `scripts/admin-accounts.cjs` runs through `scripts/test_admin_onboarding.cjs`. `single token source enforces DESIGN.md tokens without duplicate overrides` in `scripts/member-design.cjs` runs through `scripts/test_portal_onboarding.cjs`. `web/src/test/guards.test.ts` checks visible copy. known gap — DS1 (automated screenshot baseline).
- **Applies to:** `web/`, every admin create form.
- **Why:** Configuration that needs explaining is the product failure Tollarch exists to avoid.

## INV-20 CLEAN-ROOM

- **Statement:** New API is AGPL. Tollarch borrows its design only and never copies or line-by-line adapts its code.
- **Guard:** known gap — H1 (review only: the pull request checklist; no automated guard).
- **Applies to:** the whole repository, including tests, fixtures and comments.
- **Why:** Tollarch is Apache-2.0; copied AGPL code would change the license obligations of everyone who ships it.
