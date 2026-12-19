# Contributing to DriftSieve

Thanks for your interest in contributing to DriftSieve! Whether you're adding a new config parser, sharpening a risk heuristic, improving the GitHub Action, or fixing a doc typo, contributions of all sizes are welcome.

---

## Quickstart Setup

### Prerequisites
- Go (matching the version in `go.mod`)
- `git` (used by `internal/learner` and its tests)

### Clone, Test & Run Locally

```bash
git clone https://github.com/chandanasrividya99/driftsieve.git
cd driftsieve

# Run all unit tests with the race detector
go test -v -race ./...

# Run static checks
go vet ./...

# Run the CLI against the included sample environments & mock services
go run ./cmd/driftsieve diff \
  testdata/envs/dev testdata/envs/staging testdata/envs/prod \
  --code-root testdata/services \
  --format md
```

---

## Package Architecture

DriftSieve is organized into small, focused internal packages with minimal external dependencies (`cobra`, `yaml.v3`, and the Go standard library):

```text
cmd/driftsieve/     Cobra CLI entrypoint (`driftsieve diff`, flags, exit codes)
internal/parser/    Loads & flattens .yaml, .yml, .json, .properties into canonical key -> value maps
internal/differ/    Computes semantic diffs (added/removed/changed) across 2-N environments
internal/learner/   Mines git history via os/exec (`git log`, `git show`) for variance ratios & churn
internal/graph/     Scans `--code-root` source trees to compute static config-to-code Blast Radius
internal/scorer/    Combines priors + git history + blast radius into a 0-100 risk score & reason
internal/report/    Renders terminal table, GitHub PR Markdown, and JSON reports
testdata/           Sample environment configs (`envs/`) and polyglot mock services (`services/`)
action.yml          Composite GitHub Action with sticky PR commenting
```

Data flows linearly through the pipeline:

```text
parser -> differ -> (learner + graph) -> scorer -> report
```

---

## Coding & Testing Conventions

- **Idiomatic Go:** Prefer small, focused functions, clear names, and explicit error wrapping (`fmt.Errorf("...: %w", err)`).
- **Minimal dependencies:** Stick to the Go standard library unless a dependency is clearly justified (never add heavy git libraries—`internal/learner` shells out to `git` via `os/exec`).
- **No hardcoded repo paths:** Any command invoking `git` or scanning files must accept explicit directory paths so packages remain testable in isolation.
- **Table-driven unit tests:** Every package in `internal/` and `cmd/` should have table-driven `*_test.go` tests covering both happy paths and edge cases. For git-dependent tests, create isolated repos inside `t.TempDir()`.
- **Pre-PR checks:** Always run both commands before opening a pull request:

```bash
go test -v -race ./...
go vet ./...
```

---

## Picking Up a `good first issue`

1. Browse open [`good first issue`](https://github.com/chandanasrividya99/driftsieve/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22) tickets (or check [ROADMAP.md](ROADMAP.md) for upcoming milestones).
2. Comment on the issue to let maintainers know you're picking it up and ask any clarifying questions about scope or design.
3. Fork the repository and create a short-lived feature branch from `main` (e.g., `feat/env-parser` or `fix/properties-escape`).
4. Implement your change along with table-driven unit tests.
5. Run `go test -v -race ./...` and `go vet ./...`, then open a PR referencing the issue (`Closes #<issue-number>`).

### PR Checklist
- [ ] Code follows project conventions and keeps dependencies minimal
- [ ] Table-driven unit tests added or updated
- [ ] `go test -v -race ./...` and `go vet ./...` pass cleanly
- [ ] `README.md` or `action.yml` updated if CLI flags or Action inputs changed
