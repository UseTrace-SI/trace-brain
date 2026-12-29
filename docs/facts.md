# Facts

A fact is a claim about the project, linked to the memory that supports it and
valid for a period of time:

```text
tests uses vitest  [2025-11-24T16:00:01Z → open]  extracted/rules
    evidence import-dcbb2be1... (turn t1): "We use Vitest for tests."
    id fact-7631064405e1826836ea857c365552df
```

Facts are claims with evidence. trace-brain never treats them as certified truth:
assertion, query and evidence results are marked `"source_verified": false`.

- [The model](#the-model)
- [Listing facts](#listing-facts)
- [Manual assertions](#manual-assertions)
- [Two time axes](#two-time-axes)
- [Evidence](#evidence)
- [Automatic extraction](#automatic-extraction)
- [Invalidation](#invalidation)
- [Retracting contradictory claims](#retracting-contradictory-claims)
- [Learned extraction](#learned-extraction)
- [Relationships](#relationships)
- [Review as of a date](#review-as-of-a-date)
- [Checking facts against the code](#checking-facts-against-the-code)
- [Facts in context and MCP](#facts-in-context-and-mcp)
- [Limits](#limits)

## The model

| Field | Meaning |
| --- | --- |
| `scope` | Exact scope, `project` by default (up to 1,024 bytes) |
| `subject` | What the claim is about (up to 256 bytes) |
| `predicate` | A lowercase identifier of up to 64 characters, for example `uses` or `depends_on` |
| `object` | The value (up to 1,024 bytes) |
| `valid_from`, `valid_to` | When the claim applies; `valid_to` is exclusive and open when absent |
| `recorded_at`, `retracted_at` | When trace-brain learned the claim and when it was withdrawn |
| `evidence_id` | The memory that supports the claim |
| `origin` | `manual` or `extracted` |
| `exclusive` | Whether the subject and predicate can hold only one value at a time |

Subject, object and quotes are redacted like all other stored text.

## Listing facts

```sh
trace-brain facts                              # claims valid and known now
trace-brain facts --subject tests --json
trace-brain facts --history --subject tests    # every claim about a subject
trace-brain facts --at 2026-01-01T00:00:00Z --known-at 2026-06-01T00:00:00Z
```

`--scope`, `--subject` and `--predicate` are exact filters. `--limit` accepts 1-100
(default 20). `--include-stale` also lists claims whose evidence no longer supports
them. `--history --subject S` lists every claim about `S`, including values that
were later superseded.

## Manual assertions

```sh
trace-brain remember "Payments use Stripe for card processing"
trace-brain facts assert payments uses stripe \
  --evidence mem-f279f22387a8a2d7b1c8da256d69795a --exclusive --from 2026-01-01T00:00:00Z
```

`facts assert SUBJECT PREDICATE OBJECT --evidence MEMORY_ID` records a claim and an
immutable copy of the current redacted evidence memory.

- `--from` sets the start of validity (default now); `--until` sets an exclusive
  end.
- `--exclusive` rejects overlapping different values for the same scoped subject
  and predicate. A new non-exclusive value that would violate an existing exclusive
  claim is rejected too.
- A conflict with another manual claim is never resolved silently: review the
  previous claim and retract it explicitly. The one exception is an older
  automatically extracted claim, which a newer manual assertion closes and lists
  under `supersedes`.

`facts retract ID` withdraws a claim but keeps it visible to queries at an earlier
recorded time. `facts forget ID` deletes the claim and its captured evidence and
keeps the source memory.

## Two time axes

`facts query --at RFC3339 --known-at RFC3339` separates the time a claim applies
(`--at`, valid time) from the time it was recorded or retracted (`--known-at`,
recorded time). Both default to now. This lets you ask "what did we believe on
1 March about the state on 1 January".

```sh
trace-brain facts query --subject payments
trace-brain facts query --predicate uses --at 2026-01-15T00:00:00Z --known-at 2026-03-01T00:00:00Z
```

`facts query` prints JSON with `at`, `known_at`, `evidence_check` and a `result`
object that holds `facts`, `stale_omitted` and `truncated`. `--limit` accepts 1-100
(default 20), and `--subject`, `--predicate` and `--object` are exact filters.

## Evidence

Each claim points to an evidence memory. There are two ways to check it.

**Current mode (default).** A manual claim stores the hash of its evidence memory.
When that memory changes, the claim is marked `evidence_stale` and is left out of
results unless `--include-stale` is given.

**Captured mode.** `facts query --evidence-mode captured`, and the same flag on
`facts graph`, instead require the copy captured at assertion time to match the
assertion hash. The current staleness flag remains visible.

`facts evidence ID [--known-at RFC3339]` reads the original redacted copy, also
after the source memory was edited or the claim retracted, within the exact
`--scope`. Neither mode certifies the claim or its source as true. Assertions made
by versions that did not capture evidence are never backfilled from today's
content; captured mode reports them as unavailable. What is retained is the
evidence of the assertion, not an arbitrary historical file or external document
revision.

Capture budget:

- Each capture holds at most 64 KiB.
- Content bytes plus a 1 KiB reservation per capture share a 32 MiB budget in the
  database. This is an application budget, not the size of the SQLite file.
  Acceptance and reservation are atomic.
- At capacity, remove an unused claim with `facts forget ID`. Retraction keeps the
  evidence and its reservation.
- Forgetting a source memory, or a refresh removing a derived memory, deletes its
  facts and captures and releases their reservations.
- Assertions and captures are stored in the local memory database only.

## Automatic extraction

The second rules version leaves requests such as “Use SAML instead of
OIDC for login” out of current facts. The previous rules could record
SAML as the active choice. After an upgrade, existing notes become
eligible for another extraction pass. Running `facts extract`, or the
normal pass in `setup` or `refresh`, reconciles only rule-derived facts.
It can retract an obsolete automatic claim. Its historical row, the
original note and manually asserted facts remain. Running
`consolidate preview` alone leaves the database unchanged.

After `setup` and `refresh` commit their import, a deterministic, offline,
rule-based extractor (`rules-v2`) reads:

- Trace turn memories: the prompt, plus reasoning paragraphs that start with
  `Assistant response:` or `Agent output:`. Unlabelled reasoning and `Thinking:`
  paragraphs are skipped, which also drops the later paragraphs of a multi-paragraph
  response.
- Manual, MCP and agent-extract memories.

Documents and session headers are not extracted, and extraction never writes a
memory, so notes are unchanged.

The rules recognize only explicit statements:

| Kind | Examples of recognized statements | Predicates |
| --- | --- | --- |
| Decisions | "we use X for Y", "use X for Y", "X is our Y", "switched/migrated from A to B [for Y]", "we replaced A with B", "we no longer use X" | `uses`, `stopped_using`, `replaces` |
| Constraints and preferences | "always ...", "never ...", "do not ...", "prefer X over Y" | `policy`, `prefers` |
| Dependencies | Package-manager commands (`npm install`, `go get`, `pip install`, `cargo add` and others, and their remove forms), "added/removed the dependency on X", "A depends on B" | `depends_on`, `dropped_dependency` |
| Structure and references | "Sym is defined in path", "moved Sym to path", and file paths or backticked symbols mentioned in a turn | `defined_in`, `referenced_in` |

What is skipped: questions, hedged or conditional sentences ("maybe", "if", "when",
"could", "should we", "for example"), negated statements and narrative past-tense
policies. Tool and role names are lowercased; paths and symbols keep their case.

Details:

- A memory yields at most 16 claims, of which at most 8 are references.
- Within one memory only the last statement counts for an exclusive subject and
  predicate, and for a negation pair about the same value ("npm install x ... npm
  uninstall x" keeps only the removal).
- Every claim links to its evidence memory, its source session and turn, and the
  exact redacted sentence it came from: a quote of at most 512 bytes that must occur
  verbatim in the redacted memory.
- A claim is valid from the turn's recorded start, or from the latest revision of a
  manual note.
- Claims from Trace history use the scope `project`. Manual and MCP notes keep
  their memory scope.

Run the extractor yourself with `trace-brain facts extract [--limit N] [--json]`.

## Invalidation

`uses` with a role subject, `policy`, `prefers` between two values and `defined_in`
are exclusive. `uses`/`stopped_using` and `depends_on`/`dropped_dependency` are
negation pairs.

An extracted claim's validity ends where the earliest later contradicting claim
begins: a different value of an exclusive subject and predicate, or the negated
predicate for the same value. Only claims recorded and not retracted at
`--known-at` count.

This closure is derived when facts are read:

- nothing is deleted or rewritten;
- a query at an earlier `--known-at` still sees the earlier interval;
- the result does not depend on import order;
- retracting or forgetting the newer claim reopens the older one, up to the next
  contradiction.

Results report the effective `valid_to` and `superseded_by` (the newer claim, its
evidence memory, its start and when it was recorded).

Further rules:

- Manual claims are never closed automatically. An extracted claim that would close
  an active manual claim, or that contradicts another claim at the identical
  instant, is skipped and counted in `conflicts_skipped`.
- A value restated by more memories while three active claims already hold it is
  not recorded again (`claims_already_held`).
- Extraction state is kept per memory, for the rules and for each learned model,
  with their version. A trigger marks a memory pending when its content or scope
  changes, so running the extractor again adds no duplicates. If an import
  corrects a turn's start time, its claims also become pending. On the next
  extraction, active claims receive the corrected validity time through
  retraction and reassertion under the same conflict and capacity rules. Earlier
  `--known-at` queries retain the previous time. Previously withdrawn claims
  stay withdrawn.
- Claims are recorded at the time their write transaction begins.
- On re-extraction, identical claims are kept and unsupported ones are retracted
  (they stay visible at an earlier `--known-at`). A claim that was once retracted,
  by the extractor or with `facts retract`, is not restored.
- Forgetting a memory, or a refresh removing a derived memory whose source turn was
  deleted, deletes its claims.
- Extracted claims cite a quote rather than a captured copy. In current mode an
  extracted claim is stale once its memory no longer contains its quote;
  `--evidence-mode captured` omits extracted claims, and `facts evidence` has
  nothing for them.

Work budget:

- Each `setup` or `refresh` processes at most 500 pending memories, in batches of
  32 write transactions. It starts no new batch after 15 seconds of extraction or
  40 seconds after the command began (Trace stops a refresh after one minute). The
  remainder is reported as `pending` in the `facts` object of the refresh JSON.
- `facts extract --limit N` (1-10,000, default 1,000; no new batch after 45
  seconds) processes the remainder explicitly.
- Extraction stops adding claims at 8,000 claims in total, of the 10,000 the
  database accepts, and reports `budget_exhausted`. The rest stays available for
  manual assertions.
- An extraction error is reported as `facts.error` and never fails the import.

## Retracting contradictory claims

Read-time invalidation never rewrites a claim, and manual claims are never
closed automatically. `trace-brain consolidate scan` queues a supersede proposal
when a still-open claim is contradicted by a later one. `consolidate review`
lists it, `consolidate apply` retracts the older claim at the current time, and
`consolidate undo` reopens it. Earlier `--known-at` queries still see the claim
after a retraction. See [consolidation.md](consolidation.md#deterministic-scan-rules).

## Learned extraction

```sh
trace-brain facts extract --model EXACT_INSTALLED_MODEL --limit 20
```

`--model` adds opt-in extraction with a local Ollama model, under the same policy
as `embed` (see [search.md](search.md#learned-embeddings)): an exact installed
model, a loopback origin without redirects, the model digest pinned before and
checked again after every request (a change aborts), bounded responses, a
five-minute deadline and no SQLite transaction while the model runs. `setup`,
`refresh`, `context` and MCP never invoke it.

- `--limit` accepts 1-100 memories (default 20); `--endpoint` defaults to
  `http://127.0.0.1:11434`.
- If the memory changes while the model runs, including a change in scope or
  source time, the answer is discarded. Run extraction again to process it.
- Each memory of up to 16 KiB of redacted text is sent once, with a JSON schema, at
  temperature 0. Larger memories are skipped and counted rather than truncated.
- A learned claim must use the same predicates as the rules, quote a sentence that
  occurs verbatim in the memory and name its value inside that quote. Other output
  is rejected.
- Learned claims record their model and digest and take part in the same
  invalidation.
- Each model's claims are reconciled only against that model's earlier claims (a
  new digest of the same model checks them again), so running another model never
  retracts them.
- An oversized memory, or invalid or token-limited output, is recorded as skipped
  only if the memory is unchanged. That model's claims whose quote has left the
  memory are then retracted.

Only offline protocol tests cover this path. Quality and latency with real models
have not been measured by the project.

## Relationships

```sh
trace-brain facts graph vitest --direction both --depth 2
```

`facts graph ENTITY` traverses claims that connect subjects and objects within the
scope, handles cycles and returns at most 100 assertions. `--depth` accepts 1-8
(default 3) and `--direction` is `out` (default) or `both`. `--at`, `--known-at`,
`--evidence-mode` and `--include-stale` work as in `facts query`. Reads have a
two-second deadline, candidate and content budgets, and report truncation.
Comparative benchmarks of graph and extraction quality have not been done yet.

## Review as of a date

```sh
trace-brain facts review --query "payments stripe" --as-of 2026-12-31T00:00:00Z
```

`facts review` returns up to eight matching explicitly asserted project claims that
were both valid and recorded at the cutoff.

- With `--valid-at`, the claim must apply on that date. The `--as-of` cutoff still
  decides whether the assertion, its evidence or a retraction had been recorded.
  The JSON echoes the requested `valid_at` in Unix milliseconds.
- The command checks the captured evidence hash and returns claim fields and IDs.
  The original evidence is available through `facts evidence ID`.
- Search is case-insensitive across subject, predicate and object, including
  Unicode text. Results favor more whole query words, then more partial word
  matches, then more recent assertions.
- Claims backed by project notes from `remember` are eligible. `--trace-db FILE`
  adds claims backed by turns imported from that exact history database.
- `truncated` reports a reached scan or result limit.

This read-only command is what `trace review --decision-query` uses to pass selected
claims to a reviewer.

## Checking facts against the code

```sh
trace-brain facts check-stale
trace-brain facts check-stale --graph-db .trace/graph/graph.db --json
```

`facts check-stale` compares claims about code with the index that
[trace-graph](https://github.com/UseTrace-SI/trace-graph) built from the current
checkout. See [privacy.md](privacy.md#stale-fact-verification) for the exact rules.

```text
checked=8 verified=6 stale_missing=2 poisoned=0
  [stale_missing] ParseConfig defined_in internal/old/config.go (fact=fact-eb5b3d6d5c5232aeba82befa4ae86bfc)
```

## Facts in context and MCP

- `trace-brain context --query WORDS --facts N` (0-20, default off) adds up to N
  current, non-stale `project` claims whose subject, object or quote contains a
  query word. Quotes are capped at 256 bytes, and the evidence memory's
  `evidence_source` and `facts_truncated` are reported. Like the memory list, a
  Trace source limits them to claims backed by manual or MCP notes or by memories
  imported from that source. Without the flag the context output is unchanged, and
  the flag cannot be combined with `--learned-model`.
- The read-only MCP tools `brain_facts`, `brain_fact_history` and
  `brain_fact_evidence` expose claims, timelines and captured evidence. They take
  times as Unix milliseconds. See [mcp.md](mcp.md#facts).

## Limits

| Limit | Value |
| --- | --- |
| Claims per database | 10,000; automatic extraction stops at 8,000 |
| Claims per memory | 16, of which 8 references |
| Quote | 512 bytes |
| Captured evidence | 64 KiB each; 32 MiB budget in total |
| `facts`, `facts query` | 1-100 claims, default 20 |
| `facts graph` | 100 assertions, depth 1-8 |
| `facts review` | 8 claims |
| `facts check-stale` | 1-100 claims, default 100 |
| `brain_facts`, `brain_fact_history` | 1-50 claims, default 20 |
| `brain_fact_evidence` | 16 KiB of content |
| Fact reads | 2-second deadline (`facts check-stale`: 5 seconds) |
