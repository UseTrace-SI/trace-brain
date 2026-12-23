# Storage, schema and limits

trace-brain keeps everything in one SQLite database per repository. This page
describes where that file is, how it is upgraded, how concurrent access behaves and
which bounds apply.

- [Database location](#database-location)
- [Files](#files)
- [What can be rebuilt](#what-can-be-rebuilt)
- [Schema and migrations](#schema-and-migrations)
- [Concurrency](#concurrency)
- [Limits](#limits)
- [Platforms and build](#platforms-and-build)

## Database location

`--db PATH` selects the database. Without `--db`, `TRACE_BRAIN_DB` selects it when
set. Otherwise trace-brain resolves the project root first: inside a trusted Git
repository it uses the nearest directory from the working directory up to the
repository root that already holds `.trace-brain/memory.db`,
`.trace/brain/memory.db` or `.trace/trace.db`, else the repository root (so
subdirectories share one database). Outside a Git repository it uses the current
working directory. At that project root:

| Situation | Database |
| --- | --- |
| `.trace-brain/memory.db` exists | `.trace-brain/memory.db` |
| Otherwise, `.trace/brain/memory.db` or `.trace/trace.db` exists (a project initialized with Trace) | `.trace/brain/memory.db` |
| Otherwise | `.trace-brain/memory.db` |

A database that already exists in `.trace-brain/` therefore keeps being used after
you initialize Trace in the same repository, so local data is preserved. When
trace-brain opens a resolved standalone `.trace-brain/memory.db` inside a Git
repository, it adds `.trace-brain/` to `.git/info/exclude` automatically, and
`doctor` warns about any stray subdirectory databases created by older releases.

Commands that write create the database and its directory (mode 0700) when they
are missing (`remember`, `setup`, `refresh`, `doctor`, `documents sync`, `mcp`,
etc.). Commands that only read (`status`, `overview`, `dash`, `recall`, `query`,
`brief`, `viz`, `get`, `history`, `verify`, `export`, `context`, `semantic`,
`documents list`, `workspace query`, `workspace inspect`, fact reads,
`consolidate review`/`show`) never create a database; see the
[command reference](cli.md#conventions).

## Files

| Path | Purpose |
| --- | --- |
| `memory.db` | The database: memories, the keyword index, revisions, import links, facts, captured evidence, learned vectors, document records, patterns and the consolidation review queue (webhooks are stored separately in user config `webhooks.json`) |
| `memory.db-wal`, `memory.db-shm` | SQLite write-ahead log files, present while the database is in use |
| `viz.html` | Written beside the database by `trace-brain viz` |
| `memory.db.import.lock` | Locked while Trace history is imported; empty, and left in place afterwards |
| `memory.db.watch.lock`, `.watch.pid`, `.watch.log`, `.watch.stop`, `.watch.ack` | Watcher state, see [ingest.md](ingest.md#watching) |
| `.trace-brain/workspaces/<name>.json` | Workspace manifests, under the resolved project root (Git root when inside Git, else working directory) |
| `$XDG_CONFIG_HOME/trace-brain/webhooks.json` (or OS user config dir) | Private user-level webhook registry (mode `0600`), keyed by canonical database path |
| `~/.trace/redaction.key`, or `$TRACE_HOME/redaction.key` when `TRACE_HOME` is set to an absolute path | The redaction key shared with the Trace CLI, see [privacy.md](privacy.md#the-redaction-key) |

To back up the memory, copy the database while no trace-brain process is writing
to it. In write-ahead-log mode, recent changes can still be in `memory.db-wal`.

## What can be rebuilt

| Data | Can it be rebuilt? |
| --- | --- |
| Memories imported from Trace history | Yes, with `setup` or `refresh`, as long as the Trace history exists. They keep their session and turn IDs. |
| Document chunks | Yes, with `documents sync`, from the source files |
| Extracted facts | Yes, by extraction from the memories |
| Learned vectors | Yes, with `embed` |
| Notes written with `remember` or `brain_remember`, and their revisions | No. They exist only in this database. |
| Manually asserted facts and their captured evidence | No |
| Consolidation proposals and their undo records | No |
| Webhook registrations | No |

Notes are never uploaded or copied to another checkout. A second checkout rebuilds
its derived memories from the recovered Trace history.

## Schema and migrations

The database records its schema version in `PRAGMA user_version`. This version of
trace-brain writes schema version 10.

| Version | Change |
| --- | --- |
| 1 | Baseline schema |
| 2 | Porter-stemmed keyword index |
| 3 | Stored content fingerprints |
| 4 | Keyed-marker content fingerprints (redaction algorithm `redact-v3`) |
| 5 | Restore cleared content fingerprints |
| 6 | Memory scope and `updated_at` columns |
| 7 | Webhooks and patterns |
| 8 | `redact-v4` re-redaction and fingerprints |
| 9 | Reversible consolidation review queue |
| 10 | Memories source and session index |

How upgrades work:

- Opening a database for writing applies any pending migrations once, inside one
  write transaction, and upgrades existing files in place without data loss. An
  up-to-date database is not rewritten when it is opened. `trace-brain doctor` is a
  convenient way to run the upgrade explicitly.
- A database written by a newer version is refused rather than modified, by
  commands that write and by commands that only read:
  `memory database was written by a newer trace-brain; upgrade trace-brain`.
  `context`, `get`, `history`, `verify`, fact reads and learned reads fail with
  that error (Trace then reports the brain companion as failed), and
  `workspace query` reports that source as unavailable.
- Commands that only read never migrate. Older schemas stay readable; a database
  that has not been upgraded to version 2 keeps using its unstemmed keyword index
  for such reads.
- An upgrade holds the write transaction for its whole duration, because it
  rebuilds the keyword index and recomputes the fingerprint of every memory.
  Concurrent writers and openers wait, up to SQLite's 30-second busy timeout, until
  the first open after an upgrade has finished. The project measured roughly
  0.5-2 seconds per 20,000 memories and about 7 seconds for 200,000 during
  development; these figures were not measured again for this document.
- After the upgrade to version 4, learned vectors cached by earlier versions are
  reported as stale until the next `embed` run. A content change by an external
  writer clears a memory's stored fingerprint; trace-brain's own writers set it
  again, and version 5 restores fingerprints that earlier builds had left cleared.

## Concurrency

- The database uses SQLite's write-ahead log. Writers start their transaction in
  IMMEDIATE mode and wait up to 30 seconds for the lock; commands that only read
  wait up to 2 seconds.
- An import reads, redacts and compares the Trace history without a write
  transaction, and stores what changed in short ones. Each of these reads the import
  fingerprints again before it writes. A manual save waits for one batch at most.
- One import at a time writes to a database, guarded by `memory.db.import.lock`.
  Another one waits up to 30 seconds and then fails.
- Concurrent first opens retry the short initialization that enables the
  write-ahead log.
- A writing process uses a small connection pool, so a long learned scan cannot
  starve other MCP tools; writes stay serialized.
- `extract` holds no database transaction while its agent command runs, and
  `embed` holds none during inference.
- Saving or revising a note commits its content, keyword index entry, hashed-word
  vector and revision record together.
- Only one watcher runs per database.

## Limits

Search and context:

| Limit | Value |
| --- | --- |
| Query | 4,096 bytes, 16 words |
| Results | 1-50, default 20; `brief` 10; `dash` 10 |
| Candidate window | 5 times the limit, at most 250 |
| Snippet | 2,048 characters |
| `context` and MCP tool deadline | 2 seconds (learned context and `brain_semantic`: 1 minute) |
| `context --facts` | 0-20 claims, quotes capped at 256 bytes |
| Workspace search | 1-16 databases, 1-50 results, 64 KiB over MCP |

Memories:

| Limit | Value |
| --- | --- |
| Memory content | 1-65,536 bytes after redaction |
| Scope | 1,024 bytes |
| Revisions kept per memory | 50, each shown up to 2,048 characters |
| `viz` | 1,000 most recent memories |
| `export` | 1-5,000 memories, default 500; up to 1,000 claim candidates per scope; 5-second deadline |
| `verify` | 50 source references, 2-second deadline |

Import and extraction:

| Limit | Value |
| --- | --- |
| Imported turn | 64 KiB after redaction; over 512 KiB of raw text only the first and last 256 KiB are considered |
| Session evidence for `extract` | 32 turns, 50 file changes, 48 KiB |
| Agent command | 30-second timeout, 64 KiB of output, 4 KiB of error output |
| `patterns` | 10,000 turns, 30-second deadline |
| Document scan | 10,000 entries, depth 16, 512 files, 16 MiB of input and of text, 4,096 chunks, 30 seconds |
| Document text | 128 KiB per file, chunks of 4,096 characters |

Facts:

| Limit | Value |
| --- | --- |
| Claims per database | 10,000; automatic extraction stops at 8,000 |
| Claims per memory | 16, of which 8 references; quote up to 512 bytes |
| Captured evidence | 64 KiB each, 32 MiB in total |
| Extraction per `setup` or `refresh` | 500 memories, batches of 32, no new batch after 15 seconds |
| `facts extract` | 1-10,000 memories (default 1,000); with `--model` 1-100 (default 20), 16 KiB per memory, 5-minute deadline |

Learned embeddings:

| Limit | Value |
| --- | --- |
| `embed` | 1,000 memories per run, batches of 16, 5-minute deadline |
| Model response | 8 MiB |
| `semantic` | 100,000 scanned memories, 1-50 results, 64 KiB encoded result, 1-minute deadline |

Webhooks: 16 per database, at most 1.5 seconds per delivery.

Consolidation:

| Limit | Value |
| --- | --- |
| Proposals per scan | 100 |
| Notes / claims read per scan | 10,000 notes (8 MiB) / 10,000 claims |
| Sessions / turns per distillation | 100 / 500 |
| Lessons per session | 8 |
| Listing | 1-100 proposals, default 20 |
| Summary / payload / undo | 2 KiB / 8 KiB / 4 MiB |
| Synthesis | 2-8 evidence memories, 24 KiB prompt, 4 KiB note |

## Platforms and build

- macOS, Linux and Windows run the full CI suite; Windows builds are also
  cross-compiled (`windows/amd64` and `windows/arm64`) and smoke-tested with a
  memory round trip on `windows-latest` in CI.
- trace-brain is pure Go. SQLite is the pure-Go `modernc.org/sqlite` driver, so no
  C compiler is needed and builds work with `CGO_ENABLED=0`.
- `go.mod` declares the language version Go 1.26 and selects the Go 1.27.5
  toolchain for builds, which the project chose for its patched certificate
  verifier. CI pins that compiler and runs `govulncheck`. Runtime dependencies are
  pinned in `go.mod` and `go.sum`.
- The bundle build compiles `trace`, `trace-brain` and `trace-graph` for macOS,
  Linux and Windows on amd64 and arm64 and gives all three the same version.
