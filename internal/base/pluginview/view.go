// Package pluginview defines the shared renderer protocol without importing a GUI engine.
package pluginview

import _ "embed"

// Script runs before authored scripts in sandboxed Web views.
//
//go:embed bridge.js
var Script string

// KitScript is the embedded zero-dependency morning-kit runtime (<mk-*> custom elements
// and window.morningKit facade) injected synchronously right after bridge.js in every view.
//
//go:embed kit.js
var KitScript string

// LayerOrder declares the deterministic Cascade Layer order prepended as the very first CSS rule
// in every prepared Plugin and Channel view so Tailwind v4 @layer base preflight stays below
// @layer morning-kit while @layer components, @layer utilities, and unlayered author CSS override it.
const LayerOrder = "@layer morning-base, theme, base, morning-kit, components, utilities;"

// ChannelBaseStyles is the default minimal layered (@layer morning-base) zero-specificity :where()
// stylesheet prepended before authored styles in views with document-level defaults only and no
// opinionated form-control or typography overrides.
//
//go:embed channel_base.css
var ChannelBaseStyles string

// KitStyles is the opt-in, zero-specificity (:where()) morning-kit stylesheet (@layer morning-kit)
// providing .mk-* primitives built strictly on the 33 stable --morning-* semantic tokens.
//
//go:embed kit.css
var KitStyles string

// MorningTypesDTS is the canonical TypeScript contract for Morning views (window.morning)
// and backend script/hook runtimes (morning).
//
//go:embed morning.d.ts
var MorningTypesDTS string

// MorningClientTS is the zero-dependency typed TypeScript client module over window.morning.
//
//go:embed morning-client.ts
var MorningClientTS string

// MorningJSXReactDTS augments React 19 JSX.IntrinsicElements with morning-kit custom elements.
//
//go:embed morning-jsx-react.d.ts
var MorningJSXReactDTS string

// MorningJSXPreactDTS augments Preact JSX.IntrinsicElements with morning-kit custom elements.
//
//go:embed morning-jsx-preact.d.ts
var MorningJSXPreactDTS string

// BuiltinJSXRuntime is the embedded lightweight Preact/React-compatible JSX runtime
// mapped automatically for bare preact/react imports in plugin views.
//
//go:embed jsx_runtime.js
var BuiltinJSXRuntime string

// MorningDevHarnessJS is the standalone morning-kit + mock window.morning ESM dev harness
// for running Channel and Plugin views directly under local Vite HMR or unit tests.
//
//go:embed morning-dev-harness.js
var MorningDevHarnessJS string

// MorningDevHarnessDTS declares TypeScript types for morning-dev-harness.js.
//
//go:embed morning-dev-harness.d.ts
var MorningDevHarnessDTS string
