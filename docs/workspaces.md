# Workspaces

A workspace lets you search the memories of several repositories at once. Each
repository keeps its own memory database; workspace commands read those databases
where they are and never copy them into one another.

- [Ad hoc search](#ad-hoc-search)
- [Named workspaces](#named-workspaces)
- [Workspace search for agents](#workspace-search-for-agents)

## Ad hoc search

```sh
trace-brain workspace query flaky tests \
  --databases /abs/api/.trace/brain/memory.db \
  --databases /abs/web/.trace/brain/memory.db --limit 10
```

| Flag | Default | Meaning |
| --- | --- | --- |
| `--databases` | required | 1-16 memory database paths; repeat the flag or separate paths with commas |
| `--limit` | `20` | Maximum combined memories (1-50) |
| `--scope` | none | Exact memory scope filter |

The command prints protocol-1 JSON:

```json
{
  "protocol": 1,
  "ranking": "all_terms_then_source_rank_then_recency",
  "partial": false,
  "sources": [
    {"database": "/abs/api/.trace/brain/memory.db", "status": "ready"},
    {"database": "/abs/web/.trace/brain/memory.db", "status": "ready"}
  ],
  "memories": [
    {
      "database": "/abs/web/.trace/brain/memory.db",
      "rank": 1,
      "matched_all_terms": true,
      "id": "mem-1d9e0d8610c8ed4ec454e1a4d232e8af",
      "scope": "project",
      "content": "Web app decided to use flaky test quarantine",
      "source": "manual",
      "created_at": 1796536574084
    }
  ]
}
```

- Each database is searched with the ordinary [keyword search](search.md).
- Matches for every searched word come first across all sources. Within each tier,
  the rank inside the source and recency decide the order. Each result reports its
  source `rank` and `matched_all_terms`. Ties between sources use the recorded
  start (`source_at`, Unix milliseconds) when available, otherwise `created_at`.
- A database that is missing, unreadable or written by a newer version is listed
  with the status `unavailable`, and `partial` becomes `true`. The other sources
  are still searched.
- Databases are opened read-only and read with bounded concurrency (up to 4
  workers) under a two-second deadline. If healthy sources finish while a slow
  source times out, the healthy results are returned with `partial: true` and the
  timed-out source marked `unavailable`.

## Named workspaces

A manifest stores a list of repositories under a name, so that you do not have to
repeat the paths.

```sh
trace-brain workspace create platform
trace-brain workspace add platform ../api
trace-brain workspace add platform ../web
trace-brain workspace refresh platform
trace-brain workspace inspect query platform "flaky tests"
```

| Command | Meaning |
| --- | --- |
| `workspace create <name>` | Create an empty manifest. If it exists, its members are printed and nothing changes. |
| `workspace add <name> <path>` | Add a repository directory. The path is stored as an absolute path, and the manifest is created when it does not exist yet. |
| `workspace refresh <name>` | For each member, import its Trace history into its own memory database and run the offline fact extractor. |
| `workspace inspect <kind> <name> <query>` | Search all members. `<kind>` is `context`, `query`, `graph`, `impact` or `review`. |

**Manifests** are JSON files at `.trace-brain/workspaces/<name>.json` under the
resolved project root (the Git repository root when inside Git, else the current
working directory), with owner-only permissions and file-locked atomic updates:

```json
{
  "name": "platform",
  "members": ["/abs/api", "/abs/web"],
  "created_at": 1796536582357
}
```

A workspace name must start with an ASCII letter or digit and contain only ASCII
letters, digits, `_`, `.` and `-` (up to 64 characters; Windows reserved device
names are rejected). A workspace can have at most 16 members, and `workspace create`
refuses to overwrite a corrupt manifest.

**Member databases.** For a member directory, trace-brain uses
`.trace-brain/memory.db` when it exists, otherwise `.trace/brain/memory.db` when
`.trace/brain/memory.db` or `.trace/trace.db` exists, otherwise
`.trace-brain/memory.db`. Its Trace history is `.trace/trace.db`, or `trace.db` in
the member directory.

**Refresh** prints one entry per member with the status `ready`, `import_failed` or
`unavailable`, and an `error` text when something went wrong. A member without a
Trace history only has its existing memory database opened; if neither `trace.db`
nor `memory.db` exists, it is reported `unavailable` without creating an empty
database.

**Inspect** prints JSON with `kind`, `workspace`, `query`, `sources`, `partial` and
`memories`. The kinds `graph`, `impact` and `review` also return `facts`: the
current `project` claims of each member whose subject or object equals the query.
`inspect` has a five-second deadline.

```sh
trace-brain workspace inspect graph platform tests
```

## Workspace search for agents

Start the MCP server with one `--workspace-database` argument per database to
register the read-only `brain_workspace_search` tool:

```sh
trace-brain --db /abs/api/.trace/brain/memory.db mcp \
  --workspace-database api=/abs/api/.trace/brain/memory.db \
  --workspace-database web=/abs/web/.trace/brain/memory.db
```

The tool accepts `query`, an optional exact `scope` and a combined `limit` of 1-50.
It names sources by the labels you configured, not by path, marks unavailable
sources, and caps its structured result at 64 KiB. An agent can only search the
databases you listed. See [mcp.md](mcp.md#brain_workspace_search).
