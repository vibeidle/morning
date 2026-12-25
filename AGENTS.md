# morning — Agent Notes

Repository guide for contributors and coding agents working on `github.com/vibeidle/morning`. External contributions go through GitHub Issues; this repository does not accept external pull requests.

## Repository overview
- Single Go 1.27 binary with embedded React/TypeScript console (`web/src`); desktop shell in `internal/desktop`; public libraries in `pkg/`.
- Supported databases: SQLite and PostgreSQL 18.
- Authoritative contracts live in code, `docs/ui/form-spec.md`, `internal/morning/docs/openapi.json`, `web/src/lib/schema.d.ts`, `.golangci.yml`, `web/eslint.config.cjs`, `tools/nativecheck`, and `scripts/test-runner`.

## Public compatibility boundaries (v0.x)
- **Channel protocol v1 (`docs/channel/openapi.json`, `pkg/channel`) and plugin manifest / Release Manifest v1 specs (`docs/plugins/`)**: evolve backward-compatibly; record any contract change in `CHANGELOG.md`.
- **Embedded HTTP API (`/api/v1`), CLI flags, and `internal/`**: pre-1.0 (`0.x`) and subject to iteration; regenerate OpenAPI and Web API types whenever HTTP routes or DTOs change.

## Commands & local checks
- Format Go & regenerate Swagger/OpenAPI: `bash scripts/fmt.sh` (or `bash scripts/swagger-gen.sh`).
- Regenerate Web API types: `cd web && npm run api:types`.
- Static checks (linters, contracts, docs parity, OpenAPI/Web type checks): `bash scripts/check.sh --static-only`.
- Targeted tests: `bash scripts/test.sh dev main [--postgres] [--race]` (Go) and `bash scripts/web-check.sh` (Web).
- Full candidate checks: `bash scripts/test.sh candidate` (and `bash scripts/release-selftest.sh` for release scripts).
- PG 18 test container: `bash scripts/testenv.sh up`, `eval "$(bash scripts/testenv.sh env)"`, `bash scripts/testenv.sh down` (never manual `docker run`).

## Hygiene & authorization
- Synthetic fixtures only; never call real LLMs, external networks, real accounts, or real `HOME`. Do not skip tests.
- Keep private notes in `.local/`; never commit credentials, private hosts, or real chat content.
- Add AGPLv3-compatible dependencies only on first real use.
- Never push, tag a release, deploy, or touch real data without explicit authorization.
