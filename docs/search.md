# Search and ranking

trace-brain has three ways to rank memories. Keyword search is the default and
needs nothing but the database. The hashed-word ranker is an offline fallback.
Learned embeddings are opt-in and need a model that you have installed in a local
Ollama.

- [Keyword search](#keyword-search)
- [Tuning recency](#tuning-recency)
- [Hashed-word ranking](#hashed-word-ranking)
- [Learned embeddings](#learned-embeddings)
- [Hybrid ranking](#hybrid-ranking)
- [Learned context](#learned-context)

## Keyword search

Every keyword surface uses one search path: the commands `recall`, `query`, `brief`
and `context`, workspace search, and the MCP tools `brain_search`, `brain_recall`,
`brain_query` and `brain_brief`. The same query therefore ranks the same way
everywhere.

### Query interpretation

- The query is split into literal words made of letters, digits and underscores.
  Operators and punctuation are not interpreted, so a query is never parsed as a
  search expression.
- Words are stemmed with SQLite FTS5 (`porter unicode61`): `test` finds "tests" and
  `decide` finds "decided". Matching is on whole stemmed words; prefixes such as
  `migr` and wildcards such as `migr*` do not match "migrations".
- Common stopwords ("the", "of", "what", ...) are ignored unless the query contains
  nothing else. Negations such as "not" are kept.
- A query may be up to 4,096 bytes and uses at most 16 words.
- A camel-case or snake-case identifier also matches its alternate spelling.
  For example, `parseHTTPHeader` matches `parse_http_header` and the adjacent
  words “parse HTTP header”. The parts must stay in order. This expansion
  applies to ASCII identifiers of at most 128 bytes with two to six parts
  of at least two characters each. It does not expand a plain prefix.
- An empty query, where it is allowed (`context`, `brain_search`), lists the most
  recent memories.

### Ranking

1. **Candidates.** Search fills a window of five times the requested limit (at most
   250 candidates) with memories that contain every word, then with memories that
   contain only some of the words. Content is read only for those candidates.
2. **Tiers.** Memories containing every word always rank above partial matches.
3. **Score.** Within a tier, the score is a blend of
   - 75% text relevance from the SQLite FTS5 BM25 score, normalized against the
     best candidate
   - 15% recency, with a 30-day half-life counted from the start of an imported
     turn or session header when available, otherwise from the memory's last
     update
   - 10% fixed boost for manual and MCP notes

   FTS5 gives additional weight to tightly grouped terms before the
   candidate limit. A query for `retry budget` also rewards “retry the
   budget”. The proximity check accepts either order. Queries of three
   to six words without underscores get an additional BM25 contribution
   for the complete phrase in order, including any stopwords. Other
   matches still qualify. A longer query never gets a bonus for just its
   first few words. Ties are broken deterministically by recency and ID.
4. **Duplicates.** Near-duplicates collapse to the best-ranked copy. Two memories
   are near-duplicates when they have the same scope and the same text, compared
   over the bounded redacted memory, ignoring only
   letter case, whitespace and the digits of redaction markers. Memories that
   differ only in a redacted secret of the same kind at the same position are
   therefore merged. Punctuation and symbols are significant, so "x > y" and
   "x < y" stay distinct.
5. **Excerpts.** Long keyword results use a window covering as many distinct
   literal query words as possible, preferring the complete short phrase
   when it fits. An identifier can anchor the excerpt on its adjacent
   components, including across spaces, underscores, line breaks or
   punctuation. Scattered components do not count. An ellipsis signals
   omitted text. A listing by time or a match found only by stemming keeps
   the original prefix. If that prefix contains warnings, a result of at
   least 512 characters can show a later match after a separate ellipsis
   line. The first part keeps at least half the available space through
   a paragraph break after the last warning. When either part does not
   fit, the original prefix stays intact. All boundaries respect
   redaction markers. For oversized legacy rows Brain reads up to 65,537
   characters and uses the last 256 characters as an extra duplicate check.
   Compact MCP search also selects its short excerpt after redaction.

### Limits

| Limit | Value |
| --- | --- |
| Results | 1-50, default 20 (`brief`: 10) |
| Snippet | 2,048 characters, with truncation reported in JSON output |
| Deadline for `context` and MCP tools | 2 seconds |

Stored text is redacted again when it is read, so a row written by an older version
cannot bypass the current redaction rules.

### Filters

- `scope` (MCP `brain_search`, `workspace query --scope`) is an exact match.
- `since` (MCP `brain_search`) accepts an RFC3339 time or a relative age such as
  `90m`, `36h` or `7d`. It compares the cutoff with the recorded start
  (`source_at`) of an imported turn or session header when available, otherwise
  with the memory's creation time (`created_at`). Both fields use Unix milliseconds.
- `context --trace-db` limits imported memories to one Trace source; manual and MCP
  notes and memories with the scope `global` stay visible.

## Tuning recency

`recall`, `query`, `brief` and `context` accept two flags:

```sh
trace-brain recall retry policy --recency-weight 0.4 --recency-half-life 7d
```

| Flag | Default | Accepted values |
| --- | --- | --- |
| `--recency-weight` | `0.15` | A positive number; `0` keeps the default and negative values are rejected |
| `--recency-half-life` | `30` days | A positive number of days (`14`, `14d`) or a Go duration (`336h`), rounded down to whole days with a minimum of one day |

`--recency`, `--recency-factor` and `--recency-boost` are aliases of
`--recency-weight`. `--recency-days` and `--half-life-days` are aliases of
`--recency-half-life`.

## Hashed-word ranking

`trace-brain context --semantic` ranks by the similarity of hashed bag-of-words
vectors with 256 dimensions instead of keyword search. Despite the flag name it is a
lexical fallback: it invokes no learned model, works offline, and omits results that
share no word with the query. `trace-brain capabilities` reports it as
`"legacy_semantic_flag":"hashed_words"`.

## Learned embeddings

For retrieval by meaning, trace-brain can store vectors produced by an embedding
model that runs in a local [Ollama](https://ollama.com) service.

```sh
trace-brain embed --model EXACT_INSTALLED_MODEL
trace-brain semantic "why did the checkout fail" --model EXACT_INSTALLED_MODEL
```

`embed` writes the vectors; `semantic` embeds only the query and ranks the stored
vectors by cosine similarity. Without `embed`, there is nothing to rank.

### What is and is not sent

- Only an HTTP or HTTPS origin on `localhost` or a loopback IP address is accepted
  as the endpoint, without credentials, path or query. The default is
  `http://127.0.0.1:11434`. Remote endpoints and redirects are refused.
- You name the exact model. trace-brain never pulls or downloads a model.
- The text sent to the model is the already redacted memory content, or the
  redacted query.
- Ordinary search, `context` without `--learned-model`, and the default MCP tools
  never contact a model.

### Indexing rules

- `embed` processes at most 1,000 memories per run. `--offset` continues a capped
  selection (the result reports `limited` and `next_offset`), and `--force`
  recomputes existing vectors.
- Requests are sent in batches of at most 16 texts, and no SQLite transaction is
  held during inference. Oversized responses (more than 8 MiB) and silent
  truncation of the model input are refused.
- A cached vector is tied to the endpoint, the model name, the model digest that
  Ollama reports and a fingerprint of the exact redacted text, which includes the
  redaction algorithm version. A change in any of them makes the vector stale.
- If the model digest changes during a batch, that batch is aborted. A memory that
  changed or was deleted during inference does not receive the obsolete vector.
- Updating or forgetting a memory invalidates or removes its vectors.

### Query rules

| Limit | Value |
| --- | --- |
| Deadline | 1 minute |
| Query | 4 KiB of UTF-8 |
| Scope filter | 256 bytes |
| Scanned memories | 100,000; a larger scan fails rather than returning a partial ranking |
| Results | 1-50 |
| Snippet | 2,048 bytes, redacted, cut at a UTF-8 boundary |
| Encoded result | 64 KiB; `result_truncated` reports a cut |

The JSON result reports `status` (`ready` or `needs_embeddings`), `model`,
`model_digest`, `indexed_memories`, `missing_vectors`, `stale_vectors`,
`skipped_malformed`, optional `warnings`, `result_truncated` and `memories`. Each
memory has `id`, `scope`, `content`, `content_truncated`, `source`, `session_id`,
`turn_id`, `created_at` and `score`.

- Missing and stale vectors are counted and left out of the ranking. Invalid and
  zero-norm stored vectors count as stale.
- Before a match is returned, trace-brain checks that the row still satisfies the
  requested filters and that its current content matches the fingerprint that was
  used when the vector was scored.
- A top-ranked memory whose provenance exceeds the output bounds (256 bytes per
  field) or contains protected text is skipped and counted in `skipped_malformed`,
  with a `warnings` entry, instead of failing the query.
- A read against a database without a vector table reports `needs_embeddings`; it
  does not migrate the database.
- `--min-score` filters by cosine similarity (-1 to 1). The default ranks all valid
  vectors.
- Results are ordered by score, then recency, then ID.

Each memory stores the fingerprint of its redacted content, so cached vectors are
matched in SQL; only rows without a stored fingerprint and the rows about to be
returned are read, verified again and redacted. The scorer reads the stored vector
bytes directly. A content change by an external writer clears the stored
fingerprint.

### MCP

`trace-brain mcp --semantic-model EXACT_INSTALLED_MODEL` registers the read-only
`brain_semantic` tool with the model and endpoint pinned at startup. See
[mcp.md](mcp.md#brain_semantic).

## Hybrid ranking

```sh
trace-brain semantic "checkout failure" --model EXACT_INSTALLED_MODEL --hybrid
```

`--hybrid` (or `hybrid: true` in `brain_semantic`) combines the keyword ranking and
the vector ranking with reciprocal rank fusion
([Cormack, Clarke and Buettcher, 2009](https://doi.org/10.1145/1571941.1572114)):

- Each side contributes up to three times the requested limit, at most 50 results.
- A memory's hybrid `score` is the sum of `1 / (60 + rank)` over the rankings in
  which it appears.
- When scores are equal, the memory with the better keyword rank comes first, then
  the more recent one, then the lower ID.
- Both rankings read the same SQLite snapshot, taken after the model call.

Hybrid output adds `ranking` (`reciprocal_rank_fusion`), `vector_status`, and per
memory `keyword_rank`, `semantic_rank` and `cosine_score` (the original vector
similarity). `--min-score` applies only to the vector side. A note that matches the
keywords can appear before it has a current embedding; when only keyword matches
are available the response reports the status `keyword_only` next to the vector
status. A successful request to the local model is still required.

## Learned context

`trace-brain context --query WORDS --learned-model MODEL` uses learned retrieval for
the protocol-1 context that the Trace CLI consumes; add `--learned-hybrid` for
hybrid ranking. The equivalent Trace command is
`trace context WORDS --learned-model MODEL --learned-hybrid`. Document chunks are
included only with `--learned-include-documents`. `--learned-min-score`,
`--learned-scope` and `--learned-endpoint` correspond to the `semantic` flags.

Retrieval quality and latency with real models have not been benchmarked by the
project; the protocol, cache and ranking paths are covered by offline tests.
