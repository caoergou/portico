# Archive Record Format (`ARC0`)

> **Deployment boundary (INV-08)**: Archiving is **disabled by default** (`archive.enabled: false`). When opted in by an operator, `archive.dir` must point to a dedicated volume strictly separate from Tollarch's `data` (`state`/`ledger`) and `keys` directories, and `Reader.Query`/`Reader.Get` require an explicit non-empty `Principal` scope.

Status: Draft specification (`arc0/v1`), tracking card `ARC0` (`Refs #30`).

## Purpose and Invariant Scope

Tollarch's core invariant `INV-08 NO-CONTENT-AT-REST` states that request and reply bodies are not written to disk and do not enter logs. The official request/response archive plugin (`plugins/archive`) is the sole, explicit, **off-by-default** opt-in exception to `INV-08`.

When the archive plugin is disabled (the default), no archive routes are exposed, no archive sink is opened, and no request or response body touches disk or logs. When an administrator explicitly enables archiving for a group or key, only matching calls enter the plugin pipeline.

`INV-07 NO-SECRET-LEAK` continues to hold without exception: API keys, upstream credentials, `Authorization` headers, `Cookie` headers, and matching secret patterns must be redacted before a record is serialized or written to any sink.

## Storage Layout

Objects are partitioned by principal, key, and UTC date so that filesystem or object-storage access policies can be scoped by prefix:

```text
p=<principal>/k=<key>/dt=<YYYY-MM-DD>/<request_id>.json
```

All path segments (`principal`, `key`, `date`, `request_id`) are validated against strict allowlists before constructing a path. Path traversal segments (`..`, `.`), directory separators (`/`, `\`), NUL bytes, and control characters are rejected.

On local directories (`LocalDirSink`):

- Directories are created with mode `0700`.
- Records are written to a temporary file (`0600`) in the target directory and atomically promoted via rename.

## Record Schema (`arc0/v1`)

`arc0/v1` is a versioned JSON object designed as a strict superset of legacy gateway archive records. Unknown fields from future versions may be ignored by older readers; missing fields remain empty/omitted rather than coerced to fabricated zeros (`INV-03`).

```json
{
  "schema_version": "arc0/v1",
  "request_id": "req_01JXYZ...",
  "timestamp": "2026-12-18T14:00:00Z",
  "principal": "alice",
  "group": "research",
  "key_id": "key_123",
  "external_id": "ext-abc",
  "key_fingerprint": "sha256:...",
  "protocol": "chat",
  "model": "gpt-4o",
  "provider": "openai",
  "stream": true,
  "tier": "required",
  "status": "complete",
  "incomplete_reason": "",
  "request_headers": {
    "content-type": "application/json",
    "authorization": "[REDACTED]"
  },
  "response_headers": {
    "content-type": "text/event-stream"
  },
  "messages": [
    { "role": "user", "content": "Hello" }
  ],
  "response_text": "Hi there.",
  "reasoning": "",
  "tool_calls": [],
  "usage": {
    "input_tokens": 12,
    "output_tokens": 4,
    "total_tokens": 16,
    "known": true
  },
  "metadata": {}
}
```

### Status Values

- `complete`: full request and final response captured and persisted.
- `incomplete`: response or sink write did not finish cleanly; `incomplete_reason` records why (for example, mid-response write failure or truncated stream).

### Legacy Record Compatibility

Legacy unversioned records produced by an earlier gateway omit `schema_version` and may use simpler field names (`prompt` / `request_body`, `reply` / `response_body`, `key`, `user`, `created_at`). `LegacyReader` normalizes legacy records into the `arc0/v1` `Record` struct on read while preserving original identity fields so callers query legacy and `arc0/v1` records through one interface.

## Integrity Tiers

Archiving is configured per group or per key with one of three modes:

| Tier | Default | Admission before egress | Sink failure during or after call |
| --- | --- | --- | --- |
| `off` | Yes | No-op; nothing buffered or written. | N/A |
| `best_effort` | No | Never blocks or refuses egress. | Failed write is dropped and counted in metrics; the model call is unaffected. |
| `required` | No | Confirms capacity in the bounded local buffer before egress; refuses the call with `ErrBufferFull` if full. | Model call still completes; the record is marked `incomplete`; the scope enters fail-closed state and refuses new calls in that scope until recovered. |

## Redaction Rules

Before any record leaves memory for a sink, redaction runs over headers, message text, response text, reasoning, tool calls, and metadata:

1. **Headers** stripped (replaced with `[REDACTED]`): `Authorization`, `Proxy-Authorization`, `x-api-key`, `api-key`, `x-goog-api-key`, `Cookie`, `Set-Cookie`, and any header whose name contains `secret`, `token`, `password`, or `api-key`.
2. **Secret patterns** masked in strings: common provider key prefixes (`sk-`, `pk-`, `ghp_`, `github_pat_`, `AKIA`, `AIza`), `Bearer <token>` values, and `key=` / `token=` / `api_key=` query or assignment values.
3. **Structured fields** in metadata/tool arguments whose key matches sensitive names (`api_key`, `apikey`, `authorization`, `cookie`, `set-cookie`, `password`, `secret`, `access_token`, `refresh_token`, `client_secret`) are replaced with `[REDACTED]`.

## Four Extension Points

The plugin attaches to the gateway pipeline through four typed extension points designed so the contract can later move out of process:

1. **`ScopeDecision`**: Evaluates principal, group, and key against configured scope rules and returns the effective tier (`off`, `best_effort`, or `required`) plus the scope key.
2. **`AdmitBeforeEgress`**: Called before outbound egress. For `off`, returns a nil/no-op session. For `best_effort`, opens an unbounded-refusal capture session without blocking egress. For `required`, checks fail-closed state and reserves a slot in the bounded buffer, returning `ErrScopeFailClosed` or `ErrBufferFull` on refusal.
3. **`CaptureChunk`**: Receives streaming or non-streaming content deltas (text, reasoning, tool calls) and tracks them in the session buffer. On a `required` tier write error, marks the session `incomplete` and transitions its scope to fail-closed.
4. **`OnComplete`**: Receives final completion status, settled usage, and response headers; redacts the assembled record, persists it to the configured `Sink`, releases the reserved buffer slot, and updates counters.

## Query Views

Readers support identity-trimmed queries scoped by principal, key ID, `external_id`, `key_fingerprint`, and UTC time range. Results project to one of three views:

- `inputs`: user turns only (`messages` filtered to `role == "user"`), omitting assistant output, reasoning, tool calls, and headers.
- `text`: user turns plus final assistant `response_text`, omitting raw headers, reasoning, and tool calls.
- `full`: the complete redacted `arc0/v1` record.

A query scoped to principal `A` must never return records belonging to principal `B`.
