# morning Brand Assets

Authoritative vector masters and raster exports for **morning**.

## Core rules

- **Wordmark spelling**: always lowercase `morning`, including at the start of sentences, page headers, and social cards.
- **Base mark**: all icons and lockups share the exact 24x24 sun silhouette (`morning-mark-mono.svg`). Do not redraw, stretch, rotate, or add strokes to the base paths.
- **Monochrome vs. color**:
  - Use monochrome `morning-mark-mono.svg` (or `internal/desktop/assets/tray-template.png` with `IconIsTemplate: true`) for menu bars, toolbars, and inline UI chrome.
  - Use the warm sun color palette for app icons, browser favicons, brand lockups, login/landing heroes, and social preview cards.
- **Clear space**: keep at least 16% margin inside full-bleed app icons and at least 0.25x mark diameter around standalone marks.

## Palette

| Role | Light surface | Dark surface |
| --- | --- | --- |
| Porcelain tile | `#FFFDF9` -> `#FAF4E8` -> `#F1E5D3` | `#26262E` -> `#1C1C21` -> `#121216` |
| Sun core gradient | `#FFBC24` -> `#FF6715` | `#FFD252` -> `#FF8429` |
| Sun rays gradient | `#FFA21C` -> `#EF501E` | `#FFBA3B` -> `#FA6830` |
| Wordmark ink | `#1C1C21` | `#F5F5F7` |
| OG slogan ink | `#655043` | — |

## Asset inventory

| File | Dimensions | Purpose |
| --- | --- | --- |
| [morning-mark-mono.svg](morning-mark-mono.svg) | 24x24 SVG | Single-color `currentColor` mark (`fill-rule="evenodd"`) for UI chrome and status bar templates |
| [morning-mark-color.svg](morning-mark-color.svg) | 24x24 SVG | Standalone transparent-background color sun mark |
| [morning-favicon.svg](morning-favicon.svg) | 32x32 SVG | Browser favicon vector master (synced to `web/public/favicon.svg`) |
| [morning-app-icon.svg](morning-app-icon.svg) | 1024x1024 SVG | Full-bleed primary porcelain app icon master (source for PWA, Apple Touch, and macOS `AppIcon.icns`) |
| [morning-app-icon-dark.svg](morning-app-icon-dark.svg) | 1024x1024 SVG | Optional dark-graphite app icon variant for dark icon sets or dev builds |
| [morning-lockup-light.svg](morning-lockup-light.svg) | 360x88 SVG | Horizontal pure-path vector lockup for light surfaces (website navbar, README light) |
| [morning-lockup-dark.svg](morning-lockup-dark.svg) | 360x88 SVG | Horizontal pure-path vector lockup for dark surfaces (dark mode, README dark) |
| [morning-lockup-mono.svg](morning-lockup-mono.svg) | 360x88 SVG | Monochrome `currentColor` horizontal lockup |
| [morning-hero-light.svg](morning-hero-light.svg) | 280x168 SVG | Stacked vertical Hero lockup for light surfaces |
| [morning-hero-dark.svg](morning-hero-dark.svg) | 280x168 SVG | Stacked vertical Hero lockup for dark surfaces |
| [morning-og.svg](morning-og.svg) | 1200x630 SVG | Open Graph / GitHub Social Preview vector source (`morning shows the day.`) |
| [morning-og.png](morning-og.png) | 1200x630 PNG | Rasterized Open Graph / GitHub Social Preview card |

## Application wiring

- Shared monochrome brand, model vendor, coding agent, and channel SVG paths live in a single source of truth at `web/src/components/brand-marks.ts`, consumed by both `web/src/components/model-vendor-icon.tsx` and `web/src/components/channel-icon.tsx`.
- Web console favicons and PWA icons live in `web/public/` (`favicon.svg`, `favicon.ico`, `apple-touch-icon.png`, `icon-192.png`, `icon-512.png`, `manifest.webmanifest`) and are linked from `web/index.html`.
- Desktop menu bar template (`internal/desktop/assets/tray-template.png`, 32x32 Retina) is embedded by `internal/desktop/tray_icon.go`.
- Desktop macOS app bundle icon (`internal/desktop/assets/AppIcon.icns`) is packaged into `morning.app` by `scripts/build.sh`.
