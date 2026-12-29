# Changelog

All notable changes to trace-brain are documented in this file. The format is based
on [Keep a Changelog](https://keepachangelog.com/).

trace-brain is versioned together with the Trace bundle: `trace`, `trace-brain` and
`trace-graph` carry the same version number. Development builds that were
distributed with the bundle before this file existed are not listed here.

## [Unreleased]

### Fixed

- The offline extractor now uses `rules-v2`. A “Use X instead of Y”
  request no longer records X as the active tool. Normal extraction
  rechecks older rule-derived facts and can retract a mistaken automatic
  claim. The original note and manual assertions remain untouched.
- Local review recognizes role-first decisions and proposed switches.
  The named previous tool must agree with the most recent choice.

### Added

- Decision review recognizes role and provider changes, migrations and
  explicit replacement requests. A request needs a matching earlier
  choice and cannot become evidence that a switch was completed. These
  comparisons leave stored facts and the proposal queue untouched.
- Long keyword excerpts can preserve the original warning paragraphs
  and show a separate later match inside the same character budget.
  If no safe paragraph break fits, the original prefix is retained.

- Keyword search gives short ordered phrases additional weight before
  selecting candidates. Long notes and compact MCP results can show the
  passage corresponding to a camel-case or snake-case query across
  punctuation and whitespace. Prefix warnings stay visible.

- Keyword retrieval rewards nearby words and recognizes alternate spellings
  of code identifiers. Long results and compact MCP previews show the
  matching passage when possible. Duplicate detection compares the middle
  of a redacted memory, preserving distinct decisions in similar notes.

- Keyword `context`, `brain_search` and workspace results include `source_at`
  when Trace recorded a start time. `created_at` still records when Brain
  created the memory.

### Changed

- Brain and the CLI now compile each shared redaction pattern on the first
  possible match. The expected outputs, Brain's supplemental masking and
  the fingerprint algorithm remain unchanged.

### Fixed

- Backfilled turns and session headers now rank by their recorded start time in
  keyword search, including the MCP `since` filter.
- Correcting a turn's time now queues its claims for extraction again. Earlier
  `--known-at` queries retain the prior decision. A note moved to a different
  scope during model extraction stays pending for its new scope.
- `extract` releases the Trace database before running an agent. It discards the
  answer if the sampled evidence changed during the command. A completed
  `extract`, `setup` or `refresh` also removes summaries of deleted sessions.

- **More credential formats are masked**, the same ones as in the Trace CLI.
- **Saving a note while history is imported.** `setup` and `refresh` held the
  database's write lock from before the first turn was read to after the last one
  was stored, even when nothing had changed. On a long history `brain_remember` and
  other writers timed out for that whole time. An import now takes the lock only to
  store a batch of up to 32 changed entries, and not at all when nothing changed.
  An interrupted import keeps what it stored. The next one starts with what is
  still missing, so a first import that needs more than Trace's one-minute limit
  is completed by later refreshes.
- **`forget` left the text in the consolidation queue.** Proposals, their undo
  records and the duplicates merged into a note still held its content. They are
  deleted with it.

## [0.0.2] - 2026-12-15

Part of the coordinated `v0.0.2` Trace bundle release.

### Added

- **Consolidation review queue.** `consolidate scan` queues deterministic merges of
  duplicate notes and supersessions of still-open contradicted claims;
  `consolidate review` and `show` inspect them, `apply`, `reject` and `undo` decide
  them. Every applied proposal keeps an undo record. `consolidate synthesize`
  optionally asks an explicit local Ollama model for a higher-order note over
  evidence-linked memories.
- **Session distillation.** `consolidate distill` resolves the decisions and
  lessons of imported sessions across their turns with offline rules, keeps
  provenance to every source turn and queues them for review as durable notes.

### Changed

- **Memory store.** The schema version is 10 (0.0.1 writes version 8; adds
  `memories_source_session` index). Databases migrate in place; a 0.0.1 build
  refuses a database written by this version.
- **Redaction & evidence.** `<private>` spans are preserved without HTML
  escaping and redacted before truncation across `extract`, `dash`, `--semantic`,
  consolidation payloads, and review facts; redaction parity includes
  `trace-token` and unterminated PEM blocks.
- **Webhooks.** `webhook add` supports `--secret-env VAR` and `--secret-stdin`
  in addition to `--secret`, with locked atomic config writes and stricter SSRF
  IP filtering.

### Fixed

- **Slack webhook redaction.** The pattern now requires the same
  start-of-credential boundary as the other provider patterns, so a webhook
  URL glued to a preceding letter is no longer treated as a credential.
  Mirrors the trace-cli redactor.

## [0.0.1] - 2026-12-09

First public release in the coordinated 0.0.1 bundle (source `669132a`).

### Added

- **Memory store.** One local SQLite database per repository with a stemmed
  full-text index, write-ahead logging and in-place schema migrations (schema
  version 8). A database written by a newer version is refused instead of modified.
- **Trace import.** `setup` and `refresh` import Trace sessions and turns
  idempotently, keep their session and turn IDs and remove memories whose source
  was deleted. `refresh` and `context` speak the local protocol 1 that the Trace
  CLI uses.
- **Session extraction.** `extract`, `watch` and `stop` store one memory per
  session, either as structured evidence or as a summary produced by an agent
  command of your choice. `patterns` reports recurring prompts and tool sequences.
- **Notes.** `remember`, `get`, `update`, `history`, `forget` and `verify`, with up
  to 50 revisions per note and a `--global` scope.
- **Keyword search.** `recall`, `query`, `brief` and `context` share one ranking:
  all-word matches first, then a blend of relevance, recency and a boost for manual
  notes, with near-duplicates collapsed. The recency weight and half-life can be set
  per command.
- **Local documents.** `documents sync`, `ingest`, `list` and `forget-source` for
  Markdown, plain text, reStructuredText, DOCX, PDF (through a local `pdftotext`),
  XLSX and PPTX, with size limits and exclusion of symlinks, protected names and
  Git-ignored paths.
- **Facts.** Evidence-linked claims with validity time and recorded time: `facts`,
  `facts assert`, `query`, `graph`, `evidence`, `retract`, `forget` and `review`;
  automatic offline rule extraction after every import; supersession that is
  derived at read time; and opt-in extraction with a local Ollama model.
- **Stale-fact verification.** `facts check-stale` compares `defined_in` and
  `referenced_in` claims with the trace-graph index.
- **MCP server.** `trace-brain mcp` serves 14 tools over stdio (`brain_search`,
  `brain_brief`, `brain_get`, `brain_remember`, `brain_update`, `brain_history`,
  `brain_forget`, `brain_facts`, `brain_fact_history`, `brain_fact_evidence`,
  `brain_status`, `brain_overview`, `brain_recall`, `brain_query`) and two opt-in
  tools (`brain_semantic`, `brain_workspace_search`).
- **Redaction.** Secret patterns and `<private>` spans are replaced by keyed
  markers before storage and again on every read. The marker key is shared with the
  Trace CLI.
- **Prompt-injection warnings.** `brain_search`, `brain_workspace_search` and
  `facts check-stale` flag suspicious text with `poison_warnings`.
- **Learned embeddings.** Opt-in `embed` and `semantic` commands, hybrid ranking by
  reciprocal rank fusion and learned context, all restricted to an Ollama service
  on a loopback address.
- **Workspaces.** `workspace query`, `create`, `add`, `refresh` and `inspect`
  search several repositories' memory databases without copying them.
- **Export.** `export` writes redacted Markdown or JSON, optionally with
  `[[wikilinks]]`; `viz` writes a self-contained HTML page.
- **Webhooks.** `webhook add`, `list` and `remove` register HMAC-signed outbound
  notifications for note and fact changes.
- **Documentation.** A rewritten README, reference documents under `docs/`,
  `CONTRIBUTING.md` and `SECURITY.md`.

### Known limitations

- Search is lexical unless a local embedding model is configured.
- Redaction is pattern based; email addresses and phone numbers are not masked.
- `<private>` spans are not recognized inside the session evidence that `extract`
  builds.
- Prompt-injection detection flags a small set of patterns and never blocks
  content.
- macOS and Linux only.
