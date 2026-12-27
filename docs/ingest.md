# What trace-brain ingests

trace-brain builds its memory from four kinds of local input. Nothing is fetched
from a remote service, and every text is redacted before it is stored (see
[privacy.md](privacy.md)).

- [Trace sessions and turns](#trace-sessions-and-turns)
- [Session extraction](#session-extraction)
- [Notes](#notes)
- [Local documents](#local-documents)
- [Patterns](#patterns)
- [Memory sources and IDs](#memory-sources-and-ids)

## Trace sessions and turns

```sh
trace-brain setup                       # text summary; default source .trace/trace.db
trace-brain setup /path/to/trace.db
trace-brain refresh --trace-db .trace/trace.db   # the same import, as JSON
```

The Trace CLI records agent sessions and their turns in `.trace/trace.db`. `setup`
and `refresh` open that database read-only and store:

| Memory | Scope | Content |
| --- | --- | --- |
| One per session | `sessions` | `Session <id>: agent=... worktree=... started=...` |
| One per turn | `turns` | `Turn <id> (session <id>, seq N): <prompt> \| reasoning: <recorded reasoning>` |

Each imported memory has the source `trace-import` and keeps its `session_id` and
`turn_id`, so search results can be traced back to the recorded turn.

- **Idempotent.** Repeating an import updates the same source entities and creates
  no new memories. With nothing changed it writes nothing.
- **In batches.** Changed entities are stored up to 32 at a time, so a note saved
  meanwhile waits for one batch and not for the whole import. An import that is
  interrupted keeps what it stored. The next one stores what is missing first, then
  compares the rest. Until then, searches see a part of the history.
- **Deletions follow the source.** After reading the whole source, a refresh
  removes imported memories whose session or turn was deleted. Deleted sessions
  also lose their extracted summaries. Manual and MCP notes stay in place.
- **Timing.** The next import fills in start times for existing session headers.
  When the source records a start time, [keyword search](search.md) uses it for
  both turns and headers. Changing only a turn’s start time leaves the imported
  turn count unchanged. A session header includes the time in its text, so a
  corrected header counts as an import.
- **Bounded.** Turn text is redacted before it is cut. A turn that exceeds the
  64 KiB memory budget keeps its beginning and end around an explicit
  `bytes omitted` notice, and invalid UTF-8 is replaced, so one oversized turn never
  blocks the rest of the history. For turns over 512 KiB only the first and last
  256 KiB, cut at line boundaries, are redacted and considered; a secret that
  overlaps the kept text is still redacted whole.
- **Old duplicates stay.** Unlinked duplicate memories created by older versions
  are preserved.
- **Facts.** After the import commits, the offline rule extractor derives facts
  from the new or changed memories. See [facts.md](facts.md).

With `trace-brain` on the Trace daemon's `PATH`, Trace runs `refresh` after
completed turns and sessions. See [trace-integration.md](trace-integration.md).

## Session extraction

```sh
trace-brain extract
trace-brain extract --agent 'my-summarizer'
trace-brain watch --agent 'my-summarizer' --interval 300 --daemon
trace-brain stop
```

`extract` adds one memory per session (scope `sessions`, source `agent-extract`)
that describes the session as a whole. It samples each session's evidence:

- up to 32 of the most recent turns, with the first 2,048 characters of each prompt
  and of each recorded response, and their turn IDs;
- up to 50 file-change observations (path and kind);
- at most 48 KiB of structured JSON, marked `truncated` when something was left out.

Without `--agent`, that evidence JSON is stored as the memory. With `--agent CMD`:

1. `CMD` is run through `sh -c`.
2. It receives, on standard input, the text `Extract a concise memory (one sentence)
   about this session: ` followed by the redacted evidence.
3. Whatever it prints on standard output is redacted and stored as the memory.

Any program that follows this contract works. A minimal stand-in that shows it:

```sh
trace-brain extract --agent 'cat >/dev/null; echo "Session moved the test suite from Jest to Vitest."'
```

The evidence carries an instruction to treat quoted prompts and responses as
untrusted data, to cite turn IDs and not to infer a successful test from an
intention to run it.

Behavior and limits:

- The agent command has a 30-second timeout. On timeout its whole process group is
  stopped. Standard output is capped at 64 KiB and standard error at 4 KiB; a
  command that exceeds either fails for that session.
- The agent runs with the Trace and Brain databases released. When it returns,
  `extract` samples the same bounded, redacted evidence again and discards the
  answer if that sample changed or the session disappeared. It reports the
  number of deferred sessions. Run `extract` again or let `watch` retry them.
  Edits outside the sample or after this check can still require a later run.
- A completed extraction removes summaries for sessions missing from the same
  source at the start of the scan. For sessions that still exist, `extract` or
  `watch` updates the summary. An ordinary `refresh` never runs the agent.
- Sessions whose evidence and agent command are unchanged are skipped, without
  running the agent. Changing the agent command extracts every session again.
- Each session commits independently. A failure is reported and leaves earlier
  successful extractions intact, so the command can simply be run again.

The agent command is yours: trace-brain passes the redacted evidence to it and has
no control over what the command does with that text. If it calls a hosted model,
the evidence is sent there.

### Watching

`watch` repeats `extract` every `--interval` seconds (default 60). It holds a lock
on the database, so only one watcher runs per database. With `--daemon` it runs in
the background and uses these files beside the database:

| File | Purpose |
| --- | --- |
| `<db>.watch.lock` | Lock held while the watcher runs |
| `<db>.watch.pid` | Record of the running watcher |
| `<db>.watch.log` | Output of the background watcher |
| `<db>.watch.stop`, `<db>.watch.ack` | Stop request and its acknowledgement |

`stop` writes a private request addressed to that watcher instance and waits for its
acknowledgement. It never sends a signal to a process ID. Watcher records written by
old versions that only contain a PID are rejected; stop such a watcher from its
original terminal before you upgrade.

## Notes

`trace-brain remember` and the MCP tool `brain_remember` save notes with the scope
`project` unless you choose another one. Notes stay local, survive every refresh and
can be revised with `update`, which keeps up to 50 earlier versions readable through
`history`. See the [command reference](cli.md#notes).

## Local documents

```sh
trace-brain documents sync --root "$PWD/docs" --scope docs --dry-run   # preview
trace-brain documents sync --root "$PWD/docs" --scope docs
trace-brain documents list --root "$PWD/docs"
trace-brain documents sync --root "$PWD/docs" --scope docs --prune
trace-brain documents forget-source --root "$PWD/docs"
```

`docs` is an alias of `documents`, and `documents ingest [root]` is `sync` with the
directory as an optional argument that defaults to `docs`.

### Formats

| Extension | Extraction | Input limit |
| --- | --- | --- |
| `.md`, `.markdown`, `.txt`, `.rst` | Read as text; must be valid UTF-8 without NUL bytes | 128 KiB per file |
| `.docx` | Main-body paragraphs and table text | 2 MiB per file |
| `.pdf` | Text produced by the local `pdftotext -layout` | 16 MiB per file |
| `.xlsx` | Cell values of every sheet, tab-separated, one row per line | 16 MiB per file |
| `.pptx` | Text runs of every slide | 16 MiB per file |

Each document may yield at most 128 KiB of extracted text. Files with other
extensions are ignored.

**PDF.** trace-brain runs `pdftotext -layout -enc UTF-8 - -`, which must be on
your `PATH`. Without it, PDF files are skipped and counted in `excluded`. The PDF
bytes are piped directly over standard input so no temporary file is written to
disk. No OCR is performed.

**DOCX.** Ingestion follows the package's main-document relationship and verifies
its non-macro Word content type. It extracts the main body's paragraphs and table
text, including inserted revisions, and keeps paragraph boundaries, tabs and line
breaks. Comments, headers, footers, footnotes, endnotes, drawings, deleted and
moved-from revisions and field instructions and results are omitted. Layout,
numbering and styles are not rendered. Images, macros, embedded objects, external
content and formulas are neither executed nor fetched. Only the selected parts are
decompressed, in memory; no archive member is written to disk. The implementation
follows the [WordprocessingML structure](https://learn.microsoft.com/en-us/office/open-xml/word/how-to-open-and-add-text-to-a-word-processing-document)
and [package relationship identity](https://learn.microsoft.com/en-us/previous-versions/windows/desktop/opc/parts-overview).

**Office package limits.** DOCX, XLSX and PPTX files are ZIP packages. A package may
have at most 256 entries and 32 MiB of declared expanded data, and each part that is
read may be at most 4 MiB. DOCX additionally limits package metadata parts to
64 KiB, XML to 200,000 tokens and nesting to depth 128. Encrypted packages,
ambiguous identities, unsafe part names, unsupported main document types, malformed
XML and checksum failures in a selected part stop the whole scan before the
database is changed. Office lock files (`~$name.docx`) are excluded.

### What is skipped

Before any file content is read, the scan excludes:

- symbolic links, and anything that is not a regular file;
- protected names, compared without regard to case: `.git`, `.trace`,
  `.trace-brain`, `.trace-graph`, `.ssh`, `.aws`, `.codex`, `.agents`,
  `node_modules`, `vendor`; `.env`, `credentials`, `secret` and `secrets` with or
  without an extension (for example `.env.local`, `credentials.json`,
  `secrets.md`); and the `id_rsa` and `id_ed25519` key files;
- paths excluded by Trace's built-in credential/state rules or by the repository's
  `.traceignore`, and paths that Git ignores when the directory is inside a Git
  work tree (the scan also works without Git);
- paths longer than 512 bytes, paths containing `\`, `:` or control characters,
  and paths that themselves look like a secret.

The source directory itself must not be a protected directory.

### Scan limits

| Limit | Value |
| --- | --- |
| Directory entries visited | 10,000 |
| Directory depth | 16 |
| Candidate files | 512 |
| Total input, and total extracted text | 16 MiB each |
| Stored chunks | 4,096 |
| Time | 30 seconds |

A scan that exceeds a limit, or that fails, leaves the index unchanged. This
includes a single bad file: one text file that is larger than 128 KiB or not valid
UTF-8, or one Office or PDF file that cannot be parsed, stops the whole `sync` with
an error such as `document exceeds its input byte budget`, and nothing is imported.
Move the file out of the source directory, or make Git ignore it, and run the
command again.

### How documents are stored

Extracted text is redacted and split into chunks of 4,096 characters. Each chunk is
a memory with the source `document`, the scope you chose (default `documents`), an
ID starting with `doc-` and the content `Document: <relative path>` followed by the
chunk text. A fingerprint binds each file to its content and to the extractor
version.

`sync` prints a JSON report:

```json
{"excluded":0,"local_only":true,"result":{"imported":7,"unchanged":0,"missing":0,"pruned":0,"chunks":7,"source_files_changed":false},"source_files_changed":false}
```

- `imported` and `unchanged` count files; changed files are re-chunked atomically
  together with their search indexes, and their obsolete learned vectors are
  dropped.
- `missing` counts documents that were imported earlier and are now gone or
  excluded. Their records stay until you run `sync --prune`, which reports them as
  `pruned`.
- `--dry-run` lists the files that a sync would import and does not open or change
  the memory database:
  `{"files":[...],"excluded":0,"submitted":false,"database_changed":false,"prune_requested":false}`.
  It runs the same scan and text extraction as a real sync, so it reads the source
  files and fails with the same error when one of them cannot be parsed.

`documents list --root DIR` prints the stored path, fingerprint, scope, chunk count
and import time of every document of that source. It reports what was imported; it
does not check whether the files have changed since. `documents forget-source`
removes a whole source, including one whose directory no longer exists. Source files
are never modified, and a later `sync` can import a source again.

### Where documents appear

Document chunks are found by `recall`, `query`, `brief`, the MCP search tools,
workspace search and `export`. They are left out of `context` when it is limited to
a Trace source, which is the default in a project initialized with Trace, so
`trace context` does not return them; learned context includes them when you pass
`--learned-include-documents`. Documents are never extracted into facts.

## Patterns

```sh
trace-brain patterns
trace-brain patterns --min 3 --json
```

`patterns` reads up to 10,000 turns from the Trace history and reports prompts and
tool-name sequences that occur at least `--min` times (default 2):

```text
patterns: 2
[prompt] 2 fix the flaky integration tests
[tool_sequence] 2 Read -> Edit
```

Prompts are normalized and redacted; only the first 8,192 bytes of a redacted
prompt are considered, and tool sequences are capped at 64 calls / 1,024 bytes
(older Trace databases without a `turns.tool_calls` column remain readable). Each
run replaces the stored pattern list in the memory database. Patterns are a report,
not memories: they are not returned by search.

## Memory sources and IDs

| Source | Created by | Default scope | ID prefix |
| --- | --- | --- | --- |
| `trace-import` | `setup`, `refresh` | `sessions`, `turns` | `import-` |
| `agent-extract` | `extract`, `watch` | `sessions` | `import-` |
| `manual` | `remember` | `project` (`global` with `--global`) | `mem-` |
| `mcp` | `brain_remember` | `project` | `mem-` |
| `document` | `documents sync` | `documents` | `doc-` |

A memory holds 1 to 65,536 bytes of redacted text, and a scope holds up to 1,024
bytes.
