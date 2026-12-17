---
name: coding-standards
description: How Go code is written here. Covers layering (rest owns HTTP, domain takes a request struct and context, storage owns SQL), where shared code lives, API and error rules, dependency injection and naming, database access, and test-first refactors. Load before writing or reviewing code, and require it in every worker's brief. Read REPO.md beside it too.
---

# Coding standards

<!-- shared:go-coding-standards v1 2026-12-17 · source: mad-api/.claude/skills/coding-standards/SKILL.md · same file in every Go repo -->
**Read `REPO.md` in this folder as well.** It names this repo's packages and its own rules (in some repos, the handler shape to copy). Where the two differ, `REPO.md` wins.

Security: run the `security-review` skill on every PR before and after merging (AGENTS.md).

## Layering
- **`rest` owns HTTP.** Route params, query, body decoding, status and JSON live in the service's `rest` package. A handler parses, calls one domain method, and writes the result, or the error through the shared mapper.
- **Domain takes a `context.Context` and a request struct, and returns a result or a typed error.** It never imports the HTTP framework, never reads the framework's request context, and never picks a status.
- **Storage owns SQL.** Domain never holds a DB handle or builds SQL. Storage turns driver errors into its own sentinels (`ErrNotFound`, `ErrAlreadyExists`), and domain branches on those.

## Where shared code goes
- **Name a package for what it does.** Never a `utils` grab-bag. Existing `utils` and `helpers` packages stay until their contents move; put a new helper in a named package rather than adding to them.
- **A service never imports another service's `cmd/` tree, and `pkg/` never imports `cmd/`.**

## API rules
- **Routes are RESTful:** plural nouns, ids in the path, and a verb only for an action (`…/processing/cancel`).
- **One error body:** `{"error": "<one plain sentence>", "code": "<stable_code>"}`. The shared mapper writes it from a typed error.
  - The UI branches on `code`, never on the text.
  - Never send `err.Error()`, SQL, a prompt or a cell value.
  - An unexpected error is a 500 with a generic sentence. The detail goes to the log.
- **Write routes use a strict decoder.** It caps the size, rejects unknown fields and accepts exactly one JSON value.
- **Validate every request field at the edge.** Refuse with a code rather than guess.
- **Expensive routes declare a budget.** A route that scans a client database, exports, uploads or calls a model gets a per-user and per-tenant budget.
- **A contract change gets a handover.** A changed route, request or response gets a `docs/ui/*-handover.md` (the `ui-handover-docs` skill).

## Structure, dependency injection and naming
- **Shared behaviour gets three pieces:** an exported interface (`Service`), an unexported struct (`service`), and a constructor (`NewService(...) Service`).
- **Construct in `main`** (or the service's wiring) and inject through `Input` or `Params` structs. No package-level functions or globals for domain behaviour: callers call methods on what they were given.
- **Depend on the smallest interface you need.**
- **Naming:** exported names are PascalCase, unexported names camelCase. A symbol used only inside its package is unexported.
- **More than three parameters means a request struct.** It prevents swapped arguments.
- **A function does one thing.**
- **Handle every error** unless the use case says to ignore it. Where you ignore one, say why in a comment.
- **Search before adding.** Reuse an existing implementation, and remove duplication in code you touch.
- **Mocks come from mockery**, never written by hand.

## Data processing
- **Keep memory low**, and assume many users trigger the same processing at once.
- **Validate and sanitize data from outside the system before it is stored, reaches SQL or reaches a model.** That means files and user input.

## Database structs
- Index the access paths you add, and set foreign keys.

## Database reads and writes
- **Never run one statement per row, group or key against a large table.** Read or write a whole pass set-based: keys in a TEMP table plus one join, `INSERT … SELECT`, COPY, or bounded batches.
- **Know the access path.** A filter with no usable index is a full scan, so check `EXPLAIN` on production-shaped data. Put the partition key in every statement on a partitioned table.
- **Bulk writes:** one multi-row insert or COPY per pass, in a deterministic order. Run schema or system-column checks once per pass, not per insert.
- **Every long statement runs under the run's context and a time budget.** Loops check for a stop or drain between batches, so a stop, a cancel or a deploy lands within one batch.
- **Bound memory:** stream or page results, and budget bytes per batch.
- **Measure at production scale before shipping.** Log one end line per pass with statements, rows and duration. Prove a faster path gives identical rows with an off/on oracle.

## Refactors are test-first
- **A move that changes code, not just import paths, comes in two PRs.**
  - First, tests that pin today's behaviour on the unchanged code: route contracts, decision matrices, run behaviour. Each case is proven to bite.
  - Then the move, which keeps those tests unchanged. A test that has to change is a behaviour change, and the PR calls it out.
- **A pure path move** relies on the build, the existing tests, compiling every build-tagged integration package that imports the moved code, and the guards.

## Finishing a change
- **Update or add a test for every change**, covering all scenarios. For an update endpoint, send broken requests as well. For a processing change, such as a new processing rule, check that every rule gives the expected result.
- **Every new test case is proven to bite:** revert the fix, and the case fails.
<!-- shared:end -->
