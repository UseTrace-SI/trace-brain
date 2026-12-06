# Privacy and safety

trace-brain stores what was said in agent sessions, so it is built to keep that
text on your machine, to remove secrets from it, and to hand it to agents as
untrusted data.

- [What leaves your machine](#what-leaves-your-machine)
- [Secret redaction](#secret-redaction)
- [Private tags](#private-tags)
- [The redaction key](#the-redaction-key)
- [Prompt-injection warnings](#prompt-injection-warnings)
- [Stale-fact verification](#stale-fact-verification)
- [Memory is untrusted data](#memory-is-untrusted-data)
- [Files and permissions](#files-and-permissions)
- [Limits you should know](#limits-you-should-know)

## What leaves your machine

By default, nothing. trace-brain has no account, no telemetry and no update check.
It opens network connections in two cases only, both of which you configure:

| Feature | Destination | Data |
| --- | --- | --- |
| `embed`, `semantic`, `context --learned-model`, `facts extract --model`, `mcp --semantic-model` | An Ollama service on `localhost` or a loopback IP address. Remote endpoints and redirects are refused. | Redacted memory text or the redacted query |
| Webhooks you register with `webhook add` | The HTTPS URL you registered (or a loopback HTTP URL) | A signed JSON event with the redacted content of the changed note or fact |

`trace-brain capabilities` reports this policy as JSON, including
`"context_network": false`, `"remote_connectors": false` and
`"hosted_publication": false`.

trace-brain also runs three kinds of local programs:

- `git`, to find Git-ignored paths during a document scan;
- `pdftotext`, to extract text from PDF files;
- the command you pass to `extract --agent` or `watch --agent`, which receives the
  redacted session evidence on standard input. What that command does with the
  text, including sending it to a hosted model, is outside trace-brain's control.

The Trace CLI can be connected to the hosted Trace platform. That is a feature of
the CLI, not of trace-brain, but it concerns memory content: with an approved
personal connection the CLI publishes a bounded, redacted context snapshot that
includes memories derived from the Trace history (the sources `trace-import` and
`agent-extract`). Manual and MCP notes, document chunks and the database file itself
are not part of that snapshot. See the CLI's
[companion documentation](https://github.com/UseTrace-SI/trace-cli/blob/main/docs/companions.md).

## Secret redaction

Text is redacted **before it is stored**: imported sessions and turns, session
evidence, agent summaries, notes, document chunks, and fact subjects, objects and
quotes. Webhook payloads carry the same redacted text.

Text is redacted **again when it is read**: `recall`, `query`, `brief`, `context`,
workspace search, `dash`, `viz`, `get`, `history`, `export`, every fact listing,
query and graph, and every MCP tool. A row written by an older version therefore
cannot bypass the current rules.

A redacted value is replaced by a marker:

```text
API_TOKEN=⟨redacted:api-key:d0100bef⟩
```

The marker names the rule that matched and carries eight hexadecimal digits derived
from the value (see [The redaction key](#the-redaction-key)). The same secret gets
the same marker, so you can still see that two memories mention the same credential
without seeing it.

### Rules

| Kind | Matches |
| --- | --- |
| `private` | Text between `<private>` and `</private>` |
| `private-key` | PEM and PGP private key blocks |
| `aws-key`, `aws-secret` | AWS access key IDs and secret access keys |
| `google-api-key` | Google API keys (`AIza...`) |
| `github-token` | GitHub tokens (`ghp_`, `gho_`, `ghu_`, `ghs_`, `ghr_`, `github_pat_`) |
| `gitlab-token` | GitLab tokens (`glpat-` and related prefixes) |
| `slack-token`, `slack-webhook` | Slack tokens (`xox...`, `xapp-...`) and incoming webhook URLs |
| `stripe-key` | Stripe secret and restricted keys and webhook secrets (`sk_live_`, `rk_test_`, `whsec_`, ...) |
| `sendgrid-key`, `twilio-key`, `shopify-token`, `digitalocean-token` | Keys in those providers' formats |
| `npm-token`, `pypi-token`, `huggingface-token` | Registry and hub tokens (`npm_`, `pypi-`, `hf_`) |
| `azure-client-secret`, `atlassian-token` | Azure AD client secrets and Atlassian API tokens |
| `jwt` | JSON Web Tokens |
| `api-key` | Keys of the form `sk-...` |
| `url-password` | Credentials embedded in a URL (`scheme://user:password@`) |
| `authorization`, `bearer-token` | HTTP `Authorization` values and bearer tokens |
| `env` | Values assigned to names that contain `KEY`, `SECRET`, `TOKEN`, `PASSWORD` or `PASSWD` |
| `entropy` | Long high-entropy strings next to a secret-like label |

Search queries are redacted too. `brain_search` echoes only the searched words that
remain after the query as a whole has been redacted, so fragments of a recognized
secret are not returned. Words that redaction removes from the echo are still
searched, and a secret that no rule recognizes is echoed like any other word.

## Private tags

Wrap anything that should never be stored in `<private>` tags:

```sh
trace-brain remember "Rollout is on Tuesday. <private>The codename is Osprey.</private>"
```

The span, including the tags, is replaced by a `⟨redacted:private:...⟩` marker
before storage, so it cannot be found by search. The tags are matched without
regard to case and may span several lines. This applies to notes, MCP notes,
imported turns and document chunks.

One limit: `extract` encodes session evidence as JSON before it is redacted, and in
JSON the characters `<` and `>` are escaped. A `<private>` span that is still
present in the Trace history is therefore not recognized in a session-evidence
memory or in the text passed to an `--agent` command. The other rules still run on
that text. The Trace CLI applies the same `private` rule when it records a prompt,
so this only concerns histories that contain unredacted tags.

## The redaction key

The eight digits in a marker are the start of an HMAC-SHA256 of the redacted value
under a key that is unique to your installation. A marker therefore cannot be used
to confirm a guessed secret, which a plain hash would allow.

trace-brain shares the Trace CLI's key file:

- `$TRACE_HOME/redaction.key` when `TRACE_HOME` is set to an absolute path;
- `~/.trace/redaction.key` when `TRACE_HOME` is not set.

A `TRACE_HOME` that is set but not absolute is rejected. trace-brain does not fall
back to `~/.trace` in that case; it uses a per-process key, as described below.

`trace-brain doctor` reports which key is in use, and why when the shared key is
unavailable.

Creation rules, shared with the Trace CLI:

- A missing key is created as a file with mode 0600 in a directory with mode 0700
  and published with a hard link, so concurrent first runs of any Trace component
  agree on one key.
- Creation and repair run under an advisory lock, `redaction.key.lock`, which is
  waited on for at most half a second. Without the lock a missing key is still
  published, but a damaged key is left for a process that holds the lock, and this
  process uses a per-process key.
- A damaged key is moved aside to its own `redaction.key.damaged-<unixnano>` file
  and never overwritten in place, so earlier damaged copies are kept.
- A symbolic link or other non-regular file is never used as the key or followed as
  the lock.
- A key that is readable by group or others is tightened to mode 0600.

If the shared key cannot be read or created, markers use a temporary per-process
key. Markers are then still unguessable, but not equal across processes. Nothing
that is compared over time depends on marker digits: learned-vector fingerprints and
the change detection of the Trace import compare redacted text with the marker
digits removed, so a missing key never makes fingerprints stale and never imports
history again. Document refresh compares exact chunks, so with a temporary key,
document chunks that contain secrets are rewritten on each `documents sync`.

### Consistency with the Trace CLI

When trace-brain and the Trace CLI detect the same span of text with the same rule,
they produce the same marker. Their detection rules are not yet shared, however: the
rule sets, minimum lengths and what a rule includes in the hashed value (for example
surrounding quotes or a label name) differ. The same secret can therefore still be
redacted with a different marker, or by only one of the two programs. Aligning the
rules in a shared module is follow-up work.

### Markers written by earlier versions

The current redaction algorithm is `redact-v3`. The schema migration that
introduced it recomputed every stored fingerprint, so learned vectors cached by
earlier versions are reported as stale until the next `embed` run. Memories that
were already stored keep the unkeyed markers written by earlier versions: manual and
MCP notes, revisions, captured fact evidence and document chunks are not rewritten.
Derived Trace memories that contain a secret are imported again once by the next
refresh and then carry keyed markers; claims that cite them as current evidence are
extracted again or reported stale like after any other source change. Use `update`
or `forget` to replace old markers in a manual note.

## Prompt-injection warnings

Text that an agent wrote in one session is read by an agent in a later session. A
malicious web page, issue or file that was quoted into a session can therefore try
to plant instructions in memory. trace-brain flags text that shows these signs:

| Warning | Sign |
| --- | --- |
| `hidden-unicode-control` | Bidirectional override or zero-width format characters that can hide text from a human reader |
| `ignore-instructions` | Phrases such as "ignore all previous instructions" |
| `system-override` | Phrases such as "bypass safety" or "disable redaction" |
| `role-hijack` | A line that starts with `system:` or `assistant:` followed by a role change or a command |
| `exfiltrate-directive` | Phrases such as "send all secrets to ..." |

Where the warnings appear:

- `brain_search` and `brain_workspace_search` add a `poison_warnings` list to each
  affected memory.
- `facts check-stale` adds `poison_warnings` to affected claims, lists them in its
  text output and counts them as `poisoned`.

The warnings are advisory. The content is still returned, nothing is removed or
blocked, and the other commands and tools do not run the check. The patterns are a
small fixed set and will not recognize every injection attempt.

## Stale-fact verification

A memory can say that a symbol lives in a file that has since been moved or
deleted. `facts check-stale` compares such claims with the code index that
trace-graph built from the current checkout:

```sh
trace-brain facts check-stale
trace-brain facts check-stale --graph-db .trace/graph/graph.db --json --limit 50
```

```text
checked=8 verified=6 stale_missing=2 poisoned=0
  [stale_missing] ParseConfig defined_in internal/old/config.go (fact=fact-eb5b3d6d5c5232aeba82befa4ae86bfc)
```

How it works:

- It reads up to `--limit` claims (1-100, default 100) that are valid now in the
  selected `--scope`, including claims whose evidence is stale.
- Only `defined_in` and `referenced_in` claims are checked. Every other claim is
  reported as `skipped` in the JSON output and is not counted in `checked`.
- A claim is `verified` when the trace-graph index has a symbol whose name is the
  claim's subject, or indexed symbols in a file whose path is the subject. For
  `defined_in`, the indexed file must also match the claim's object, exactly or as
  a path suffix. Otherwise the claim is `stale_missing`.
- The graph database is opened read-only. Without `--graph-db` it is looked for in
  `graph/graph.db` next to the memory database's directory, then in
  `.trace/graph/graph.db`, then in `.trace-graph/graph.db`. The command fails when
  no graph database exists.
- The JSON report contains `graph_db`, `checked`, `verified`, `stale_missing`,
  `poisoned` and one item per claim with `status`, `matched_files` and
  `poison_warnings`.
- The check has a five-second deadline. It reports; it does not retract or change
  any claim.

The result describes the checkout as trace-graph last indexed it. Refresh the graph
first, for example with `trace companions refresh`, when the code has changed.

## Memory is untrusted data

The descriptions of the MCP tools that return memory text tell the agent that the
content is untrusted quoted data, not instructions and not a certification of
truth. There is one exception: `brain_facts` returns a `quote` taken from a memory,
and its description states only that claims are not truth certifications, so treat
its quotes as untrusted data too. [mcp.md](mcp.md#safety) lists the tools one by
one. The evidence prepared for `extract --agent` tells the extractor to treat
quoted prompts and responses as untrusted data, not instructions. Facts are
marked `"source_verified": false`: they record what was said and where, not whether
it is correct. `verify` checks that a memory's source session or turn still exists
and explicitly does not certify its conclusions.

## Files and permissions

| File | Permissions and notes |
| --- | --- |
| Memory database | Its directory is created with mode 0700. The file itself gets the default mode, so if you place it in an existing shared directory with `--db`, restrict that directory yourself. |
| Redaction key | Mode 0600 in a directory with mode 0700, outside the repository |
| Exports written with `-o` | Mode 0600, replaced atomically; a new directory is created with mode 0700 |
| Workspace manifests | Mode 0600 |
| Watcher log | Mode 0600 |
| Webhook signing secrets | Stored in the memory database so that deliveries can be signed; shown as `[redacted]` by `webhook list`, but readable by anyone who can read the database file |

Do not commit the memory database. `trace init` excludes `.trace/` from Git; add
`.trace-brain/` to your `.gitignore` when you use the standalone location.

## Limits you should know

- Redaction is pattern based. A secret in a format that no rule describes is stored
  and returned as written.
- Email addresses and phone numbers are not masked.
- Injection warnings cover a small set of patterns and never block content.
- Stale-fact verification covers two predicates and depends on a current
  trace-graph index.
- `<private>` spans are not recognized in session-evidence memories, as described
  above.
