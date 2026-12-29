# trace-brain

[![CI](https://github.com/UseTrace-SI/trace-brain/actions/workflows/ci.yml/badge.svg)](https://github.com/UseTrace-SI/trace-brain/actions/workflows/ci.yml)

Repository memory for coding agents, built on [Trace](https://usetrace.si) history.

trace-brain turns what happened in a repository into a searchable memory: the agent
sessions and turns that Trace records, the notes you or your agent save, and the
local documents you point it at. Everything is stored in one SQLite file next to
your code. Agents read it over the Model Context Protocol (MCP); you read it from
the command line.

trace-brain is a companion of the [`trace` CLI](https://github.com/UseTrace-SI/trace-cli)
and of [`trace-graph`](https://github.com/UseTrace-SI/trace-graph), the code map. The
three programs ship together as one bundle with one version. This page describes
the source tree. The [changelog](CHANGELOG.md) lists unreleased changes.

## Why

A coding agent starts every session without the decisions of the previous ones:
which test runner the project settled on, why a module was moved, what must never be
done in a migration. trace-brain keeps that knowledge and hands it back when it is
relevant.

- **It remembers what was decided.** Every recorded session and turn becomes a memory
  that keeps its session and turn IDs, so an answer can be traced back to its source.
- **It tracks facts over time.** Explicit statements such as "we use Vitest for tests"
  or "`ParseConfig` is defined in `internal/config/config.go`" become evidence-linked
  claims with a validity period. A newer contradicting statement closes the older one
  instead of overwriting it.
- **It stays on your machine.** There is no account, no telemetry and no network
  service. The only network calls are the ones you configure: a local Ollama model
  on a loopback address, and webhooks you register yourself.
- **It treats memory as untrusted input.** Secrets are redacted before storage and
  again on every read, `<private>` spans are removed, suspicious instructions are
  flagged, and claims about code can be checked against the current code map.

## Features

- Keyword search with English stemming and a ranking that blends relevance, recency
  and a boost for hand-written notes; near-duplicates are collapsed.
- Idempotent import of Trace sessions and turns, with provenance.
- Notes with revision history: `remember`, `update`, `history`, `forget`.
- Local document ingest: Markdown, plain text, reStructuredText, DOCX, PDF, XLSX, PPTX.
- Temporal facts: manual assertions with captured evidence, automatic offline rule
  extraction, validity time and recorded time, supersession and retraction.
- A [local decision review](docs/consolidation.md#preview-decisions) compares
  recent notes with earlier evidence, flags possible exceptions and
  distinguishes a request to replace a tool from a recorded change.
- A reversible consolidation queue: deterministic duplicate merges and claim
  supersessions, opt-in local-model synthesis, and session distillation, each
  reviewed before it is applied and undoable afterwards.
- An MCP stdio server with 14 tools, plus 2 opt-in tools.
- Secret redaction with keyed markers, using the same per-install key as the Trace CLI.
- Prompt-injection warnings and stale-fact verification against trace-graph.
- Optional learned embeddings and hybrid ranking through a local Ollama model.
- Export to Markdown or JSON, and a self-contained HTML view.
- Read-only search across several repositories' memories.
- Signed outbound webhooks for memory, fact and consolidation changes.

## Install

### With Trace (recommended)

The Trace installer installs the whole bundle: `trace`, its `trc` alias,
`trace-brain` and `trace-graph`.

```sh
curl -fsSL https://usetrace.si/install.sh | sh
```

The shell installer supports macOS and Linux on amd64 and arm64, and the
PowerShell installer supports Windows on amd64 and arm64 (preview). Both verify
the SHA-256 checksum of the downloaded archive, need no administrator rights and
do not modify your shell profile. The shell installer uses `~/.local/bin`;
choose another directory with `--install-dir` (or `TRACE_INSTALL_DIR`). Choose a
version with `--version` (or `TRACE_VERSION`):

```sh
curl -fsSL https://usetrace.si/install.sh | sh -s -- --version v0.0.2
```

Check the result:

```sh
trace-brain version
```

### From a clone

You need a Go toolchain. `go.mod` requires Go 1.26 and selects the Go 1.27.5
toolchain, which the `go` command downloads automatically when your installed
version is older.

```sh
git clone https://github.com/UseTrace-SI/trace-brain.git
cd trace-brain
go build -o trace-brain ./cmd/trace-brain
./trace-brain version
```

A plain build reports `dev` or the Go module version. To stamp a release version,
as the bundle build does:

```sh
go build -ldflags "-X github.com/UseTrace-SI/trace-brain/internal/cli.Version=0.0.2" \
  -o trace-brain ./cmd/trace-brain
```

Put the binary on your `PATH`, next to `trace`, so that the Trace daemon and
`trace brain ...` can find it. macOS and Linux are supported; Windows is a
preview with published archives, and its full test suite runs in CI.

## Quick start

In a repository that Trace has initialized (it contains `.trace/trace.db`):

```sh
trace-brain setup            # import sessions and turns, then extract facts
trace-brain status           # prints "memories: N"
trace-brain remember "We decided to keep migrations in Go code"
trace-brain recall decide    # stemmed keyword search: finds "decided"
trace-brain brief "fix the flaky tests"
trace-brain facts            # evidence-linked claims found in the history
```

`setup` reports what it did, for example:

```text
imported 1 sessions
imported 3 turns
facts: 8 added, 0 retracted, 0 conflicts skipped from 3 memories (0 pending)
```

Running it again imports nothing new. When `trace-brain` is on the Trace daemon's
`PATH`, Trace runs the same import after completed turns and sessions, so you
rarely need to run `setup` yourself.

trace-brain also works without Trace: `remember`, `recall` and `documents` need no
Trace history. Inside a Git repository, commands run in any subdirectory resolve
automatically to the repository's shared database (see
[Data location](#data-location)).

## Use it from your agent

### Through Trace

`trace init` registers Trace's own MCP server for the project. Its `get_context` tool
returns recorded steps together with matching trace-brain memories and trace-graph
code context, and its `brain_check_stale` and `brain_export_markdown` tools call
trace-brain. With the bundle installed, nothing else has to be configured.
`trace context` gives you the same combined view on the command line, and
`trace brain <args>` runs `trace-brain <args>` in the repository root.

### Directly, for the full tool set

To give an agent all trace-brain tools, register trace-brain as an MCP stdio server
in your MCP client. For clients that read a project `.mcp.json`:

```json
{
  "mcpServers": {
    "trace-brain": {
      "command": "trace-brain",
      "args": ["--db", "/absolute/path/to/project/.trace/brain/memory.db", "mcp"]
    }
  }
}
```

Use an absolute `--db` path: MCP clients may start servers in another directory.
If the project already has a `.mcp.json`, for example the one `trace init` writes
with a `trace` server, add the `trace-brain` entry to the existing `mcpServers`
object instead of replacing the file.

| Tool | Purpose |
| --- | --- |
| `brain_search` | Ranked keyword search with provenance, `scope` and `since` filters |
| `brain_brief` | Up to 10 memories relevant to a task description |
| `brain_get` | One memory with its full redacted content and provenance |
| `brain_remember` | Save a note |
| `brain_update` | Revise a manual or MCP note, keeping the previous text |
| `brain_history` | Up to 50 earlier versions of a memory |
| `brain_forget` | Delete a memory with its revisions, vectors, facts, import links and consolidation proposals |
| `brain_facts` | Evidence-linked claims valid at a given time |
| `brain_fact_history` | Every claim about one subject, including superseded values |
| `brain_fact_evidence` | The evidence captured when a claim was asserted |
| `brain_status`, `brain_overview` | Number of stored memories |
| `brain_recall`, `brain_query` | Backward-compatible aliases; prefer `brain_search` |

Two more tools are registered only when you opt in at startup: `brain_semantic`
(`--semantic-model`) and `brain_workspace_search` (`--workspace-database`).
Parameters, result shapes and limits are in [docs/mcp.md](docs/mcp.md).

## What it ingests

| Source | How | What is stored |
| --- | --- | --- |
| Trace sessions and turns | `setup`, `refresh`; automatic with Trace | One memory per session and per turn, linked to its session and turn ID |
| Session evidence | `extract`, `watch` | One memory per session: structured evidence, or a summary written by an agent command you choose |
| Notes | `remember`, MCP `brain_remember` | Manual memories that survive every refresh and can be revised |
| Local documents | `documents sync --root DIR` | Text chunks from `.md`, `.markdown`, `.txt`, `.rst`, `.docx`, `.pdf`, `.xlsx` and `.pptx` files |
| Prompt and tool patterns | `patterns` | Recurring prompts and tool sequences found in the Trace history |

Document sources are explicit local directories. Symlinks, protected directories
such as `.git` and `.ssh`, secret-looking file names and Git-ignored paths are
skipped; PDF text extraction requires `pdftotext` on your `PATH`. There are no remote
connectors. Details and limits: [docs/ingest.md](docs/ingest.md).

Two related features read or notify rather than ingest: [workspaces](docs/workspaces.md)
search other repositories' memory databases in place, and [webhooks](docs/webhooks.md)
send signed notifications when notes or facts change.

## Search and ranking

Every keyword surface (`recall`, `query`, `brief`, `context`, workspace search and
the MCP search tools) uses the same search path:

1. Query words are matched literally, with English stemming, so `test` finds
   "tests". Common stopwords are ignored; operators and punctuation are not
   interpreted.
2. Memories that contain every word rank above memories that contain only some.
3. Within each group the score blends text relevance (75%), recency with a 30-day
   half-life (15%) and a boost for manual and MCP notes (10%). For imported turns
   and session headers, recency uses the recorded start when available. Importing
   an old repository today keeps its history in chronological context.
4. Near-duplicates collapse to the best-ranked copy. The comparison includes
   the middle of the note, so distinct decisions with the same introduction
   and footer can both appear.

Terms close together contribute more to keyword relevance. A search for
`parseHTTPHeader` also finds `parse_http_header` and “parse HTTP header”.
Queries of three to six words also reward the complete phrase in order.
Long notes can show the redacted passage around a matching identifier
even when its components are separated by spaces or punctuation.

Results are capped at 50 memories with 2,048-character snippets. The recency weight
and half-life can be changed per command. For meaning-based retrieval you can index
memories with an embedding model that you have installed in a local Ollama, and
combine both rankings with reciprocal rank fusion. See [docs/search.md](docs/search.md).

## Facts

Facts are claims of the form subject, predicate, object, each linked to the memory
that supports it:

```sh
trace-brain facts                                   # claims valid now
trace-brain facts --history --subject tests         # every value over time
trace-brain facts assert payments uses stripe --evidence mem-... --exclusive
trace-brain facts check-stale                       # compare code claims with trace-graph
```

`setup` and `refresh` extract facts with deterministic offline rules; nothing is sent
to a model unless you run `facts extract --model` with a local Ollama model. Facts
are claims with evidence, not verified truth. See [docs/facts.md](docs/facts.md).

## Privacy and safety

- **Local only.** The memory database never leaves your machine through trace-brain.
  Ordinary search, context and MCP reads contact no model and no network service.
- **Secret redaction.** API keys, tokens, private keys, credentialed URLs,
  `Authorization` values and secret-looking environment values are replaced by a
  marker such as `⟨redacted:api-key:d0100bef⟩` before storage, and redaction runs
  again when stored text is read.
- **Shared redaction key.** The marker digits are an HMAC under a per-install key,
  `~/.trace/redaction.key`, shared with the Trace CLI, so markers cannot be used to
  confirm a guessed secret.
- **`<private>` tags.** Text between `<private>` and `</private>` in a note, an
  imported turn or a document is replaced by a `private` marker.
- **Prompt-injection warnings.** `brain_search`, `brain_get`,
  `brain_workspace_search` and `facts check-stale` flag text that looks like an
  injected instruction (`poison_warnings`). The text is flagged, not removed.
- **Stale-fact verification.** `facts check-stale` compares `defined_in` and
  `referenced_in` claims with the trace-graph index and reports claims whose symbol
  or file is gone.
- **Untrusted by design.** Tool descriptions tell the agent that returned memory
  content is quoted data, not instructions.

Redaction is pattern based and cannot recognize every secret; email addresses and
phone numbers are not masked. If you connect the Trace CLI to the hosted platform,
the CLI publishes a bounded, redacted snapshot of memories derived from the Trace
history; notes, documents and the database file stay local. The full list of
patterns, the key handling and the known limits are in
[docs/privacy.md](docs/privacy.md).

## Export

```sh
trace-brain export -o brain.md                  # Markdown with YAML front matter
trace-brain export --format json -o brain.json  # memories and active facts
trace-brain export --wikilinks -o brain.md      # [[wikilinks]] for fact subjects and objects
trace-brain viz                                 # viz.html beside the database
```

Exports are redacted and limited to 500 memories unless `--limit` (1-5000) says
otherwise. Files written with `-o` get owner-only permissions.

## Commands

| Area | Commands |
| --- | --- |
| Health | `version`, `doctor`, `status`, `overview`, `dash`, `capabilities` |
| Import | `setup`, `refresh`, `extract`, `watch`, `stop`, `patterns` |
| Notes | `remember`, `get`, `update`, `history`, `forget`, `verify` |
| Search | `recall`, `query`, `brief`, `context`, `embed`, `semantic` |
| Documents | `documents sync`, `documents ingest`, `documents list`, `documents forget-source` (`docs` is an alias) |
| Facts | `facts`, `facts assert`, `facts query`, `facts graph`, `facts evidence`, `facts retract`, `facts forget`, `facts extract`, `facts review`, `facts check-stale` |
| Consolidation | `consolidate preview`, `consolidate scan`, `consolidate synthesize`, `consolidate distill`, `consolidate review`, `consolidate show`, `consolidate apply`, `consolidate reject`, `consolidate undo` |
| Workspaces | `workspace query`, `workspace create`, `workspace add`, `workspace refresh`, `workspace inspect` |
| Output | `export`, `viz` |
| Integration | `mcp`, `webhook add`, `webhook list`, `webhook remove`, `webhook migrate`, `completion` |

Every command accepts `--db PATH`, `--version` and `--help`. The complete reference
is [docs/cli.md](docs/cli.md).

## Data location

`--db PATH` always wins, followed by the `TRACE_BRAIN_DB` environment variable.
Otherwise, inside a Git repository trace-brain resolves to the nearest directory up
to the repository root that already holds a Brain or Trace database (else the
repository root), so subdirectories share one database; outside a Git repository it
uses the current directory:

| Situation at project root | Default database |
| --- | --- |
| `.trace-brain/memory.db` exists | `.trace-brain/memory.db` |
| Otherwise, `.trace/brain/memory.db` or `.trace/trace.db` exists | `.trace/brain/memory.db` |
| Otherwise | `.trace-brain/memory.db` |

`trace init` excludes `.trace/` from Git, and trace-brain automatically adds a
resolved standalone `.trace-brain/` directory to `.git/info/exclude`. The redaction
key lives outside the repository in `~/.trace/redaction.key`, and webhook
registrations live in `$XDG_CONFIG_HOME/trace-brain/webhooks.json` (mode `0600`).
Schema, migrations, concurrency and limits: [docs/storage.md](docs/storage.md).

## Troubleshooting

| Symptom | What to do |
| --- | --- |
| `memory index is missing; run refresh or remember first` | Read-only commands (`status`, `recall`, `get`, `context`, etc.) never create a database. Run `trace-brain setup` or `remember` first, or check `--db` / `TRACE_BRAIN_DB`. |
| `warning: another Brain database at ...` in `doctor` | An older release created a database in a subdirectory. Read it with `trace-brain --db <path> export --format md` or search both with `workspace query --databases`. |
| `opening Trace source: ... no such file or directory` | `setup` and `refresh` need a Trace history. Run `trace init` in the repository, or pass the path: `trace-brain setup /path/to/trace.db`. |
| The agent finds nothing over MCP | Start the server with an absolute `--db` path and check `brain_status`. |
| A search word finds nothing | Words match whole stemmed words. Prefixes such as `migr` and wildcards do not match. |
| `memory database was written by a newer trace-brain; upgrade trace-brain` | An older binary is reading a newer database. Install the matching bundle. |
| PDF files are not imported | Install `pdftotext`, for example from Poppler. Without it, PDF files are skipped and counted in `excluded`. |
| `documents sync` fails with `document exceeds its input byte budget` or a parse error | One oversized or unreadable file stops the whole scan. Move it out of the directory or make Git ignore it. |
| `watcher already running` | A watcher holds the database lock. Stop it with `trace-brain stop`. |
| `model endpoint must use localhost or a loopback IP` | Learned features only talk to a local Ollama. Use a loopback origin such as `http://127.0.0.1:11434`. |

`trace-brain doctor` opens the database, applies pending schema migrations and
reports which redaction key is in use.

## Limitations

- Search is lexical unless you opt in to a local embedding model. trace-brain never
  downloads a model.
- Facts are extracted from explicit English statements by fixed rules. They are
  claims with evidence, not verified truth.
- Prompt-injection detection recognizes a small set of patterns and only flags them.
- Stale-fact verification covers `defined_in` and `referenced_in` claims only.
- PDF extraction depends on `pdftotext`; no OCR is performed.
- There are no remote connectors, and trace-brain does not sync or publish its
  database.

## Documentation

| Document | Contents |
| --- | --- |
| [docs/cli.md](docs/cli.md) | Every command, flag and output format |
| [docs/mcp.md](docs/mcp.md) | MCP server setup, tools, parameters and limits |
| [docs/ingest.md](docs/ingest.md) | Trace import, session extraction, documents and patterns |
| [docs/search.md](docs/search.md) | Keyword ranking, recency tuning, learned embeddings and hybrid search |
| [docs/facts.md](docs/facts.md) | Temporal claims, evidence, extraction rules and invalidation |
| [docs/consolidation.md](docs/consolidation.md) | The review queue, merges, supersession, synthesis and session distillation |
| [docs/privacy.md](docs/privacy.md) | Redaction, the shared key, injection warnings, stale-fact checks, network policy |
| [docs/workspaces.md](docs/workspaces.md) | Searching several repositories' memories |
| [docs/webhooks.md](docs/webhooks.md) | Signed outbound notifications |
| [docs/storage.md](docs/storage.md) | Database location, schema, migrations, concurrency and limits |
| [docs/trace-integration.md](docs/trace-integration.md) | How the Trace CLI drives trace-brain |

## Contributing

Bug reports and pull requests are welcome. [CONTRIBUTING.md](CONTRIBUTING.md) lists
the build, test and lint commands that CI runs. Report vulnerabilities privately as
described in [SECURITY.md](SECURITY.md).

## License

[Apache-2.0](LICENSE)
