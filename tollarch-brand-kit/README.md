# Tollarch Brand Kit & Media Handoff (`brand/tollarch-kit`)

This directory contains all locked visual identity, logo, OG social preview, interactive spec, and HeyGen HyperFrames launch video assets for the **Portico → Tollarch** rebrand (`caoergou/portico#214`).

## Asset Manifest & Target Paths in `main`

| Asset in `tollarch-brand-kit/` | Target Path in `main` | Description |
| --- | --- | --- |
| `tollarch.svg` | `web/public/tollarch.svg` | Adaptive `<style>` light/dark Metered-Arch (`光栅计量拱`) mark (`32×32`) |
| `tollarch-light.svg` | `web/public/tollarch-light.svg` | Explicit light-surface mark (`#1b1833` Obsidian Indigo squircle, `#b6adff` slice) |
| `tollarch-dark.svg` | `web/public/tollarch-dark.svg` | Explicit dark-surface mark (`#231f42` fill, `1px #6d64b8` stroke, `#b6adff` slice) |
| `favicon.png` | `web/public/favicon.png` | `64×64` PNG favicon rendered from `tollarch-light.svg` |
| `og-card.png` | `docs/media/og-card.png` | `1280×640` English Open Graph / GitHub Social Preview card |
| `og-card-zh.png` | `docs/media/og-card-zh.png` | `1280×640` Simplified Chinese Open Graph card |
| `portal-preview-en.svg` | `docs/media/portal-preview-en.svg` | Rebranded English portal preview SVG |
| `portal-preview-zh.svg` | `docs/media/portal-preview-zh.svg` | Rebranded Chinese portal preview SVG |
| `video/tollarch-cinetic-intro.mp4` | `docs/media/tollarch-cinetic-intro.mp4` | `1920×1080` 30fps 22.0s HeyGen HyperFrames H.264 launch video (WCAG AA 48/48) |
| `video/tollarch-cinetic-intro.webm` | `docs/media/tollarch-cinetic-intro.webm` | VP9 WebM transcode for `<video>` source on landing pages |
| `video/tollarch-cinetic-poster.png` | `docs/media/tollarch-cinetic-poster.png` | `1920×1080` poster frame for landing page video |
| `hyperframes/` | *(source project)* | Unpacked HeyGen HyperFrames HTML/GSAP compositions (`s1..s5`), fonts, audio & `SPEC.md` |
| `tollarch_brand_kit.html` | *(design spec)* | Interactive Brand Visual System & SVG Lab |
| `BRAND_SPEC.md` | *(design spec)* | Visual geometry, color token, and brand rationale spec |

## Quick Extract for Agents

```bash
git fetch origin brand/tollarch-kit
git checkout origin/brand/tollarch-kit -- tollarch-brand-kit/
```
