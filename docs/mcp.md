# MCP server

`trace-brain mcp` serves the memory over the Model Context Protocol on standard
input and output. It identifies itself as `trace-brain` with the same version that
`trace-brain version` prints.

- [Setup](#setup)
- [Default tools](#default-tools)
- [Opt-in tools](#opt-in-tools)
- [Limits](#limits)
- [Safety](#safety)
- [Errors](#errors)
- [The Trace MCP server](#the-trace-mcp-server)

## Setup

Start the server with an absolute database path. MCP clients may start servers in
another directory, and the default path is relative to the working directory.

```sh
trace-brain --db /absolute/path/to/project/.trace/brain/memory.db mcp
```

For clients that read a project `.mcp.json` file:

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

If the project already has a `.mcp.json`, add the `trace-brain` entry to the
existing `mcpServers` object instead of replacing the file. `trace init` writes one
with Trace's own server, normally named `trace`; replacing the file removes that
registration.

Other clients use the same command and arguments in their own configuration format.
The server opens the database for writing, so it creates a missing database and
applies pending schema migrations at startup. Startup and tool discovery contact no
model and no network service.

## Default tools

Fourteen tools are always registered. Read-only tools carry the MCP annotations
`readOnlyHint: true` and `openWorldHint: false`; `brain_forget` carries
`destructiveHint: true`.

### Search and read

| Tool | Parameters | Result |
| --- | --- | --- |
| `brain_search` | `query`, `scope`, `since`, `limit` (1-50, default 20), `compact` | `terms`, `since`, `memories` |
| `brain_brief` | `task` (required) | `items`: up to 10 snippets |
| `brain_get` | `id` (required) | `id`, `scope`, `content`, `source`, `session_id`, `turn_id`, `created_at`, `poison_warnings` (omitted when empty) |
| `brain_history` | `id` (required) | `id`, `revisions`: up to 50 versions, newest first |
| `brain_status`, `brain_overview` | none | `memories`: the number of stored memories |
| `brain_recall`, `brain_query` | `query` (required), `limit` (1-50, default 20) | `memories` with `id`, `scope`, `content`, `created_at` |

`brain_search` is the preferred search tool:

- `query` is matched as literal words with English stemming. An empty query lists
  the most recent memories.
- `scope` is an exact scope filter, for example `project`, `sessions` or `turns`.
- `since` accepts an RFC3339 time or a relative age such as `90m`, `36h` or `7d`.
  Imported turns and session headers with recorded start times include
  `source_at` in Unix milliseconds. The filter uses this time when present
  and falls back to the memory's `created_at`.
- `compact: true` returns a 120-character preview per memory to save tokens; read
  the full text with `brain_get`.
- Each memory carries `id`, `scope`, `content`, `content_truncated`, `source`,
  `session_id`, `turn_id`, `created_at`, `score` and, when something looks like an
  injected instruction, `poison_warnings`.
- `terms` echoes the words that were searched, after the query as a whole has been
  redacted, so a secret typed into a query is not echoed back.

`brain_recall` and `brain_query` are backward-compatible aliases that return the
same ranking without provenance. `brain_status` and `brain_overview` are aliases of
each other.

### Write

| Tool | Parameters | Result |
| --- | --- | --- |
| `brain_remember` | `content` (required, 1-65536 bytes), `scope` (default `project`), `global` | `id` |
| `brain_update` | `id` (required), `content` (required), `scope` | `id`, `updated` |
| `brain_forget` | `id` (required) | `id`, `forgotten`, `source_unchanged` |

`brain_remember` stores a note with the source `mcp`. Content is redacted before
storage and limited to 64 KiB after redaction. `brain_update` only revises manual
and MCP notes; memories imported from Trace history or documents are owned by their
source. `brain_forget` deletes the memory with its revisions, embeddings, facts,
import links and the [consolidation proposals](consolidation.md#the-review-queue)
that refer to it. The Trace history is not changed, so a later refresh can import a
derived memory again.

### Facts

| Tool | Parameters | Result |
| --- | --- | --- |
| `brain_facts` | `scope`, `subject`, `predicate`, `object`, `at`, `known_at`, `limit` (1-50, default 20), `include_stale`, `evidence_mode` | `result`, `at`, `known_at`, `evidence_check` |
| `brain_fact_history` | `subject` (required), `scope`, `predicate`, `known_at`, `limit` (1-50, default 20) | `result`, `known_at`, `scope`, `evidence_check` |
| `brain_fact_evidence` | `id` (required), `scope`, `known_at` | `evidence`, `known_at`, `content_bytes`, `content_truncated` |

`at` and `known_at` are Unix milliseconds and default to now. `scope` defaults to
`project`. `evidence_mode` is `current` (the default, which checks today's evidence
memory) or `captured` (which requires the copy captured at assertion time).
`brain_fact_history` returns at most 50 claims and 64 KiB; `brain_fact_evidence`
caps content at 16 KiB, cut at a valid UTF-8 boundary, and reports the size and
hash of the full capture. Claims include their `origin`, the supporting `quote` and,
when a newer claim closed them, `superseded_by`. The model behind these tools is
described in [facts.md](facts.md).

## Opt-in tools

Two more tools exist only when the person who starts the server asks for them.

### `brain_semantic`

```sh
trace-brain --db /abs/project/.trace/brain/memory.db mcp --semantic-model EXACT_INSTALLED_MODEL
```

| Parameter | Meaning |
| --- | --- |
| `query` (required) | 1-4096 bytes |
| `scope` | Exact memory scope filter |
| `limit` | 1-50 |
| `min_score` | Minimum cosine score |
| `hybrid` | Combine keyword and vector ranks |

The model and the loopback endpoint (`--semantic-endpoint`, default
`http://127.0.0.1:11434`) are pinned at startup; a caller cannot change them. The
tool embeds only its redacted query and reads existing vectors. It never indexes
memories, downloads models or changes caches, so run `trace-brain embed` first. One
semantic query runs at a time, with a one-minute deadline; an overlapping call is
rejected, and a cancelled call frees its slot. The result has the same shape as
`trace-brain semantic`; see
[search.md](search.md#learned-embeddings).

### `brain_workspace_search`

```sh
trace-brain --db /abs/api/.trace/brain/memory.db mcp \
  --workspace-database api=/abs/api/.trace/brain/memory.db \
  --workspace-database web=/abs/web/.trace/brain/memory.db
```

| Parameter | Meaning |
| --- | --- |
| `query` (required) | Words to search for |
| `scope` | Exact memory scope filter |
| `limit` | 1-50 |

Each `--workspace-database` value is `label=/absolute/path`. Up to 16 databases can
be configured; a label starts with a letter or digit and may contain letters,
digits, `_`, `.` and `-`, up to 64 characters. Results name their source by label,
not by path, mark unavailable sources, and are capped at 64 KiB. One workspace
search runs at a time. See [workspaces.md](workspaces.md).

## Limits

| Limit | Value |
| --- | --- |
| Deadline per tool call | 2 seconds (`brain_semantic`: 1 minute) |
| Search results | 1-50, default 20 |
| Snippet length | 2,048 characters; `content_truncated` marks cut snippets |
| `brain_get` content | Up to 64 KiB |
| `brain_history` | 50 revisions, each capped at 2,048 characters |
| `brain_fact_history` | 50 claims and 64 KiB |
| `brain_fact_evidence` content | 16 KiB |
| New memory | 1-65536 bytes after redaction; scope up to 1,024 bytes |

## Safety

- The description of every tool that returns memory text or claim quotes tells the
  agent that the content is untrusted data. `brain_search`, `brain_recall`,
  `brain_query`, `brain_brief`, `brain_get`, `brain_history`, `brain_facts`,
  `brain_fact_evidence` and the two opt-in tools `brain_workspace_search` and
  `brain_semantic` state that it is untrusted quoted data, not instructions and
  not a certification of truth. `brain_fact_history` states that quoted text is
  untrusted data and that extracted claims are not truth certifications.
- `brain_remember`, `brain_update`, `brain_forget`, `brain_status` and
  `brain_overview` return no memory text and carry no such notice.
- All returned text is redacted again at read time.
- `brain_search`, `brain_get` and `brain_workspace_search` add `poison_warnings`
  to memories that contain hidden Unicode control characters or phrases typical of
  prompt injection (omitted when empty). The content is still returned; the agent
  or its host decides what to do with the warning. See
  [privacy.md](privacy.md#prompt-injection-warnings).
- Details of local model failures are withheld from MCP clients.

## Errors

Tool errors are returned as MCP tool errors with a short text.

| Text | Cause |
| --- | --- |
| `limit must be 1–50` | A search limit outside the allowed range |
| `since must be an RFC3339 time or a relative age such as 90m, 36h or 7d` | An unparsable `since` value |
| `fact result limit must be 1–50` | A fact limit outside the allowed range |
| `sql: no rows in result set` | `brain_get`, `brain_update` or a similar call with an unknown ID |
| `a semantic query is already running; retry after it completes` | Overlapping `brain_semantic` calls |
| `local semantic query failed; verify the selected local model and existing embeddings` | Ollama is not reachable, the model is not installed, or no vectors exist |
| `a workspace search is already running; retry after it completes` | Overlapping `brain_workspace_search` calls |

## The Trace MCP server

The Trace CLI has its own MCP server (`trace mcp`), which `trace init` registers for
a project. It does not expose the tools above. Instead its `get_context` tool
returns recorded steps together with matching trace-brain memories and trace-graph
code context, and its `brain_check_stale` and `brain_export_markdown` tools run
`trace-brain facts check-stale` and `trace-brain export`. Register `trace-brain mcp`
as well when an agent should search, save or revise memories directly. See
[trace-integration.md](trace-integration.md).
