# Contributing to trace-brain

Thank you for helping to improve trace-brain. This page lists what you need to
build the project and the checks a change must pass.

## Before you start

- For a bug, open an issue with the output of `trace-brain version`, your operating
  system, the command you ran and what happened. Remove secrets and private text
  from anything you paste.
- For a larger change, open an issue first so that the approach can be discussed
  before you write the code.
- Do not report vulnerabilities in public issues. Follow [SECURITY.md](SECURITY.md).

## Build

You need a Go toolchain. `go.mod` requires Go 1.26 and selects the Go 1.27.5
toolchain, which the `go` command downloads automatically when your installed
version is older. trace-brain is pure Go, so no C compiler is needed.

```sh
git clone https://github.com/UseTrace-SI/trace-brain.git
cd trace-brain
go build -o trace-brain ./cmd/trace-brain
./trace-brain version
```

macOS and Linux are supported; Windows is a preview with published archives and
runs the full test suite in CI. To try a build together with the Trace CLI and
trace-graph, clone the three repositories next to one another and run
`make companions` in `trace-cli`.

## Checks

CI (`.github/workflows/ci.yml`) runs the following on GitHub-hosted Linux, macOS
and Windows runners with Go 1.27.5, for pushes, pull requests and manual runs, plus
cross-compilation and `go vet` for Windows, macOS and Linux targets. The workflow
has read-only access to the repository. Run the same commands before you open a
pull request.

```sh
# Format and module tidiness
gofmt -l .
go mod tidy -diff

# Dependency vulnerability scan
GOTOOLCHAIN=local go install golang.org/x/vuln/cmd/govulncheck@v1.9.0
govulncheck ./...

# Pure Go build
CGO_ENABLED=0 go build ./...

# Vet and static analysis
go vet ./...
GOTOOLCHAIN=local go install honnef.co/go/tools/cmd/staticcheck@v0.8.2
staticcheck ./...

# Tests, including the absolute performance budgets
go test -count=1 -timeout=5m ./...

# Tests with the race detector
go test -race -count=1 -timeout=5m ./...

# The regression cases, repeated 100 times
go test -race -count=100 -run 'TestRegression|TestCompanion' -timeout=30m ./...
```

Notes:

- The run without the race detector also enforces absolute performance budgets.
  Under the race detector those budgets are skipped and liveness waits are scaled.
  On a busy machine, limit parallelism (`go test -p 4 ...`) and run a
  timing-sensitive package again on its own (`go test -p 1 -count=1 ./internal/cli`)
  before you conclude that a test is broken.
- Tests need no Ollama service; the model protocol is tested against local test
  servers.
- The quality regression tests cover older relevant evidence outranking recent weak
  matches, changed extraction inputs, output redaction and cleanup after a source
  was deleted. Keep them passing when you touch ranking or import code.

## Guidelines

- **Keep it local.** trace-brain must not gain a network call that the user did not
  configure. Model endpoints stay restricted to loopback addresses.
- **Redact first.** Text must pass through `internal/redact` before it is stored
  and again before it is printed or returned. Add a test for every new read or
  write path.
- **Bound everything.** New commands and tools need explicit limits for input
  size, result size and time, like the existing ones.
- **Do not weaken checks to make a test pass.** Fix the cause, or explain in the
  pull request why the check was wrong.
- **Update the documentation.** A change to a command, flag, MCP tool, limit or
  output format must update the matching page under `docs/` and, when users would
  notice it, `CHANGELOG.md`. Verify what you write against `--help` output and the
  code.
- **Schema changes** are made by adding a numbered migration in
  `internal/store/store.go`, so that existing databases upgrade in place.

## Commits and pull requests

- Write short, imperative commit subjects with a type or package prefix, as the
  history does, for example `fix(store): ...`, `feat(cli): ...` or `docs: ...`.
- Turn on the Git hooks once per clone with `git config core.hooksPath .githooks`.
  They check formatting and private keys before a commit, and lint before a
  push. AI tools are not credited as co-authors: the hooks remove such lines
  and CI refuses them.
- Keep a pull request to one topic, describe what changed and how you verified it,
  and include the commands you ran.
- Contributions are accepted under the project's [Apache-2.0](LICENSE) license, as
  section 5 of that license describes.

## Project layout

| Path | Contents |
| --- | --- |
| `cmd/trace-brain` | The program entry point |
| `internal/cli` | Commands, flags and output |
| `internal/mcp` | The MCP server and its tools |
| `internal/store` | Database schema, migrations, search, facts, documents, webhooks |
| `internal/extract` | Fact extraction rules and the learned-extraction protocol |
| `internal/semantic` | Learned embeddings: the Ollama client, vector scoring and hybrid ranking |
| `internal/embed` | The offline hashed-word ranker |
| `internal/documents` | DOCX, PDF, XLSX and PPTX text extraction |
| `internal/redact` | Redaction rules, the marker key and injection detection |
| `internal/workspace` | Search across several databases |
| `docs` | Reference documentation |
