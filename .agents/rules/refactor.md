# Refactor rules

Status: v1, 2026-12-02.

Read before moving code between files or packages, and whenever your card type is "move-only".

## Two card types

| | Move-only card | Behavior card |
| --- | --- | --- |
| Purpose | Relocate code; nothing a caller observes changes | Change what a user or caller observes |
| Existing test assertions | None may change | Only the assertions the card lists may change |
| Test edits allowed | Package clause, imports, identifiers the move forces | Those listed in the card |
| Proof | Black-box baseline shows zero difference | Each expected difference is listed in the card and in the pull request |
| An unlisted assertion has to change | Stop and report | Stop and report |

## Move and modify are two commits

1. The move commit only moves. `git diff -M` shows renames. Inside moved files only the package clause, imports and package qualifiers differ. The commit body says "move only" and lists the commands you ran.
2. A modify commit comes after, and only in a behavior card.

- Never mix the two: a reviewer cannot see a change hidden inside a move.
- During a move do not reformat, rename, reorder or tidy. If you notice a bug, write it in your report and leave it.
- A move commit has no line limit. A modify commit stays under about 400 changed lines.

## Black-box baseline

- The baseline watches the gateway only from outside: HTTP status, allowlisted response headers, error envelope JSON, SSE bytes, and ledger row shape (rows, attempts, request IDs). Cards H2a, H2b and H2c add it.
- Run it on your starting commit: it must be green. Run it after every commit: zero difference.
- On any difference, stop. A move-only card never regenerates a golden file.
- Unit tests that move with their package and still pass prove little, because you edited them. The baseline is the proof.

## Import matrix guard

- Allowed imports between `internal` packages are an explicit list that a guard test reads (card H2c). Its file name and row syntax are in that test's header comment.
- The list is a ratchet. A card may delete rows it makes unnecessary. It adds rows only for a package it creates: one row per allowed import, in the commit that creates the package, exactly as the card names them.
- Never add a row to make an existing violation pass.
- True today and to be kept: `internal/model`, `internal/pricing` and `internal/meter` do not import `internal/gateway`; only `cmd/tollarch-server` imports `internal/gateway`; `meter`, `auth`, `catalog`, `hooks`, `mcp`, `skills` and `envyaml` import no other internal package.

- Storage seams: callers outside `internal/access` should depend on narrow interfaces (`ConfigRepository`, `IdentityRepository`, `QuotaCoordinator`, `LedgerRetentionStore`) rather than adding new concrete `*access.SQLiteStore` references.
- Extension pipeline: new extension points register on `internal/ext` typed stages instead of adding untyped `any` events to `internal/hooks`.
