# morning — Agent Notes

Repository guide for contributors and coding agents working on `github.com/vibeidle/morning`. External contributions go through GitHub Issues; this repository does not accept external pull requests.

## Repository overview
- Single Go 1.27 binary with embedded React/TypeScript console (`web/src`); desktop shell in `internal/desktop`; public libraries in `pkg/`.
- Supported databases: SQLite and PostgreSQL 18.
- Authoritative contracts live in code, `docs/ui/form-spec.md` (enforced by `web/src/components/settings/settings-page-layout.tsx` and `web/src/components/ui/design-contract.test.tsx`), `internal/morning/docs/openapi.json`, `web/src/lib/schema.d.ts`, `.golangci.yml`, `web/eslint.config.cjs`, `tools/nativecheck`, and `scripts/test-runner`.

## Public compatibility boundaries (v0.x)
- **Channel protocol v1 (`docs/channel/openapi.json`, `pkg/channel`) and plugin manifest / Release Manifest v1 specs (`docs/plugins/`)**: evolve backward-compatibly; record any contract change in the PR description and Release Notes.
- **Embedded HTTP API (`/api/v1`), CLI flags, and `internal/`**: pre-1.0 (`0.x`) and subject to iteration; regenerate OpenAPI and Web API types whenever HTTP routes or DTOs change.

## Commands & local checks
- Required local tools: `golangci-lint 2.15.0`, `staticcheck`, `goimports`, `rg`, and Docker Compose v2.
- Format Go & regenerate Swagger/OpenAPI: `bash scripts/fmt.sh` (or `bash scripts/swagger-gen.sh`).
- Regenerate Web API types: `cd web && npm run api:types`.
- Static checks (linters, contracts, docs parity, OpenAPI/Web type checks): `bash scripts/check.sh --static-only`.
- Inner loop (<15s on directly touched Go packages and Web files): `bash scripts/test.sh quick [base]`.
- Targeted tests: `bash scripts/test.sh dev main [--postgres] [--race]` (Go) and `bash scripts/web-check.sh [--test-only|--build-only]` (Web).
- Fast Tier 1 local PR gate (parallel lanes, <=2 min target): `bash scripts/test.sh pr origin/main [--race]`.
- Opt-in database scale/perf suite: `bash scripts/test.sh load [--postgres]`.
- Full Tier 2 candidate checks: `bash scripts/test.sh candidate origin/main --race` (and `bash scripts/release-selftest.sh` for release scripts).
- Pre-tag local release verification (parallel lanes, ~4 min target; opt-in `--with-load` for scale checks also covered nightly in `.github/workflows/full.yml`; single-step same-SHA solo retry auditable in `.local/release-receipts/<short-sha>.txt`, disable with `--no-retry`): `bash scripts/release-verify.sh`. Before tagging a release, the release owner must run `bash scripts/release-verify.sh` on that commit and retain the receipt.
- PG 18 test container: `bash scripts/testenv.sh up`, `eval "$(bash scripts/testenv.sh env)"`, `bash scripts/testenv.sh down` (never manual `docker run`).

## Hygiene & authorization
- Synthetic fixtures only; never call real LLMs, external networks, real accounts, or real `HOME`. Do not skip tests.
- Keep large-dataset / scale benchmarks behind `MORNING_TEST_DATABASE_LOAD=1` (`bash scripts/test.sh load [--postgres]`), never in default `unit`/`integration` suites.
- Never use tight wall-clock timing assertions (`<=1s` success waits or sub-10ms polling); local non-race runs enforce hard per-test budgets to catch slow-test regressions early.
- Keep private notes in `.local/`; never commit credentials, private hosts, or real chat content.
- Add AGPLv3-compatible dependencies only on first real use.
- Never push, tag a release, deploy, or touch real data without explicit authorization.
- Any change to persisted tables, columns, or indexes, or any startup step that rewrites or deletes existing rows, must bump `schema.CurrentVersion` and append a revision; never edit a revision already on `main`.
