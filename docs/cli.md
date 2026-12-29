# Command reference

Every command below was checked against `trace-brain <command> --help`. Run that
for the authoritative flag list of the binary you have installed.

- [Conventions](#conventions)
- [Health and information](#health-and-information)
- [Import from Trace](#import-from-trace)
- [Notes](#notes)
- [Search and context](#search-and-context)
- [Learned embeddings](#learned-embeddings)
- [Documents](#documents)
- [Facts](#facts)
- [Consolidation](#consolidation)
- [Workspaces](#workspaces)
- [Export and visualization](#export-and-visualization)
- [Webhooks](#webhooks)
- [MCP server](#mcp-server)
- [Shell completion](#shell-completion)

## Conventions

```text
trace-brain [--db PATH] <command> [flags]
```

- `--db PATH` selects the memory database and works with every command. Without
  `--db`, `TRACE_BRAIN_DB` sets the path. Otherwise, inside a Git repository
  trace-brain resolves to the nearest directory up to the repository root holding
  `.trace-brain/memory.db`, `.trace/brain/memory.db` or `.trace/trace.db`, else the
  repository root; outside a Git repository it uses the current directory. At that
  root, `.trace-brain/memory.db` is used when it exists, else
  `.trace/brain/memory.db` when Trace manages the repository, else
  `.trace-brain/memory.db`. See [storage.md](storage.md).
- A failed command exits with status 1 and prints the error and the command usage
  on standard error. Successful commands exit with status 0.
- Commands that only read (`status`, `overview`, `dash`, `recall`, `query`, `brief`,
  `viz`, `get`, `history`, `verify`, `export`, `semantic`, `documents list`,
  `context`, `workspace query`, `workspace inspect`, the fact reads,
  `consolidate review` and `consolidate show`) never create a database. Without
  one, most of them fail with `memory index is missing; run
  refresh or remember first`; `context` and `facts review` report the status
  `missing_index`, `workspace query` marks the source `unavailable`, and
  `webhook list` prints `[]`.
- Times are RFC3339 on the command line (`2026-01-01T00:00:00Z`) and Unix
  milliseconds in JSON output.
- All stored and printed text is redacted. See [privacy.md](privacy.md).
- `trace-brain --version` and `trace-brain version` print `trace-brain <version>`
  (`version --json` prints build metadata as JSON).

## Health and information

| Command | Output |
| --- | --- |
| `version [--json]` | `trace-brain <version>` (or JSON build metadata with `--json`). `--version` prints the same text line. The bundle build sets the version; other builds print the Go module version or `dev`. |
| `doctor` | Opens the database, creating it or applying pending schema migrations, and prints `trace-brain doctor: ok`, the resolved database path, any legacy DB webhooks or stray subdirectory databases, Git exclusion status and the redaction key in use. |
| `status` | `memories: N` |
| `overview` | A two-line summary with the memory count. |
| `dash` | The memory count and the 10 most recent memories. |
| `capabilities` | JSON describing retrieval modes, document formats, fact handling and network policy. It does not probe any service. |

`doctor` reports the redaction key as either `redaction markers: shared key <path>`
or a message saying that a per-process key is in use because the shared key file is
unavailable.

## Import from Trace

### `setup [trace.db]`

Imports sessions and turns from a Trace history database (default
`.trace/trace.db`), then runs the offline fact extractor. The source is opened
read-only. Repeating the command updates the same memories and adds nothing new.

```text
imported 1 sessions
imported 3 turns
facts: 8 added, 0 retracted, 0 conflicts skipped from 3 memories (0 pending)
```

### `refresh [--trace-db PATH]`

The same import and extraction as `setup`, reported as protocol-1 JSON. This is the
command the Trace daemon runs.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--trace-db` | `.trace/trace.db` | Trace history database, opened read-only |

```json
{"facts":{"extractor":"rules","version":"rules-v2","memories":0,"claims_added":0,"claims_retracted":0,"claims_unchanged":0,"conflicts_skipped":0,"retracted_not_restored":0,"claims_rejected":0,"claims_already_held":0,"memories_changed_during_extraction":0,"memories_skipped":0,"pending":0,"budget_exhausted":false},"protocol":1,"status":"ready"}
```

### `extract [--agent CMD] [--trace-db PATH]`

Stores one memory per session, built from that session's recent turns and file
changes. With `--agent`, the command you give is run through `sh -c`, receives the
evidence on standard input and must print the memory text on standard output;
without it, the structured evidence itself is stored. Unchanged sessions are
skipped. A session that changes during the agent command can be deferred until
the next run. The command prints the deferred count when positive, then
`extracted N memories`. See [ingest.md](ingest.md#session-extraction).

| Flag | Default | Meaning |
| --- | --- | --- |
| `--agent` | none | Agent command; reads the prompt on stdin and writes the memory on stdout |
| `--trace-db` | `.trace/trace.db` | Trace history database |

### `watch` and `stop`

`watch` repeats `extract` on an interval. `stop` asks the running watcher of the
selected database to exit and prints `watcher stopping`.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--agent` | none | Agent command, as for `extract` |
| `--interval` | `60` | Seconds between runs |
| `--daemon` | off | Run in the background; prints `watcher started (pid N)` |
| `--trace-db` | `.trace/trace.db` | Trace history database |

Only one watcher can run per database; a second one fails with
`watcher already running`.

### `patterns [--trace-db PATH] [--min N] [--json]`

Finds recurring prompts and tool sequences in the Trace history.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--trace-db` | `.trace/trace.db` | Trace history database |
| `--min` | `2` | Minimum number of occurrences to report |
| `--json` | off | Print machine-readable JSON |

```text
patterns: 2
[prompt] 2 fix the flaky integration tests
[tool_sequence] 2 Read -> Edit
```

## Notes

| Command | Meaning |
| --- | --- |
| `remember <content> [--scope S] [--global]` | Save a manual memory and print `remembered <id>`. Content is redacted and limited to 64 KiB. The scope defaults to `project`; `--global` stores the memory with the scope `global`. |
| `get [--metadata-only] <id>` | Print one memory as JSON with `id`, `scope`, `content`, `source`, `session_id`, `turn_id` and `created_at`. Use `--metadata-only` to read the identifiers without fetching the memory body. The `content` field is then empty. |
| `update <id> <content> [--scope S]` | Replace the content of a manual or MCP memory and keep the previous text as a revision. An empty `--scope` keeps the current scope. |
| `history <id>` | Print up to 50 revisions as JSON, newest first, each capped at 2,048 characters. |
| `forget <id>` | Delete a memory with its revisions, vectors, facts, import links and the [consolidation proposals](consolidation.md#the-review-queue) that refer to it. The source history is not modified. |
| `verify <id>` | Check whether the Trace sessions or turns a memory came from still exist. |

Examples:

```sh
trace-brain remember "We decided to keep migrations in Go code"
trace-brain remember --scope internal/store "Open applies numbered schema migrations"
trace-brain remember --global "Shared across repositories"
trace-brain update mem-2141118f4eb0844650b679b944752ece "Migrations stay in Go code, one file per version"
trace-brain history mem-2141118f4eb0844650b679b944752ece
```

Memories imported from Trace history or from documents belong to their source.
`update` refuses them with `derived memory is source-owned; save a manual memory
instead`. A forgotten derived memory can be imported again by a later refresh.

`verify` prints a `status` of `unlinked` (a note without source links),
`references_present` or `unverified_references`, and one entry per source
reference with the status `present`, `missing`, `source_unavailable`,
`unsupported_source` or `invalid_reference`. It checks that the source exists; it
does not certify the memory's conclusions (`content_verified` is always `false`).

## Search and context

### `recall <query>` and `query <query>`

Keyword search; `query` is an alias of `recall`. Prints up to 20 results as
`[id] scope: content`, with content capped at 2,048 characters. Ranking is
described in [search.md](search.md).

```sh
trace-brain recall flaky tests
trace-brain recall "database migration"
trace-brain recall retry --recency-weight 0.4 --recency-half-life 7d
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--recency-weight` | `0.15` | Weight of the recency term; `0` keeps the default and negative values are rejected |
| `--recency-half-life` | `30` | Recency half-life: a number of days (`30`, `30d`) or a Go duration (`720h`) |

`--recency`, `--recency-factor` and `--recency-boost` are aliases of
`--recency-weight`; `--recency-days` and `--half-life-days` are aliases of
`--recency-half-life`. `brief` and `context` accept the same flags.

### `brief <task>`

Prints `Brief for: <searched words>` and a list of up to 10 memories relevant to
the task description.

```sh
trace-brain brief "fix the flaky integration tests"
```

### `context`

Reads bounded memory context as protocol-1 JSON. This is the command the Trace CLI
calls. It never creates a database and never runs extraction.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--query` | empty | Task words to recall; an empty query lists recent memories |
| `--limit` | `20` | Maximum memories (1-50) |
| `--trace-db` | current project, when present | Limit imported memories to this Trace source |
| `--facts` | `0` | Also include up to N current project claims matching the query (0-20) |
| `--semantic` | off | Rank by offline hashed-word similarity instead of keyword search |
| `--learned-model` | none | Query this installed local Ollama model instead of offline retrieval |
| `--learned-endpoint` | `http://127.0.0.1:11434` | Loopback Ollama origin |
| `--learned-hybrid` | off | Combine keyword and vector ranks |
| `--learned-min-score` | `-1` | Minimum cosine score (-1 to 1) |
| `--learned-scope` | none | Exact memory scope for learned context |
| `--learned-include-documents` | off | Include ingested local documents in learned context |

The recency flags of `recall` apply too. `--facts` cannot be combined with
`--learned-model`, `--semantic` cannot be combined with `--learned-model`, and the
other `--learned-*` flags require `--learned-model`.

```json
{"protocol":1,"status":"ready","memories":[{"id":"mem-f279f22387a8a2d7b1c8da256d69795a","scope":"project","content":"Payments use Stripe for card processing","source":"manual","created_at":1796536935837}]}
```

`status` is `ready`, `missing_index` (no database), `needs_refresh` (a Trace source
is selected but the database has no import table yet; run `refresh`) or, with
`--learned-model`, `needs_embeddings`. Imported memories also carry `session_id`
and `turn_id`. Keyword results include `source_at` in Unix milliseconds when
Trace recorded a start time. `created_at` is the memory's creation time in Brain.

## Learned embeddings

Both commands talk to a local Ollama service and require the exact name of a model
that is already installed. See [search.md](search.md#learned-embeddings).

### `embed --model MODEL`

| Flag | Default | Meaning |
| --- | --- | --- |
| `--model` | required | Exact installed Ollama model name |
| `--endpoint` | `http://127.0.0.1:11434` | Local Ollama origin; remote endpoints and redirects are refused |
| `--limit` | `1000` | Maximum selected memories (1-1000) |
| `--offset` | `0` | Offset into memories ordered by ID |
| `--force` | off | Recompute vectors even when the content is unchanged |

The JSON result reports `model`, `model_digest`, `embedded`, `unchanged`,
`changed_during_inference`, `limited` and `next_offset`.

### `semantic <query> --model MODEL`

| Flag | Default | Meaning |
| --- | --- | --- |
| `--model` | required | Exact installed Ollama model name |
| `--endpoint` | `http://127.0.0.1:11434` | Local Ollama origin; remote endpoints and redirects are refused |
| `--limit` | `20` | Maximum returned memories (1-50) |
| `--min-score` | `-1` | Cosine similarity threshold (-1 to 1); the default ranks all valid vectors |
| `--scope` | none | Exact memory scope filter |
| `--hybrid` | off | Combine keyword and vector ranks, including matches without a current embedding |

## Documents

`docs` is an alias of `documents`. All subcommands print JSON. See
[ingest.md](ingest.md#local-documents).

| Command | Meaning |
| --- | --- |
| `documents sync --root DIR [--scope S] [--dry-run] [--prune]` | Import or refresh the supported files under `DIR` |
| `documents ingest [root] [--root DIR] [--scope S] [--dry-run] [--prune]` | The same, with the directory as an optional argument that defaults to `docs` |
| `documents list --root DIR` | List imported document fingerprints and import times |
| `documents forget-source --root DIR` | Delete every record derived from that source; source files are not touched |

| Flag | Default | Meaning |
| --- | --- | --- |
| `--root` | required for `sync`, `list` and `forget-source` | Local source directory |
| `--scope` | `documents` | Memory scope for the imported chunks |
| `--dry-run` | off | Scan the directory and extract text as a real sync does, list the files, and neither read nor write the memory database |
| `--prune` | off | Delete records of documents that are now missing or excluded |

```sh
trace-brain documents sync --root "$PWD/docs" --scope docs --dry-run
trace-brain documents sync --root "$PWD/docs" --scope docs
trace-brain documents list --root "$PWD/docs"
```

## Facts

See [facts.md](facts.md) for the model behind these commands. The parent flag
`--scope` (default `project`) applies to every `facts` subcommand.

### `facts`

Lists claims.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--scope` | `project` | Exact fact scope |
| `--subject` | none | Exact subject filter |
| `--predicate` | none | Exact predicate filter |
| `--at` | now | Claims valid at this time |
| `--known-at` | now | Claims recorded and not retracted at this time |
| `--history` | off | List every claim about `--subject`, including superseded values |
| `--include-stale` | off | Include claims whose evidence no longer contains their quote or hash |
| `--limit` | `20` | Maximum claims (1-100) |
| `--json` | off | Print machine-readable JSON |

```text
tests uses vitest  [2025-11-24T16:00:01Z → open]  extracted/rules
    evidence import-dcbb2be1... (turn t1): "We use Vitest for tests."
    id fact-7631064405e1826836ea857c365552df
```

The evidence ID is shortened in this example; the command prints it in full.

### Subcommands

| Command | Meaning |
| --- | --- |
| `facts assert SUBJECT PREDICATE OBJECT --evidence MEMORY_ID [--from TIME] [--until TIME] [--exclusive]` | Record a claim with a captured copy of its evidence memory |
| `facts query [--subject S] [--predicate P] [--object O] [--at TIME] [--known-at TIME] [--evidence-mode current\|captured] [--include-stale] [--limit N]` | Read claims as JSON (limit 1-100, default 20) |
| `facts graph ENTITY [--depth N] [--direction out\|both] [--at TIME] [--known-at TIME] [--evidence-mode current\|captured] [--include-stale] [--limit N]` | Traverse claim relationships (depth 1-8, default 3; limit 1-100, default 100) |
| `facts evidence ID [--known-at TIME]` | Read the redacted evidence captured for a claim |
| `facts retract ID` | Retract a claim; earlier recorded-time queries still see it |
| `facts forget ID` | Delete a claim and its captured evidence; the source memory is kept |
| `facts extract [--limit N] [--json]` | Run the offline rule extractor (limit 1-10000, default 1000) |
| `facts extract --model MODEL [--endpoint ORIGIN] [--limit N] [--json]` | Opt-in extraction with a local Ollama model (limit 1-100, default 20) |
| `facts review --query TEXT --as-of TIME [--valid-at TIME] [--trace-db FILE]` | Read up to eight matching project claims as of a cutoff, as JSON |
| `facts check-stale [--graph-db PATH] [--repo DIR] [--limit N] [--json]` | Compare code-related claims with the trace-graph index (limit 1-100, default 100) |

```sh
trace-brain facts assert payments uses stripe --evidence mem-f279f22387a8a2d7b1c8da256d69795a --exclusive
trace-brain facts query --subject payments
trace-brain facts graph vitest --direction both --depth 2
trace-brain facts review --query "payments stripe" --as-of 2026-12-31T00:00:00Z
trace-brain facts check-stale
```

`facts check-stale` prints a summary and the flagged claims:

```text
checked=8 verified=6 stale_missing=2 poisoned=0
  [stale_missing] ParseConfig defined_in internal/old/config.go (fact=fact-eb5b3d6d5c5232aeba82befa4ae86bfc)
```

## Consolidation

See [consolidation.md](consolidation.md) for the rules behind the queue. Every
subcommand accepts `--help`; `--db` is global.

| Command | Meaning |
| --- | --- |
| `consolidate scan [--json]` | Queue deterministic merge and supersede proposals |
| `consolidate synthesize --query WORDS --model MODEL [--endpoint ORIGIN] [--scope S] [--limit N] [--json]` | Queue a synthesized note from an explicit local Ollama model (evidence 2-8) |
| `consolidate distill [--session ID] [--limit N] [--json]` | Queue lessons from imported sessions with offline rules |
| `consolidate review [--state pending] [--kind KIND] [--limit N] [--json]` | List proposals; states are `pending`, `applied`, `rejected`, `undone` or `all` |
| `consolidate show ID [--undo]` | Print one proposal with its payload as JSON; `--undo` adds the stored undo record |
| `consolidate apply ID` | Apply a pending proposal and record its undo |
| `consolidate reject ID` | Dismiss a pending proposal |
| `consolidate undo ID` | Reverse an applied proposal |

```sh
trace-brain consolidate scan
trace-brain consolidate review --state pending
trace-brain consolidate show con-...
trace-brain consolidate apply con-...
trace-brain consolidate undo con-...
```

Text output of `scan` and `distill` is a one-line summary; `review` prints one
line per proposal. `--json` prints protocol-style JSON. `show`, `apply`, `reject`
and `undo` print JSON.

## Workspaces

See [workspaces.md](workspaces.md).

| Command | Meaning |
| --- | --- |
| `workspace query <words> --databases PATH[,PATH] [--limit N] [--scope S]` | Keyword search across 1-16 memory databases (limit 1-50, default 20) |
| `workspace create <name>` | Create a named workspace manifest |
| `workspace add <name> <path>` | Add a repository to a workspace |
| `workspace refresh <name>` | Import each member's Trace history into that member's memory database |
| `workspace inspect context\|query\|graph\|impact\|review <name> <query>` | Search all members of a workspace |

`--databases` can be repeated or given a comma-separated list.

## Export and visualization

### `export`

| Flag | Default | Meaning |
| --- | --- | --- |
| `--format` | `md` | `md` or `json` |
| `-o`, `--out` | stdout | Output file; `-` also means stdout |
| `--scope` | all scopes | Export only memories and facts in this scope |
| `--limit` | `500` | Maximum memories (1-5000) |
| `--include-stale` | off | Include facts whose evidence content has changed |
| `--wikilinks` | off | Format fact subjects and objects as `[[wikilinks]]` |

Markdown output starts with YAML front matter (`title`, `exported_at`, `scope`,
`memories`, `facts`, `facts_truncated`, `redacted`), followed by an "Active Facts"
table and the memories grouped by scope. JSON output contains `protocol`,
`exported_at`, `memories`, `facts`, `facts_truncated` and `local_only`. The export
scans up to 1,000 claim candidates per scope within an evidence budget;
`facts_truncated` reports that the budget was reached, and the Markdown document
states the same limit. With `-o`, the command prints
`exported N memories and M facts to <path>`; the file replaces the destination
atomically and is readable by its owner only.

### `viz`

Writes `viz.html` beside the database and prints its path. The page shows up to
1,000 of the most recent memories and reports truncation; memory content is escaped
as text.

## Webhooks

See [webhooks.md](webhooks.md).

| Command | Meaning |
| --- | --- |
| `webhook add <url> --allow-egress (--secret-env VAR \| --secret-stdin \| --secret SECRET)` | Register a signed webhook in the user registry (`--allow-egress` and a signing secret are required) |
| `webhook list` | List registered webhooks (and any inactive pre-0.0.1 legacy database rows); secrets are shown as `[redacted]` |
| `webhook remove <id-or-url>` | Remove a webhook from the user registry (or legacy database rows) |
| `webhook migrate --allow-egress` | Move pre-0.0.1 legacy webhooks stored in the database into the user registry |

## MCP server

### `mcp`

Serves the memory tools over MCP stdio. See [mcp.md](mcp.md).

| Flag | Default | Meaning |
| --- | --- | --- |
| `--semantic-model` | none | Enable `brain_semantic` with this exact installed local model |
| `--semantic-endpoint` | `http://127.0.0.1:11434` | Loopback Ollama origin pinned for all semantic tool calls; requires `--semantic-model` |
| `--workspace-database` | none | Enable `brain_workspace_search` for a named database, as `label=/absolute/path`; repeatable |

```sh
trace-brain --db "$PWD/.trace/brain/memory.db" mcp
```

## Shell completion

`trace-brain completion bash|zsh|fish|powershell` prints a completion script for
that shell. `trace-brain completion <shell> --help` explains how to load it.
