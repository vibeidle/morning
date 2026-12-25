# Third-Party Notices & Runtime Compatibility

morning is distributed under AGPLv3. All embedded runtime assets and direct dependencies are compatible with AGPLv3.

## Built-in Plugin View JSX Runtime (`internal/base/pluginview/jsx_runtime.js`)

- **License**: MIT-compatible (self-contained implementation shipped in-tree with zero external npm network resolution).
- **API Compatibility**: Implements a lightweight subset compatible with `preact`, `preact/hooks`, `preact/jsx-runtime`, `react`, and `react-dom/client` so plugin `.ts`/`.tsx` views run without an external bundler or `node_modules` tree.
- **Inspiration**: Public API surface modeled after Preact (MIT License, Copyright (c) 2015-present Jason Miller) and React (MIT License, Copyright (c) Meta Platforms, Inc. and affiliates).

## Embedded Third-Party Assets Index

| Embedded Asset | Upstream Project & Baseline | License | Local Notice / Metadata |
| --- | --- | --- | --- |
| `internal/base/scalar/scalar.js` | `@scalar/api-reference@1.69.2` | MIT | [scalar.LICENSE](../internal/base/scalar/scalar.LICENSE), [distribution.json](../internal/base/scalar/distribution.json) |
| `internal/morning/lexical/data/s_1.txt.gz` | `go-ego/gse@v1.3.1` (includes `jieba` dict attribution) | Apache-2.0 | [NOTICE](../internal/morning/lexical/data/NOTICE), [LICENSE](../internal/morning/lexical/data/LICENSE) |
| `internal/base/pluginview/kit.js` (`morning-kit`) | `lucide-react@1.52.0` (portions Feather Icons), `marked@18.4.0` (portions Markdown) | ISC / MIT / BSD-3-Clause | [web/src/kit/THIRD_PARTY.md](../web/src/kit/THIRD_PARTY.md) |
| `web/src/components/brand-marks.ts` | `simple-icons` (CC0-1.0), `@lobehub/icons-static-svg` (MIT), `@ant-design/icons-svg` (MIT), `@douyinfe/semi-icons` (MIT), `bootstrap-icons` (MIT), `Aider-AI/aider` (Apache-2.0), `yetone/magpie` (MIT) | CC0-1.0 / MIT / Apache-2.0 | Provenance header in [brand-marks.ts](../web/src/components/brand-marks.ts) |
