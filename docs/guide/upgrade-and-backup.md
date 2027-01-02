Day-to-day operations · 3 / 3 · [简体中文](upgrade-and-backup.zh-CN.md)

# Upgrade and backup

> This guide describes the source tree. See the [roadmap](../roadmap.md) for the first public release checks.

On SQLite, Tollarch stores its state in a single SQLite database and seals provider credentials with a key kept outside the data volume. Back up the database and sealing key before changing images. Check when the automatic snapshot applies below.

## Upgrading from Portico

Upgrade directly in one maintenance window. Test on a copy first. Stop all old writers before starting the new process. Only new installations need empty volumes.

For Compose, keep the previous project files. The renamed project creates new volumes by default. Set `external: true` and the actual existing volume `name` on both `tollarch-data` and `tollarch-keys` in the top-level `volumes` section. Pass the actual database path under `services.tollarch.environment`. Verify both mounts before starting. Stop if the expected database or sealing key is missing. With an external key, verify the configured key source instead.

1. Record the current image digest, configuration and model names. Back up the database and the separate key volume. Keep the same PostgreSQL database. For SQLite, reuse the volume and filename. Point `TOLLARCH_DATABASE` at the actual mounted file, for example `/var/lib/tollarch/portico.db`. Adjust the path if the mount moves.
2. Move settings to `TOLLARCH_*`, preserving values and key sources. Update the command to `tollarch-server`, mounts, probes and monitoring. For [installed plugins](https://github.com/caoergou/tollarch-plugins/blob/main/docs/upgrade-and-withdrawal.md), copy each signed `*.portico.json` file to `*.tollarch.json` in a fresh directory. Keep the same signed bytes, public key and report mount. Keep existing model names in configuration. If you change a sample slot, update grants and clients together. Keep the same sealing key.
3. Start one replica. Existing personal keys still work. New keys start with `tla_`. Check administrator access, models, balances, open holds, historical request IDs and a test request. Configured static keys get new IDs, so use request IDs across the change. Read the new response header `X-Tollarch-Request-Id`. Change outgoing `X-Portico-*` headers on proxies, plugins and clients at the same time, including session and run IDs. The new server only reads `X-Tollarch-*`.
4. Before restoring traffic, check archive rules and authorization plugins that match static `cfg_` IDs. Update the rules to match the new IDs and verify the effective retention level and access decision. Keep the old IDs for historical archive and ledger lookups.
5. Members can keep using valid personal keys. To switch CLI tools, back up the client files, run the previous binary's `portico reset --all` to restore managed settings, then run `tollarch login` and `tollarch setup`. Compare backups before resolving any conflicts with manual edits.
6. Restore traffic after validation. On failure, stop the new server, preserve its state and restore the previous image, configuration, database backup and keys together. If traffic has resumed, reconcile new charges before restoring an earlier snapshot or those records will be lost.

## What to back up

Keep off-host backups of two separate things:

1. **SQLite data volume** (`tollarch-data`, mounted at `/var/lib/tollarch` for the Docker image in both [installation methods](install.md), with `/data` as the standalone binary’s default directory): stores the active SQLite file (default `tollarch.db`, often `portico.db` after an upgrade), including members, key metadata, sealed provider accounts, spend limits, holds, audit records, and the usage ledger.
2. **Credential sealing key**:
   - If you used first-run `/setup`, keep both the `tollarch-keys` volume (`/keys`) and the one-time key backup you downloaded after setup.
   - If you supply the sealing key through the environment, back up `TOLLARCH_CREDENTIAL_SEAL_KEY` (and `TOLLARCH_PREVIOUS_CREDENTIAL_SEAL_KEY` when rotating). The default `compose.yaml` forwards those two variables; if you use `TOLLARCH_CREDENTIAL_SEAL_KEYS` for multi-key keyring rotation, add `TOLLARCH_CREDENTIAL_SEAL_KEYS` explicitly under `services.tollarch.environment` in `compose.yaml` and back up its value as well. After starting with a new primary key alongside the previous key, run `tollarch-server reseal` to re-encrypt saved provider and proxy credentials before removing `TOLLARCH_PREVIOUS_CREDENTIAL_SEAL_KEY` (or the retired entry from `TOLLARCH_CREDENTIAL_SEAL_KEYS`).
   - Store the sealing key in a restricted secret store **outside** the host and data volume. Without it, Tollarch cannot decrypt saved provider API keys or outbound proxy passwords.

## Automatic pre-migration snapshots and downgrade protection

Every time Tollarch starts with a different program version or detects pending database migrations, it protects your data before executing any DDL:

- **Numbered migrations.** The current source tracks migrations in `schema_migrations` and mirrors the version in SQLite's `PRAGMA user_version`. A build made before the first public release can lack that table. Startup refuses an untracked or newer database. Preserve the old image, database and key volume together. Do not invent migration rows or assume an in-place upgrade based on a version label.
- **Data version 4**. Use the current source or a release that supports version 4. This version records whether a charge is an estimate. Upgrading leaves earlier amounts and pending requests unchanged. The minimum program label `v0.1.0` refers to the first public release target. The withdrawn private preview used the same number and predates these migrations.
- **Automatic `VACUUM INTO` snapshot**: Before applying any schema changes, Tollarch writes a consistent SQLite snapshot to `<data_dir>/backups/pre-<old-version>-<UTC>.db` (directory mode `0700`, file mode `0600`). Sealed credentials remain encrypted inside the snapshot.
- **Fail-closed on backup error**: If the snapshot cannot be written (for example due to permissions or disk space), Tollarch exits without modifying the active database.
- **Retention and location**: After a successful start, Tollarch keeps the 5 most recent snapshots by default. Override in `.env`:

  ```env
  TOLLARCH_BACKUP_DIR=backups
  TOLLARCH_BACKUP_RETENTION=5
  ```

  Any manually created `TOLLARCH_BACKUP_DIR` inside the data volume must be writable by Tollarch and have mode `0700`.

> Automatic snapshots live on the same volume as the database by default. Copy them off-host regularly so a volume or disk failure cannot take both the database and its backups.

Source images built without `--build-arg VERSION=…` report `dev`. Changing between two such builds will only trigger a snapshot if a schema migration is pending. Keep the exact previous image. Stop the instance and copy the database and key backups off-host before upgrading.

## PostgreSQL

Set `TOLLARCH_DATABASE_URL=postgres://…` to keep state in PostgreSQL instead of SQLite. Tollarch initializes the same Schema `v1` baseline under a cluster-wide advisory lock on first start and refuses to start against a newer `schema_migrations` version.

**Before every upgrade**, back up the database with `pg_dump` and keep the sealing key separately. PostgreSQL deployments have no automatic snapshot.

### Move from SQLite

1. **Keep the SQLite volume**. Back up the database and key before switching. With `persistence.existingClaim`, the volume is already managed outside the chart.
    - **Chart-created claim** → check the pod's namespace and mounted claim name. The default release `demo` uses `demo-tollarch`.
    - **Before `helm upgrade`** → run `kubectl -n "$NAMESPACE" annotate pvc "$CLAIM" helm.sh/resource-policy=keep` with those values. Switching to PostgreSQL drops the claim from the chart. To return to SQLite, mount the saved claim with `persistence.existingClaim`. It contains only the data from before the switch.
2. **Stop Tollarch** → run the dry run → copy the database. Replace both example SQLite paths below with the actual file you backed up.

```sh
tollarch-server migrate-to-postgres --sqlite-path /var/lib/tollarch/tollarch.db --postgres-url "$TOLLARCH_DATABASE_URL" --dry-run
tollarch-server migrate-to-postgres --sqlite-path /var/lib/tollarch/tollarch.db --postgres-url "$TOLLARCH_DATABASE_URL"
```

3. **Check row counts and spend totals** → set `TOLLARCH_DATABASE_URL` → start Tollarch. Existing keys keep working.
4. **Using `tollarch-server keys`?** Set `TOLLARCH_OPERATOR_SOCKET=/keys/operator.sock`. PostgreSQL deployments have no local database directory.

### Rolling upgrades with Helm

**Wait for the new pod** → stop new traffic to the old pod → finish running requests → exit.

1. **Stop new traffic**. On Kubernetes 1.30+, set `lifecycle.preStop.sleep.seconds: 10` to give the load balancer ten seconds to remove the old pod.
2. **Finish running requests**. Set `drainTimeoutSeconds: 45` for a 45-second wait after the hook. The default is 15 seconds. Tollarch cancels requests still running at the deadline.
3. **Check the total**. With these settings, keep `terminationGracePeriodSeconds` above 55 seconds. The chart default is 120.

### Check multiple replicas

- **Deploy** with [`values-postgres-replicas.yaml`](https://github.com/caoergou/tollarch/blob/main/deploy/helm/tollarch/values-postgres-replicas.yaml). Provider routes, fixed model names, session pauses and member visibility still poll every 1.5 seconds. See [Multiple replicas](multi-replica.md) and [Known limitations](../known-limitations.md).
- **Verify** with a manual run of `scripts/multi-replica-acceptance.sh`. Three replicas share PostgreSQL 16 to check next-request access and guardrails, concurrent spending limits and a crash during a stream.

<details>
<summary>Guardrails returned 503. What should I check?</summary>

- **Database latency and pool capacity**. Guarded model attempts, native token counts, local estimates and administrator tests read the saved policy. Each request waits at most one second including connection time. Concurrent requests can share a read and a request may wait for two reads in a row.
- **Request record**. A `503 guardrail_policy_unavailable` ends the request without trying another provider. If a previous attempt reached a provider, check `X-Should-Retry` before retrying.
- **Policy**. Older replicas may use a cached policy until replaced. A damaged policy blocks all guarded model requests on the new replicas until an administrator [replaces it](../api.md#8-safety-guardrails).

</details>

## Safe upgrade checklist

These steps are for Compose. For an instance that runs with `docker run`, use [Upgrade a single container](#upgrade-a-single-container).

Use these registry steps only for a verified release and a supported source database. For a local build, test with a copy first, keep the local image override and skip the registry pull.

1. Read the [steps for each release](#steps-for-each-release) after yours. Record the current `TOLLARCH_IMAGE` tag before making changes, and confirm you have an off-host copy of the credential sealing key and a recent database backup.
2. Set `TOLLARCH_IMAGE` in `.env` to the verified release image. Alternatively, use the new release’s `compose.yaml` and remove any image override. Run `docker compose config --images`. Stop if the image differs from the verified reference.
3. Pull the verified image and recreate the container. The source Compose file disables automatic pulls, so override the pull policy for this command only.

   ```sh
   docker compose pull --policy always tollarch
   docker compose up -d tollarch
   ```

4. Confirm Tollarch is healthy and check that the pre-upgrade snapshot was written:

   ```sh
   curl -fsS http://127.0.0.1:8080/healthz
   docker compose logs --tail=50 tollarch
   ```

5. Send one test request with an existing personal key and verify it appears under **Request records**.

### Upgrade a single container

These steps are for an instance that runs with `docker run` and keeps its data in the default SQLite database. They use `tollarch-run.sh` and `tollarch.env`. If you do not have these files yet, do steps 1 and 2 of [Change settings later](install.md#change-settings-later) first. Run all commands in the directory of the two files.

1. Do step 1 of the checklist above. Then give the image that you run now a second name, and build the new one. Tollarch keeps running meanwhile.

   ```sh
   docker tag "$(docker inspect --format '{{.Image}}' tollarch)" tollarch:previous
   docker build -t tollarch https://github.com/caoergou/tollarch.git
   ```

2. Stop Tollarch and copy its data directory out of the volume. Move an earlier copy with this name away first.

   ```sh
   docker stop tollarch
   (umask 077; docker cp tollarch:/var/lib/tollarch - > tollarch-data-backup.tar)
   ```

   Store a copy of this file off the host. It does not contain the sealing key, which you keep separately.

3. Check that the last line of `tollarch-run.sh` is `tollarch`, also after an earlier rollback. Then start the new image:

   ```sh
   docker rm tollarch
   sh tollarch-run.sh
   ```

   Run `docker logs tollarch` until it shows `tollarch listening`. If it shows an error instead, [roll back](#roll-back-a-single-container).

4. Do step 5 of the checklist above.

## Steps for each release

Before you upgrade, read the steps of every release after the one you run, newest first. Changes that need nothing from you are in the [release notes](https://github.com/caoergou/tollarch/releases). Before `1.0.0`, a minor version may change configuration or behavior.

### v0.1.0 (not released yet)

These steps are for an instance that runs an earlier build of the source. A new installation needs none of them.

**Before the upgrade:**

- **Shared group limits.** They now count the service accounts of the group, disabled ones included, so a group can reach its limit at once. In **Members** → **Groups & limits**, compare each **Shared group limit** with what its members and service accounts spent together. Raise it, or move the service accounts to a group of their own.
- **Members of several groups.** For a period that a group of the member which is not paused limits too, a paused group no longer pauses the member: the limits of the groups that are not paused apply. Where only paused groups limit a period, the member stays paused. To stop one person, pause that member. When the groups that are not paused limit the same period in several currencies and the exchange rate is set, Tollarch compares the amounts, and the limits of one group apply for that period. Without the rate, the highest amount of each currency among these groups applies. Check the limits on the page of each such member.
- **Search.** With a search plugin, everyone with a grant for `tool:web-search` or `*` can search right after the upgrade. Review these grants.
- **Reverse proxy.** Set [`trusted_proxies`](install.md). Otherwise request records and sign-ins do not show the address of the caller. With it, a key whose IP allowlist holds only the address of the proxy refuses its callers: list their addresses instead.
- **Stored addresses.** Tollarch keeps the source IP of every request for 90 days. Set `ip_retention_days` (`TOLLARCH_IP_RETENTION_DAYS` in Compose) for another period.
- **Clients that send video.** Some requests with a clip are now refused before they reach a provider: the ID of a file uploaded to a provider, an address in a private network or with a user name, inline data that is not base64 or is over 8 MiB when decoded, and, in Chat Completions, a clip in a system or assistant message. Change these clients to a public web link or to inline base64 data, in a user message.
- **Video.** Set `resources.limits.memory` of the Helm chart to `1Gi` if members send video. See [Memory for video](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/README.md#memory-for-video) and [Until the upgrade is settled](#until-the-upgrade-is-settled).
- **PostgreSQL with a large ledger.** Choose a quiet time. The first start creates indexes, and model requests wait for them, also on earlier replicas. With millions of records this can take minutes.
- **Accounts that prefer CNY.** Many more models of Alibaba Cloud (Beijing), DeepSeek, MiniMax, Moonshot AI, StepFun, Tencent, Volcengine and Zhipu AI now have a CNY price. Accounts with CNY as the **Preferred catalog currency** use it instead of the USD price. This includes the account of a reseller whose model has the price of one of these catalog entries. Set the CNY exchange rate in **Settings** first. While it is missing, a route with a CNY price does not take a request that Tollarch has to check against a spending limit in another currency. If the model has no other route that can take the request, the call is refused. It returns `503 missing_exchange_rate` when the missing rate stopped every route of the model. When another route was refused for a reason of its own, the call can return that reason instead. Two cases are not affected: a model with `quota_exempt: true`, which skips spending checks, and a model with another route whose price needs no conversion, because Tollarch skips the route without a rate and uses that one.
- **Your own catalog** (`TOLLARCH_CATALOG_URL`). `off_peak` has a new form with `peak` hours. Add `prices` or `off_peak` to an entry that has to replace the bundled price.

**During a rolling update,** replace all replicas soon after each other. Pause task sessions and accept changed MCP tools only after the last one. Load an **Inbox** page from before the upgrade again before you accept a tool. See the notes on [guardrails](#guardrail-personal-data-formats) and [official prices](#prices-of-model-names-with-a-prefix).

Wait until every replica is upgraded before removing individual permissions. An older replica ignores the grant revision and can remove a replacement permission. Reload **Members** and review the grant again before removing it.

**After the upgrade:**

- **`503 ledger_unavailable` under a shared group limit.** Read the gateway log first: this answer has several causes. Only when the log names a service account whose groups cannot be read does the following apply, and a higher limit does not help then. It comes from a change made directly in the database, so the console cannot repair it: set `groups_json` of the account in the table `principals` to the list of the groups it belongs to, such as `["eng"]`. For a deleted account, restore its record, or wait until the periods in which it spent money or still holds a reservation have ended.
- **Provider accounts.** Earlier builds could erase billing settings. Open **Edit provider** on each account with a subscription, a contract multiplier or a preferred catalog currency, and set again what is missing: the subscription under **Settlement mode**, the other two under **More settings**.
- **Prices.** Open **Inbox** for models without a price, and for models whose price is in another currency than a spending limit while the exchange rate is missing: members with such a limit cannot call them. Add the cache write price to custom prices of providers in the Messages format. DeepSeek at the catalog price now costs the official price, up to twice as much as before, so check the limits of its users. For Volcengine accounts with CNY as the **Preferred catalog currency**, `deepseek-v4-1-flash-261017` and `deepseek-v4-1-flash-261214` now cost CNY 2 for input, 8 for output and 0.04 for cache reads per 1M tokens in peak hours, instead of 1, 4 and 0.02 at all hours; the price at other times stays the same. It is different for a model at a provider that the catalog does not know, such as a reseller, when the account prefers CNY and the model has its price only because its name starts with `volcengine/`, as in `volcengine/deepseek-v4-1-flash-261214`. Such a model now costs 2, 8 and 0.04 at all hours, instead of 1, 4 and 0.02 at all hours. If the provider charges less, set a custom price or a contract multiplier. See [Prices of model names with a prefix](#prices-of-model-names-with-a-prefix). A price that you set yourself stays as it is.
- **Paused spending.** It stays paused, but the limits from before are not known. For a member, choose **Check limits**; for a group, open it. Save the limits, then choose **Resume spending**. Saving limits alone no longer resumes.
- **Paused task sessions.** A cache key no longer makes a session. A session that was known by its cache key, such as one of Codex, starts again as a new one, and the pause of the old one has no effect: pause the new one if it still has to stop. A client that sends only a cache key, such as an older OpenCode, has no session and cannot be paused as one. To stop it, pause the member or the service account.
- **Sign-ins.** Signing out does not end a session from before the upgrade on the server. A replica that still ran the earlier build during a rolling update could not end a new session either, so this also concerns everyone who signed out during the update. To end these sessions at once, choose **Sign out everywhere** on the page of the member once all replicas are replaced. Members can choose **Sign out everywhere else** under **Account** themselves.
- **Codex, Pi, Gemini CLI and `dsh`.** Ask members to run `tollarch update` and then the same `tollarch setup` command again. The earlier settings do not work. A member who chose a model with `--model` names it again: without options, setup now takes the recommended one. After this, `tollarch reset` can ask for `--force`; check first whether you changed the files since the first setup. Codex has to be 0.118 or later, `dsh` 0.3.0 or later.

**Scripts that call the management API** need these changes:

| Call | Change |
| --- | --- |
| `DELETE /admin/api/grants/{user}/{permission}` | Pass the grant’s `?revision=<revision>` from `GET /admin/api/entitlements` or use `?request=<id>` to undo one approval. Without either, the request returns `400`. On `409`, reload and review the new grant before deciding whether to remove it. |
| `PUT /admin/api/connections/{id}` | A billing setting that you leave out is kept. To reset it, send `"billing_mode": "paygo"`, `"cost_factor_bps": 10000` or `"preferred_currency": ""`. |
| `POST /admin/api/connections/{id}/publish` | Include the account’s `revision` from `GET /admin/api/connections` in the JSON body. A missing or `null` revision returns `400`. On `409`, reload the account and review the changes before publishing again. |
| `PUT /admin/api/limits/…` | An amount above zero no longer resumes paused spending. Send `{"revision":…,"paused":false}` with `PUT` to `/admin/api/limits/members/{user}/pause` or `/admin/api/limits/groups/{group}/pause` too. |
| `PUT /admin/api/groups/{group}/members` | An ID with white space around it returns `400` and changes nothing. It was trimmed before. |
| `PUT /admin/api/channels/{id}` | With a new `base_url`, the account starts as pay-as-you-go, without its subscription, contract multiplier and preferred currency. Set them again when the new address has a plan or a contract price too. When the call moves one route of a shared account to an account of its own, check that new account. |
| `PUT /admin/api/guardrails` | `"enable_secrets": false` together with an `action` other than `off` returns `400`. Name the kinds to turn off in `off_kinds`. A policy that was saved this way before keeps working and can be saved again. |
| `POST /admin/api/models/rename` | When fixed names point at the model, send them in `fixed_names`, also when they stay as they are. A missing list counts as empty, and a mismatch returns `409` with the current names. Reading the fixed names needs a sign-in with an account, not a key. |
| `POST /admin/api/drift/{server}/{tool}` | Send `pending` from `GET /admin/api/drift`. The answer is `409` when another version waits. `GET /admin/api/drift` answers `503 ledger_unavailable`, not an empty list, when the changes cannot be read. |
| `GET /admin/api/channels` | `account_results` is gone. Read `health_verdict`, which has a state and figures for each provider. |
| `GET /admin/api/audit` and its CSV | Add `origin=all` to include the tests of administrators. The first CSV column, `time`, is now named `time_utc`. A `from` or `to` that is neither a date nor an RFC 3339 time returns `400`. In the JSON of `kind=config`, new `billing_group.update` events have the `target_kind` `person` or `service_account` and new `oidc.sign_in` events have `person`; earlier events keep `principal`. |
| `GET /admin/api/usage` | `cost` and `pending_cost_rows` in `by_user` leave out the tests of administrators. Add `test_cost` to `cost` for the earlier sum. |
| `GET /admin/api/usage`, `GET /admin/api/usage/billing` and `GET /admin/api/usage/export.csv` | The billing group query parameter and response field are `billing_group_id`, and the CSV column is `x_tollarch_billing_group_id`. A `team_id` parameter returns `400`; the old response field `team_id` and CSV column `x_tollarch_team_id` are gone, without an alias. Update scripts before upgrading; the first start renames the stored column in SQLite and in PostgreSQL. |

## Guardrail personal data formats

A guardrail policy saved before international phone numbers (`INTL_PHONE`), North American phone numbers (`US_PHONE`), US Social Security numbers (`US_SSN`) and IBANs (`IBAN`) were added keeps checking only what it checked before. When `enable_pii` was already on, those four kinds start off in memory on every replica running this build without writing on read, and **Settings** → **Safety guardrails** shows the affected groups as **Partly on**. The first save writes those four kinds into `off_kinds` and moves the policy to the new generation, so saving other changes keeps them off. Turning `enable_pii` off and back on through the API without sending `off_kinds` also keeps them off. On the page, a group that you turn off, save and turn on again checks all its formats. When `enable_pii` was already off before the upgrade (or on a fresh installation, where personal data checks start off), turning personal data on afterwards enables all built-in formats.

**To turn the new formats on**, open **Settings** → **Safety guardrails**, click the switch of each group marked **Partly on** once, and save. A group that is off also turns on with all its formats. Or send `PUT /admin/api/guardrails` with an `off_kinds` that does not name those kinds.

**During a rolling update,** change guardrail settings only after every replica runs the new build. An earlier binary has no `kinds_version` field and does not recognise the new kinds: when it saves the policy, it drops `kinds_version` (so newer replicas read the policy as generation 1 and switch the four new kinds off again) and drops unknown kinds such as `IBAN` from `off_kinds`.

**Before a rollback,** or after any build before this change has saved the guardrail policy, plan to re-check personal data settings once you are back on the new build: open **Settings** → **Safety guardrails**, check the personal data switches, and turn the new formats on again.

## Prices of model names with a prefix

Earlier versions read the part of a model name before `/` as a price list. A model `google/gemini-2.5-pro` at a provider that the catalog does not know had the price of Google without anyone choosing it. This version prices such a model only after you choose; see [Use the official price for a reseller](limits-and-billing.md#use-the-official-price-for-a-reseller).

**Models that have a price this way keep it.** At the first start, Tollarch chooses the same entry of the catalog for them. The amounts stay the same, except where the catalog of this version has a new price for the entry, and the source reads **Official price of Google**, or **Catalog price of** another provider when the name led to the list of a reseller. The change history has one record for each provider account. It happens once, also when several replicas start together.

- With a catalog address (`TOLLARCH_CATALOG_URL`), this waits until the catalog has been read. Until then the earlier rule applies to these models. With `off`, the bundled catalog decides at the first start.
- A name that is not in the catalog had no price before and has none afterwards. It gets no price later when the catalog adds the name: choose it then.
- A model with a custom price, or at a subscription, is left alone. When you remove the custom price later, the model is unpriced until you choose.
- **Requests outside peak hours can cost more.** Some models, such as `deepseek/deepseek-v4-pro`, had the lower price of their maker at those hours. A chosen price is always the peak price. Set a custom price or a contract multiplier when the provider does charge less.

**During a rolling update,** wait for every replica to run this version before choosing an official price or enabling **Charges the makers' official prices**. An earlier version does not know the choice: it falls back to another price source if the account has one—such as the account's default price, the provider's model list, or the catalog entry of the provider (for example OpenRouter)—which can count costs too low and let spending limits pass more requests. When there is no other source of a price, the earlier version treats the model as unpriced, so members with a spending limit cannot call it there.

**Before a rollback,** set a custom price for every model using an official price, including automatic matches. Then turn off account-level official pricing. Otherwise the earlier version uses another price from the account or leaves the model unpriced. Costs that are already recorded stay, and limits still count them. The earlier `migrate-to-postgres` refuses a SQLite database that this version has opened; run the command of this version.

## Until the upgrade is settled

An earlier version can refuse to start on a database that holds a value it does not know. This version leaves such a value out, writes one line about it to its log, and keeps it in the database for the later version. A version from before video input still refuses. As long as you may return to one:

- run no **Video input** test of a model;
- do not turn on **Video** for a provider, neither on the page of a model nor through the API or a pasted configuration;
- add no model that takes video: a new model accepts the input types that the model list of its provider or the catalog names.

If one of these happened, the earlier version stops with `invalid feature probe history in database` or `input_modalities must contain text, optionally with image`. To undo it:

1. Stop Tollarch and copy the database.
2. Run these two statements on the database, with `sqlite3` pointed at the existing SQLite file or with `psql`:

   ```sql
   UPDATE deployments SET input_modalities_json = REPLACE(REPLACE(input_modalities_json, ',"video"', ''), '"video",', '') WHERE input_modalities_json LIKE '%"video"%';
   DELETE FROM channel_feature_probes WHERE probes_json LIKE '%"feature":"video"%';
   ```

3. Start the earlier version.

The first statement turns video off for every model. The second removes the results of all feature tests of the models that had a video test; run the tests again when you need them. Requests, costs, limits and keys stay as they are.

## Safe rollback steps

If you need to roll back to a previous version after a schema or version change, follow these steps for SQLite with Compose. For PostgreSQL, restore the matching pre-upgrade database backup and configuration instead of replacing SQLite files. With `docker run` and the default SQLite database, use [Roll back a single container](#roll-back-a-single-container).

1. Stop Tollarch cleanly and ensure no other process has the data volume open:

   ```sh
   docker compose stop tollarch
   ```

2. Identify the exact SQLite path from the running configuration recorded before shutdown. Save a separate copy of that file and its matching `-wal`, `-shm` and `-journal` files, if present. For example, the sidecars for `portico.db` are `portico.db-wal`, `portico.db-shm` and `portico.db-journal`.
3. Stage the verified snapshot or offline backup beside that database with the suffix `.restore`. Preserve ownership and set mode `0600`. Move the matching sidecars aside, then atomically rename the staged file over the original path. Restore `portico.db.restore` to `portico.db` or `tollarch.db.restore` to `tollarch.db`. Never create a second database under a different name.
4. To return to Portico, restore the previous Compose project, service name, image, settings, mounts and sealing key together. Start that service using its original command. For a rollback between Tollarch builds, set `TOLLARCH_IMAGE` in `.env` to the saved image, keep the original sealing key and start without pulling:

   ```sh
   docker compose up -d --pull never tollarch
   ```

5. Verify that an existing personal key works, historical usage is visible, and a saved provider account still passes a test probe.

### Roll back a single container

These steps are for the default SQLite database. They return to the image and the copy that you kept in [Upgrade a single container](#upgrade-a-single-container). First read the notes that start with **Before a rollback** above, and [Until the upgrade is settled](#until-the-upgrade-is-settled).

1. In `tollarch-run.sh`, change the last line from `tollarch` to `tollarch:previous`. Then replace the container and read the log:

   ```sh
   docker stop tollarch
   docker rm tollarch
   sh tollarch-run.sh
   docker logs tollarch
   ```

   Repeat the last command until the log shows `tollarch listening` or an error. With `tollarch listening`, all data is kept: go to step 4. If the log shows an error instead, such as a data version that `is newer than supported version`, the earlier image cannot read the upgraded database: go on with step 2.

2. Stop Tollarch and restore the copy into a new volume. The current volume stays as it is. If `tollarch-data-restored` already exists from an earlier rollback, use another new name.

   ```sh
   docker stop tollarch
   docker create --name tollarch-restore -v tollarch-data-restored:/var/lib/tollarch tollarch:previous
   docker cp - tollarch-restore:/var/lib < tollarch-data-backup.tar
   docker rm -v tollarch-restore
   ```

   The copy ends at the moment of the upgrade. Requests, spending and changes after it are only in the old volume.

3. In `tollarch-run.sh`, change `tollarch-data` to `tollarch-data-restored`. Then repeat the commands of step 1.
4. Do step 5 above.

---

[← Inspect a request](inspect-request.md)

**Reference**: [API reference](../api.md) · [Self-hosting reference](https://github.com/caoergou/tollarch/blob/main/deploy/selfhost/README.md) · [Invariants](../invariants.md)
