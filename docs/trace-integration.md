# Using trace-brain with Trace

trace-brain is one of three local programs that work together:

| Program | Owns |
| --- | --- |
| [`trace`](https://github.com/UseTrace-SI/trace-cli) | The recorded history of agent sessions, in `.trace/trace.db` |
| `trace-brain` | Memories and facts derived from that history, plus your notes and documents |
| [`trace-graph`](https://github.com/UseTrace-SI/trace-graph) | A code map of the current checkout |

The Trace CLI drives the two companions. This page describes what it does with
trace-brain; the CLI's own
[companion documentation](https://github.com/UseTrace-SI/trace-cli/blob/main/docs/companions.md)
is the reference for the CLI side.

- [Install](#install)
- [Automatic refresh](#automatic-refresh)
- [Context for agents](#context-for-agents)
- [Running trace-brain through Trace](#running-trace-brain-through-trace)
- [The local protocol](#the-local-protocol)
- [Where the database is](#where-the-database-is)
- [Hosted features](#hosted-features)

## Install

The Trace installer puts `trace`, `trc`, `trace-brain` and `trace-graph` into the
same directory, with the same version:

```sh
curl -fsSL https://usetrace.si/install.sh | sh
```

To build all three from source, clone the three repositories next to one another
and run the companion target of the CLI:

```sh
cd trace-cli
make companions
export PATH="$PWD/bin:$PATH"
```

Trace finds the companions on its `PATH`. A missing companion never breaks
recording; history tools stay usable and the companion is reported as
`not_installed`.

## Automatic refresh

With `trace-brain` on the Trace daemon's `PATH`:

- daemon startup catches up the memory, and every successfully processed turn or
  session completion queues a refresh;
- refreshes do not block recording, and bursts are coalesced;
- a refresh imports history and runs the offline fact extractor. It does not run an
  extraction agent and performs no network synchronization;
- each refresh has a one-minute deadline, and a failed refresh does not fail
  recording.

```sh
trace companions refresh          # refresh now
trace companions status --json    # last completed refresh
trace companions disable-auto     # per project
trace companions enable-auto
```

Setting `TRACE_COMPANIONS=0` disables automatic work in that daemon process; manual
refresh remains available. Restart a running daemon after you change its `PATH` or
install or upgrade the companions.

## Context for agents

`trace init` registers the Trace MCP server in the project's `.mcp.json`. Its
read-only `get_context` tool, like `trace context` on the command line, returns
three parts: recorded `steps`, `brain` memories and `graph` code context.

```sh
trace context --path main.go "authentication" --json
```

- Brain results carry each memory's source, session and turn links.
- The lookup never creates a database, refreshes an index or runs extraction.
  Context right after an edit can therefore describe the previous state.
- Trace limits imported memories to the current project's history. Notes in the
  same database stay available. Document chunks are not part of this context.
- Memory content passes through the CLI's own redaction before it is returned to
  the agent, in addition to trace-brain's.

The Trace MCP server also offers two tools that call trace-brain:

| Trace MCP tool | Runs |
| --- | --- |
| `brain_check_stale` | `trace-brain facts check-stale --json` against the project's graph database |
| `brain_export_markdown` | `trace-brain export` as Markdown |

It does not expose trace-brain's own tools. To let an agent search, save and revise
memories directly, register `trace-brain mcp` as a second server; see
[mcp.md](mcp.md).

Two more CLI features build on trace-brain:

- `trace context WORDS --learned-model MODEL --learned-hybrid` uses learned
  retrieval, see [search.md](search.md#learned-context).
- `trace review --decision-query TEXT` includes matching project claims from
  `trace-brain facts review`, see [facts.md](facts.md#review-as-of-a-date).

## Running trace-brain through Trace

Trace runs any executable named `trace-<name>` on its `PATH` as `trace <name>`, in
the root of the repository:

```sh
trace brain remember "Use bounded authentication requests"
trace brain recall authentication
```

Both `trace brain ...` and standalone `trace-brain` resolve to the repository
root inside a Git repository, so running from a subdirectory shares the same
database.

## The local protocol

Trace calls two trace-brain commands and reads their JSON output:

```sh
trace-brain --db DB refresh --trace-db TRACE_DB
trace-brain --db DB context --trace-db TRACE_DB --query WORDS --limit 20
```

Both answers contain `"protocol": 1` and a `status`.

| trace-brain status | Meaning |
| --- | --- |
| `ready` | The answer is usable |
| `missing_index` | There is no memory database yet |
| `needs_refresh` | The database has no import table yet |
| `needs_embeddings` | A learned lookup found no usable vectors |

Trace adds its own statuses around the call, such as `not_installed`,
`unsupported_protocol`, `invalid_response`, `failed`, `timeout`, `cancelled` and
`output_limit`. Lookups have a two-second deadline; learned lookups allow about one
minute. This local protocol is unrelated to the protocol of Trace's cloud sync.

## Where the database is

Trace passes `--db` explicitly: an existing `.trace-brain/memory.db` in the
repository root is kept, otherwise `.trace/brain/memory.db` is used. trace-brain's
own default follows the same rule, see [storage.md](storage.md#database-location).
All state under `.trace` and the standalone `.trace-brain` directory are excluded
from the snapshots that the CLI records.

After `trace sync pull --into CHECKOUT`, the CLI runs the same refresh in the new
checkout. Derived memories are rebuilt there with their original session and turn
IDs. Notes are not copied.

## Hosted features

trace-brain itself has no hosted component. When you connect the Trace CLI to the
hosted platform with an approved personal connection, the CLI publishes a bounded,
redacted context snapshot that includes memories derived from the Trace history,
and the hosted project view shows the latest snapshot. Its graph part describes the
checkout as it was when indexed, with the index timestamp. Notes, document chunks
and the database file stay local. See
[privacy.md](privacy.md#what-leaves-your-machine).
