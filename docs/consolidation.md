# Consolidation and distillation

Consolidation turns the memories a repository accumulates into a smaller,
reviewed set: duplicate notes are merged, contradicted claims are retracted, and
an optional local model can synthesize a higher-order note from several
memories. Session distillation promotes the decisions and lessons of an imported
session into durable notes.

Both run through one local review queue. Nothing is changed until you apply a
proposal, and every applied proposal keeps an undo record.

- [Commands](#commands)
- [The review queue](#the-review-queue)
- [Deterministic scan rules](#deterministic-scan-rules)
- [Synthesis with a local model](#synthesis-with-a-local-model)
- [Session distillation](#session-distillation)
- [Provenance](#provenance)
- [Undo](#undo)
- [Limits](#limits)
- [Privacy](#privacy)

## Commands

```sh
trace-brain consolidate scan                  # queue merge and supersede proposals
trace-brain consolidate synthesize --query "tests" --model MODEL
trace-brain consolidate distill               # queue session lessons
trace-brain consolidate review                # pending proposals
trace-brain consolidate show con-...          # inputs, evidence links, output
trace-brain consolidate apply con-...
trace-brain consolidate reject con-...
trace-brain consolidate undo con-...
```

| Command | Meaning |
| --- | --- |
| `consolidate scan [--json]` | Run the deterministic merge and supersede rules and queue new proposals |
| `consolidate synthesize --query WORDS --model MODEL [--endpoint ORIGIN] [--scope S] [--limit N] [--json]` | Ask an explicitly selected local Ollama model for one higher-order note over the matching memories |
| `consolidate distill [--session ID] [--limit N] [--json]` | Run the deterministic session rules and queue lessons |
| `consolidate review [--state pending\|applied\|rejected\|undone\|all] [--kind merge\|supersede\|synthesis\|distill] [--limit N] [--json]` | List proposals, newest first |
| `consolidate show ID [--undo]` | Print one proposal with its payload and evidence links as JSON; `--undo` adds the stored undo record |
| `consolidate apply ID` | Carry out a pending proposal and record its undo |
| `consolidate reject ID` | Dismiss a pending proposal |
| `consolidate undo ID` | Reverse an applied proposal |

`scan`, `distill`, `apply`, `reject` and `undo` need a writable database and
migrate it when it is old. `review` and `show` only read. On a database from
before schema 9, `review` lists nothing and `show` reports that the queue is
unavailable.

## The review queue

A proposal has an ID (`con-...`), a kind, a state, a one-line summary and a
bounded JSON payload. States:

| State | Meaning |
| --- | --- |
| `pending` | Waiting for `apply` or `reject` |
| `applied` | Carried out; `undo` is available |
| `rejected` | Dismissed permanently |
| `undone` | Reversed; it cannot be applied or undone again |

Each proposal also has a deterministic key over its inputs. A scan never queues
the same key twice, including after a rejection or an undo, so rejected ideas
do not come back on every run.

[`forget`](cli.md) also removes the memory's text from the queue. It deletes every
proposal, decided ones included, that refers to the memory or to one of its
claims, together with their undo records and with the duplicates that were merged
into the memory. A note that an applied proposal created from the memory is a
memory of its own and stays until it is forgotten itself. An applied supersession
keeps its undo when only the newer claim is gone, but no longer shows the claims.

## Deterministic scan rules

`consolidate scan` reads local rows only and never calls a model.

**Merge.** User-owned notes (`source` `manual` or `mcp`) are grouped by exact
scope and normalized text, the same notion of near-duplicate that search
collapses at read time (letter case, whitespace runs and redaction-marker
digests are ignored; punctuation is kept). Within a group the oldest note is
canonical and each later one becomes a proposal:

- If the texts are byte-identical, the duplicate's claims are moved to the
  canonical note, so their evidence hash stays valid.
- If the texts differ, the duplicate is only proposed when it has no claims;
  moving a claim to different evidence text would make it stale.
- Memories with import links, documents and Trace-derived memories are never
  merged: they belong to their source, and a refresh would recreate them.

**Supersede.** Open claims in the same scope, subject and predicate are compared.
A proposal retracts an older claim when a later one contradicts it (a different
value of an exclusive pair, or the negated predicate for the same value) and the
older claim is still effectively open. Claims that read-time invalidation already
closes are left alone, as are claims with an explicit end. The review matters
most for manual claims, which are never closed automatically, and for claims
that start at the identical instant. Applying a supersede proposal retracts the
older claim at the current time; earlier `--known-at` queries still see it.

## Synthesis with a local model

```sh
trace-brain consolidate synthesize --query "test runner" --model qwen3:4b
```

Synthesis is opt-in and only talks to a local Ollama service. It follows the
same policy as `embed` and `facts extract --model`: an exact installed model, a
loopback origin without redirects, the model digest pinned before and checked
after the request (a change aborts), a bounded prompt and response, temperature
0 and a JSON schema, a five-minute deadline and no SQLite transaction while the
model runs. trace-brain never downloads a model.

The evidence is the deterministic keyword-search order of `--query` (2-8
memories, documents excluded). The model must return a note of at most 4 KiB and
the IDs of the evidence it used; IDs outside the selected set, an empty note or
an empty citation list are rejected. The proposal stores the note, the evidence
IDs, the model and its digest. Applying it saves the note as a manual memory
that you can edit; undoing it deletes that memory.

## Session distillation

```sh
trace-brain setup                 # import the Trace history first
trace-brain consolidate distill   # or --session SES-... for one session
```

The deterministic rules read imported turn memories of each session in source
order, up to 500 turns per session and 100 sessions per run. Each turn is parsed
with the same offline extractor as `setup` (`rules-v1`), keeping decisions,
constraints, preferences and dependency claims. Code-reference claims are left
to the facts extractor.

Claims are then resolved across the whole session, not turn by turn: an
exclusive subject/predicate keeps its final value, a negation pair
(`uses`/`stopped_using`, `depends_on`/`dropped_dependency`) keeps the final
statement, and repeated statements coalesce into one lesson that keeps every
source turn. A session that says "we use SQLite" and later "we no longer use
SQLite" therefore proposes only the final decision; a noisy session of
questions, hedges and chatter proposes nothing.

Distillation is deterministic and never calls a model. The lessons already
visible as claims from the same turns are still extracted as facts by
`setup`/`refresh`; distillation promotes the surviving statements into durable
notes.

## Provenance

| Proposal | Provenance kept |
| --- | --- |
| merge | Canonical and duplicate memory IDs; the duplicate's row and revisions in the undo record |
| supersede | Older and newer claim IDs; the older claim's evidence memory |
| synthesis | Evidence memory IDs, model name and digest |
| distill | Session ID, every source turn ID and memory ID, the exact quote and the source time |

A distilled note stores its session and turn ID in the memory row, so `get`
prints them, and the proposal keeps every turn that restated the lesson.
`show` prints the evidence links for any proposal.

## Undo

`consolidate undo ID` reverses an applied proposal inside one write transaction:

- A merge restores the duplicate note with its revisions and moves its claims
  back. Learned-vector caches are not restored; they are rebuildable with
  `embed`.
- A supersede clears the retraction it recorded, but only if the claim still
  has exactly that retraction time. A claim changed or removed since then is
  reported instead of being overwritten.
- A synthesis or distillation deletes the note it created.

An undo is refused when the state no longer matches, so it can never silently
overwrite later work.

## Limits

| Limit | Value |
| --- | --- |
| Proposals per scan | 100 |
| Notes read per scan | 10,000, 8 MiB of text |
| Claims read per scan | 10,000 |
| Sessions per distillation | 100 |
| Turns per distilled session | 500 |
| Lessons per session | 8 |
| Listing | 1-100 proposals, default 20 |
| Summary / payload | 2 KiB / 8 KiB |
| Undo record | 4 MiB |
| Synthesis evidence | 2-8 memories, 4 KiB per block, 24 KiB prompt |
| Synthesized note | 4 KiB |

## Privacy

The queue lives in the same local SQLite database as the memories and keeps no
network destination. Summaries, payloads and notes are redacted before they are
stored and again when they are printed. The only network path is the explicit
local Ollama synthesis you configure; scanning, distillation, review, apply,
reject and undo are offline.
