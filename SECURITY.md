# Security Policy

## Reporting a vulnerability

Please do **not** open a public GitHub issue for a security vulnerability.

Report it privately through GitHub Security Advisories on this repository: open the
**Security** tab of
[UseTrace-SI/trace-brain](https://github.com/UseTrace-SI/trace-brain/security) and
choose **Report a vulnerability**. If the problem is in the Trace CLI or in
trace-graph, report it on that repository instead.

Include:

- the output of `trace-brain version` and your operating system;
- reproduction steps, ideally with a minimal memory database or input file;
- what you expected and what happened;
- the impact you see, for example which data is exposed or changed.

Remove real secrets and private text from your report. A redaction marker such as
`⟨redacted:api-key:d0100bef⟩` is safe to share.

## What is in scope

trace-brain is a local program that stores text from agent sessions. Reports about
the following are especially welcome:

- a secret in a format the redaction rules claim to cover that is stored or
  returned unredacted, or a read path that returns stored text without redaction;
- a document scan that reads a symlink, a protected path or a file outside the
  selected directory;
- a model endpoint outside the loopback interface being accepted, or a redirect
  being followed;
- a webhook being delivered to a private, link-local or otherwise blocked address;
- an MCP tool that is marked read-only changing the database, or a tool reaching a
  database that the person who started the server did not select;
- a crafted DOCX, XLSX, PPTX or PDF file, Trace history or memory database that
  crashes trace-brain or makes it exceed its documented limits;
- redaction key handling that follows a symlink, loosens file permissions or lets
  two processes disagree on the key.

## Security model in brief

- The memory database, the redaction key and all processing are local. trace-brain
  connects to the network only for an Ollama service on a loopback address and for
  webhooks, both of which the user configures.
- Secrets and `<private>` spans are replaced by keyed markers before storage and
  again on every read. Redaction is pattern based and cannot recognize every
  secret.
- Memory content is handed to agents as untrusted quoted data. Suspicious text is
  flagged, not removed.
- Anyone who can read the memory database file can read its redacted content.
  Webhook registrations and signing secrets are stored separately outside the
  repository in `$XDG_CONFIG_HOME/trace-brain/webhooks.json` (mode `0600`), so
  copied or shared databases carry none. Protect both the database file and the
  webhook registry like the repository they describe.

The details, including the known limits, are in [docs/privacy.md](docs/privacy.md).
