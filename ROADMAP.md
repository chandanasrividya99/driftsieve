# DriftSieve Roadmap

This roadmap outlines what has shipped and where DriftSieve is headed next. Priorities are shaped by real-world production feedback—if a milestone matters to your team, chime in or open an issue on [GitHub Issues](https://github.com/chandanasrividya99/driftsieve/issues).

---

## Shipped (`v0.1`)

- **Semantic multi-format parser** (`.yaml`, `.yml`, `.json`, `.properties`, multi-document Kubernetes manifests) and **2–N environment differ**.
- **3-signal risk scoring (0–100):**
  1. Built-in risk priors & semantic heuristics (outliers, weakened security controls, large magnitude shifts, missing downstream limits).
  2. Git history learning via `os/exec` (`git log` / `git show`) for historical variance ratios, reverts/rollbacks/hotfixes, and 48h rapid churn.
  3. Static config-to-code Blast Radius scanning (`--code-root`) across `.go`, `.py`, `.js`, `.ts`, `.java`, `.yaml`, `.yml`, and `.tf`.
- **Table, Markdown, and JSON reports**, `--fail-on-risk` CI gating, and a drop-in sticky-comment **GitHub Action** (`action.yml`).

---

## Near-Term (`v0.2`)

Focused on broader config ecosystems, custom team policies, and frictionless installation:

- **`--branches` mode:** Compare environment configurations across git branches or refs directly (e.g., `driftsieve diff --branches dev staging main --path config/`) without requiring separate directories per environment.
- **Additional config parsers:** First-class support for `.env`, `.toml`, and Terraform `.tfvars` files in `internal/parser`.
- **`.driftsieve.yaml` policy file:** Repo-level configuration for:
  - Explicit ignore/allowlist key globs (e.g., always treat `metadata.annotations.*` as expected).
  - Custom key risk prior overrides and per-environment fail thresholds.
  - Default `--code-root` paths and custom service boundary mappings.
- **GoReleaser & Homebrew distribution:** Automated cross-platform binaries (macOS/Linux/Windows), checksums, GitHub Releases, and a Homebrew tap (`brew install driftsieve`) alongside `go install`.

---

## Longer-Term (`v1.0`)

Focused on closed-loop incident intelligence and AI-native developer workflows:

- **GitHub Deployments & Argo CD rollback hooks:** Correlate config diffs with real deployment outcomes and automated rollbacks from GitHub Deployments API and Argo CD sync history, enriching risk scores beyond git commit messages.
- **Opt-in `driftsieve mcp` server mode:** Expose DriftSieve's diffing, historical variance lookup, and blast-radius graph over the Model Context Protocol (MCP) so coding agents and IDE assistants can check config drift risk before proposing changes.
- **Opt-in `--ai-summary` for High/Critical diffs:** Generate concise, PR-ready impact summaries and remediation suggestions for `HIGH` and `CRITICAL` findings using a user-supplied LLM endpoint/API key (strictly opt-in; core scoring remains 100% deterministic, local, and offline).

---

## How to Get Involved

Want to help build one of these milestones? Check out [CONTRIBUTING.md](CONTRIBUTING.md) and browse open [`good first issue`](https://github.com/chandanasrividya99/driftsieve/issues?q=is%3Aissue+is%3Aopen+label%3A%22good+first+issue%22) tickets!
