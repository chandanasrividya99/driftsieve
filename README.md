# DriftSieve

[![CI](https://img.shields.io/github/actions/workflow/status/chandanasrividya99/driftsieve/ci.yml?branch=main&label=CI)](https://github.com/chandanasrividya99/driftsieve/actions/workflows/ci.yml)
[![Latest Release](https://img.shields.io/github/v/release/chandanasrividya99/driftsieve?sort=semver)](https://github.com/chandanasrividya99/driftsieve/releases/latest)
[![Go Version](https://img.shields.io/github/go-mod/go-version/chandanasrividya99/driftsieve)](https://github.com/chandanasrividya99/driftsieve/blob/main/go.mod)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)
[![GitHub Marketplace](https://img.shields.io/badge/GitHub%20Marketplace-DriftSieve-2088FF?logo=github-actions&logoColor=white)](https://github.com/marketplace/actions/driftsieve)

> **Argo CD / `helm diff` tell you what changed; DriftSieve tells you whether it matters—and lets you write unit & mutation tests for your configs.**

<p align="center">
  <img src="docs/images/pr-comment.png" alt="DriftSieve PR Comment" width="500">
</p>

### Try it in 10 seconds

```bash
brew install chandanasrividya99/tap/driftsieve # or: go install github.com/chandanasrividya99/driftsieve/cmd/driftsieve@latest
git clone https://github.com/chandanasrividya99/driftsieve.git && cd driftsieve
driftsieve diff testdata/envs/dev testdata/envs/staging testdata/envs/prod --code-root testdata/services
```

DriftSieve is a lightweight Go CLI and drop-in GitHub Action for `.yaml`, `.yml`, `.json`, `.properties`, `.toml`, and `.env`/`.env.*` configs across 2–N environment directories or Git branches:

- **Drift Risk Scoring (`driftsieve diff`):** Separates expected environment variance from accidental drift with a 0–100 risk score powered by priors, git history, and static code blast radius.
- **Declarative Cross-Env Testing (`driftsieve test`):** Assert unit-aware bounds (`500ms`, `512Mi`, `1Gi`), cross-env uniqueness/equality, env-relative invariants, and `implies` rules in YAML.
- **Starter Rule Inference (`driftsieve infer`):** Auto-generate a passing `.driftsieve-tests.yaml` baseline directly from your existing environment configs.
- **Config Mutation Testing (`driftsieve mutate`):** Inject targeted config bugs (flipped booleans, zeroed/10x limits, deleted keys, dev-copied-to-prod) to measure your test suite's **Mutation Score (%)**.

---

## Why DriftSieve?

Every real production stack has legitimate per-environment differences (`replicas`, `api.baseUrl`, `db.host`, `logging.level`, `metadata.namespace`). Traditional text and manifest diff tools bury dangerous misconfigurations (`db.pool.maxSize: 3`, `http.timeout: 60s`, `security.tls.enabled: false`, or a missing `resources.limits.memory`) inside walls of expected noise.

DriftSieve filters that noise out by combining **built-in risk priors**, **your repo's git history**, and **static config-to-code blast radius** — surfacing the highest-risk drift first right in your terminal or pull request.

---

## Install & CLI Quickstart

### Install

**Homebrew (macOS / Linux):**

```bash
brew install chandanasrividya99/tap/driftsieve
```

**Go:**

```bash
go install github.com/chandanasrividya99/driftsieve/cmd/driftsieve@latest
```

Or build from source:

```bash
git clone https://github.com/chandanasrividya99/driftsieve.git
cd driftsieve
go build -o driftsieve ./cmd/driftsieve
```

### Quickstart

Compare 2–N environment directories (terminal table output by default):

```bash
driftsieve diff testdata/envs/dev testdata/envs/staging testdata/envs/prod
```

Compare 2–N Git branches directly without checking them out or touching your working tree:

```bash
driftsieve diff --branches dev,staging,prod --path config/ --code-root services
```

Include static config-to-code Blast Radius scanning and emit a GitHub PR Markdown report:

```bash
driftsieve diff \
  testdata/envs/dev testdata/envs/staging testdata/envs/prod \
  --code-root testdata/services \
  --format md
```

Gate CI on a risk threshold (exits with status `2` after printing the report if max risk `>= threshold`):

```bash
driftsieve diff envs/dev envs/staging envs/prod \
  --code-root services \
  --fail-on-risk 70 \
  --format json
```

### CLI Flags (`driftsieve diff`)

| Flag | Default | Description |
| --- | --- | --- |
| `--branches` | none | Comma-separated list of 2–N git branches to compare without checking them out |
| `--path` | repo root | Optional subdirectory inside each branch to compare (only valid with `--branches`) |
| `-f, --format` | `table` | Output format: `table`, `md`, or `json` |
| `--fail-on-risk` | disabled | Exit with code `2` if any diff has risk score `>= threshold` (`0–100`) |
| `--history-limit` | `100` | Max git commits touching target directories to mine for historical variance & churn |
| `--no-git` | `false` | Disable git history mining and score with built-in priors (+ blast radius if configured) |
| `--code-root` | none | Source code root directory to scan for config references (repeatable) |

---

## Declarative Cross-Env Testing (`test`, `infer`, `mutate`)

Define unit-aware, cross-environment invariants in `.driftsieve-tests.yaml` (supports `==`, `!=`, `<`, `<=`, `>`, `>=`, `between`, `exists`, `not exists`, `implies`, `unique(...) across envs`, `same(...) across envs`, and env-relative keys like `staging.<key>`):

```yaml
version: 1
rules:
  - name: unique database hosts across environments
    assert: unique(db.host) across envs

  - name: HTTP timeout stays within safe latency bounds
    assert: http.timeout between 500ms and 10s

  - name: prod scales at least as high as staging
    where: env == "prod"
    assert: doc[0].spec.replicas >= staging.doc[0].spec.replicas

  - name: TLS enabled implies idle timeout is configured
    assert: security.tls.enabled implies db.pool.idleTimeout exists
```

Run tests, infer a starter rule file, or mutation-test your assertions against the sample environments:

```bash
# Run declarative cross-env config tests (defaults to --rules .driftsieve-tests.yaml)
driftsieve test testdata/envs/dev testdata/envs/staging testdata/envs/prod --rules .driftsieve-tests.yaml

# Auto-generate starter YAML rules from existing environment configs
driftsieve infer testdata/envs/dev testdata/envs/staging testdata/envs/prod --out .driftsieve-tests.yaml

# Mutation-test your rules and fail if Mutation Score < 70%
driftsieve mutate testdata/envs/dev testdata/envs/staging testdata/envs/prod --rules .driftsieve-tests.yaml --min-score 70
```

---

## Drop-in GitHub Action

Add DriftSieve to any pull request workflow to post (and update in-place via a sticky `<!-- driftsieve-report -->` comment) a risk-scored drift report:

```yaml
name: Config Drift Check

on:
  pull_request:

permissions:
  contents: read
  pull-requests: write

jobs:
  driftsieve:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v4
        with:
          fetch-depth: 0 # enables git history learning

      - uses: chandanasrividya99/driftsieve@main
        with:
          dirs: envs/dev envs/staging envs/prod
          # Or compare git branches instead of directories:
          # branches: dev,staging,prod
          # path: config
          code-root: services
          format: md
          fail-on-risk: '70'
          history-limit: '100'
          comment: 'true'
```

Even when `fail-on-risk` triggers, the action posts or updates the sticky PR comment first and then fails the check with exit code `2`.

---

## Example PR Comment Output

Running:

```bash
driftsieve diff testdata/envs/dev testdata/envs/staging testdata/envs/prod \
  --code-root testdata/services --format md
```

produces:

> ## DriftSieve Configuration Drift Report
>
> **Environments:** `dev`, `staging`, `prod` | **Diffs:** 10 | **Max Risk:** `100/100` | **Severity:** 4 Critical, 0 High, 0 Medium, 6 Low
>
> | Risk | Class | File | Key | Type | dev | staging | prod | Blast Radius | Reason |
> | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
> | **100** (CRITICAL) | `ACCIDENTAL_DRIFT` | `config/app.json` | `http.timeout` | `changed` | `5s` | `5s` | `60s` | 2 services (api, worker) | timeout/resilience key (timeout); diverges only in prod; large magnitude change; referenced by 2 services (api, worker) |
> | **100** (CRITICAL) | `ACCIDENTAL_DRIFT` | `config/app.json` | `security.tls.enabled` | `changed` | `true` | `true` | `false` | 2 services (api, billing) | security/TLS/auth key (tls); diverges only in prod; security control weakened; referenced by 2 services (api, billing) |
> | **100** (CRITICAL) | `ACCIDENTAL_DRIFT` | `config/database.properties` | `db.pool.maxSize` | `changed` | `25` | `25` | `3` | 3 services (api, billing, worker) | connection/pool sizing key (pool); diverges only in prod; large magnitude change; referenced by 3 services (api, billing, worker) |
> | **95** (CRITICAL) | `ACCIDENTAL_DRIFT` | `k8s/deployment.yaml` | `doc[0].spec.template.spec.containers[0].resources.limits.memory` | `removed` | `512Mi` | `512Mi` | _missing_ | — | resource limit key (limits); diverges only in prod; missing in downstream environment |
> | **15** (LOW) | `EXPECTED` | `k8s/deployment.yaml` | `doc[0].spec.replicas` | `changed` | `1` | `2` | `5` | — | expected environment variance (scaling) (replicas) |
> | **13** (LOW) | `EXPECTED` | `config/app.json` | `api.baseUrl` | `changed` | `https://dev.api.acme.internal` | `https://staging.api.acme.internal` | `https://api.acme.internal` | 1 service (api) | expected environment variance (endpoint/host) (url); referenced by 1 service (api) |
> | **13** (LOW) | `EXPECTED` | `config/app.json` | `logging.level` | `changed` | `debug` | `info` | `warn` | 2 services (api, worker) | expected environment variance (environment metadata) (log.level); referenced by 2 services (api, worker) |
> | **13** (LOW) | `EXPECTED` | `config/database.properties` | `db.host` | `changed` | `dev-db.acme.internal` | `staging-db.acme.internal` | `prod-db.acme.internal` | 1 service (billing) | expected environment variance (endpoint/host) (host); referenced by 1 service (billing) |
> | **10** (LOW) | `EXPECTED` | `k8s/deployment.yaml` | `doc[0].metadata.namespace` | `changed` | `checkout-dev` | `checkout-staging` | `checkout-prod` | — | expected environment variance (environment metadata) (namespace) |
> | **10** (LOW) | `EXPECTED` | `k8s/deployment.yaml` | `doc[1].metadata.namespace` | `changed` | `checkout-dev` | `checkout-staging` | `checkout-prod` | — | expected environment variance (environment metadata) (namespace) |
>
> <details>
> <summary>Blast Radius Details (affected code files)</summary>
>
> - `http.timeout` (2 services (api, worker)): `api/client.go`, `api/server.go`, `worker/consumer.py`
> - `security.tls.enabled` (2 services (api, billing)): `api/server.go`, `billing/SecuritySettings.java`
> - `db.pool.maxSize` (3 services (api, billing, worker)): `api/server.go`, `billing/database.ts`, `worker/consumer.py`, `worker/pool.py`
> - `api.baseUrl` (1 service (api)): `api/server.go`
> - `logging.level` (2 services (api, worker)): `api/server.go`, `worker/consumer.py`
> - `db.host` (1 service (billing)): `billing/database.ts`
>
> </details>

---

## How 3-Signal Risk Scoring Works

Every semantic difference receives a **0–100 score** (`LOW < 25`, `MEDIUM 25–49`, `HIGH 50–74`, `CRITICAL >= 75`) and an explicit explanation built from three independent signals:

### 1. Built-in Risk Priors + Semantic Heuristics (`internal/scorer`)
- **Key sensitivity priors:** Tokenizes keys (including camelCase, snake_case, dot-paths, and Kubernetes paths) into risk tiers — high-risk security/TLS/credential keys (`tls`, `auth`, `secret`, `token`), reliability/sizing keys (`timeout`, `pool`, `maxSize`, `limits`, `memory`, `cpu`, `retry`), operational keys (`cache`, `ttl`, `debug`), and low-risk expected variance keys (`replicas`, `url`, `host`, `namespace`, `logging.level`).
- **Semantic value checks:** Detects single-environment outliers across 3+ environments (especially in `prod`), weakened security controls (`tls.enabled: true -> false`), debug flags enabled in prod, missing downstream high-risk keys, and `>= 5x` or zeroed numeric changes.

### 2. Git History Learning (`internal/learner`)
- Walks up to `--history-limit` commits touching the compared environment directories using standard `git log` / `git show` (zero external git libraries) and degrades gracefully if outside a git repo or in a shallow clone.
- **Historical variance ratio:** Computes how often each key differed across environments in sampled commits:
  - High historical variance (`>= 70%`) → classified `EXPECTED` (**0.45×** risk multiplier)
  - Low historical variance (`<= 25%`) → classified `ACCIDENTAL_DRIFT` (**1.30×** risk multiplier)
  - Intermediate variance → classified `SUSPICIOUS` (**1.00×**)
- **Churn & incident boosts:** Adds risk and explicit evidence when a key was modified in commits matching `revert`/`rollback`/`hotfix` or edited repeatedly within 48 hours (e.g., `historically identical across envs (0/12 commits); touched in 2 reverts`).

### 3. Static Config-to-Code Blast Radius (`internal/graph`)
- When `--code-root` is provided, statically scans `.go`, `.py`, `.js`, `.ts`, `.java`, `.yaml`, `.yml`, and `.tf` files (skipping `.git`, `node_modules`, `vendor`, and the compared config directories).
- Matches drifted keys across naming conventions: exact dot-path (`db.pool.maxSize`), env-var forms (`DB_POOL_MAX_SIZE`, `DB_POOL_MAXSIZE`), snake_case (`db_pool_max_size`), and unambiguous leaf identifiers.
- Groups matches by service and file path, computes a normalized `FanOutScore`, boosts risk when a drifted key spans multiple services, and cites the affected services and files directly in the report.

---

## Development

```bash
go test -v -race ./...
go vet ./...
```

## Roadmap & Contributing

- See [ROADMAP.md](ROADMAP.md) for upcoming `v0.2` and `v1.0` milestones (`--branches` mode, `.env`/`.toml`/`.tfvars` parsers, `.driftsieve.yaml` policies, MCP server mode, and more).
- Read [CONTRIBUTING.md](CONTRIBUTING.md) for local setup, package architecture, and testing conventions.
- Browse open tickets or report bugs on [GitHub Issues](https://github.com/chandanasrividya99/driftsieve/issues).

## License

See [LICENSE](LICENSE).
