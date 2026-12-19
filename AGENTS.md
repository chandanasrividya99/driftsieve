# Project: DriftSieve

## Overview
DriftSieve is a Go CLI and GitHub Action that compares configuration files (YAML, JSON, `.properties`) across 2–N environments (directories or git branches), separates **expected environment variance** from **accidental drift**, and assigns a **0–100 risk score** to every difference.

## Architecture
- `cmd/driftsieve/main.go`: Cobra CLI entrypoint (`driftsieve diff <env1> <env2> [envN...]`).
- `internal/parser/`: Parses YAML, JSON, and `.properties` into flattened canonical key-value maps (e.g., `spec.template.spec.containers[0].resources.limits.memory`). Handles multi-document YAML.
- `internal/differ/`: Computes semantic diffs across 2–N environment maps (added, removed, changed keys) independent of formatting or key order.
- `internal/learner/`: Mines `git log` via `os/exec` (no heavy git libs) to calculate how frequently each key historically differs across environments. Classifies diffs as `EXPECTED`, `SUSPICIOUS`, or `ACCIDENTAL_DRIFT`.
- `internal/scorer/`: Computes a 0–100 risk score per diff combining:
  1. Built-in key risk priors (e.g., `timeout`, `pool`, `limit`, `tls`, `auth`, `retry`, `secret`, `memory`, `cpu`).
  2. Git history signals (reverts matching `Revert` / `hotfix`, rapid follow-up edits within 48h).
  3. Classification multiplier (`EXPECTED` down-weights risk; `ACCIDENTAL_DRIFT` amplifies it).
- `internal/report/`: Renders both a clean terminal table and a GitHub PR Markdown report (`--format md|table|json`).

## Engineering Rules
- Use standard Go idioms, small focused functions, and explicit error wrapping (`fmt.Errorf("...: %w", err)`).
- Keep dependencies minimal (`cobra`, `yaml.v3`, standard library).
- Always write table-driven unit tests (`*_test.go`) for every package in `internal/`.
- Run `go test ./...` and `go vet ./...` before marking any task complete.
- Never hardcode repo paths; all git commands must accept a working directory.
