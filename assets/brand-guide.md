# Azimuth brand guide

Azimuth is an open-source local-LLM model lineage, configuration tree, and experiment tracker. The visual language should feel technical, sparse, and trustworthy, closer to instrumentation than marketing.

## Core idea
- **Primary tagline:** Everything is a hypothesis.
- **Ethos for press / notes:** Man's deadliest weapon is his mind.
- **Product personality:** dark, exact, measured, industrial, and calm.

## Logo
The Azimuth mark is a 045° bearing dial: a restrained inner range arc, four cardinal tick marks, and a northeast directional pointer anchored on a central origin. It should be rendered crisply, never distressed or soft.

### Preferred lockup
- Use the **horizontal dark lockup** on dark UI or social backgrounds.
- Use the **horizontal light lockup** on light documents.
- Use the **stacked lockup** when square or vertical space is needed.
- Use the **mark only** for favicon, app icon, and compact avatar use.

### Clear space
Keep clear space around the mark equal to the diameter of the center dot × 4. Around the full lockup, preserve at least the height of the subtitle.

### Minimum sizes
- Mark only: 16 px
- Horizontal lockup with descriptor: 260 px wide
- Stacked lockup with descriptor: 240 px wide

## Color palette (Signal Terminal Orange)
Follow the [design guide](../DESIGN.md) for layout and interaction. [UI tokens](../web/tokens.css) are the source of truth for screen colors.

- Background: `#080706` (warm obsidian)
- Surface: `#0f0c09` / Popover: `#130f0b`
- Accent / Signal Orange: `#ff6b1a` (hover `#ff853d`, inverted ink `#080706`)
- Live / pass: `#3fb950`
- Pruned / regression: `#f85149`
- Warning / testing / partial: `#e3b341`
- Text: `#f3ede4`
- Muted text: `#b8aa99`
- Borders: 1px warm hairlines (`--line-hair`, `--line`); reserve `--line-strong` for emphasis.

## Typography
- **All UI, labels, tables, and numerics:** Monospace (`ui-monospace`, `SF Mono`, `Menlo`, `Consolas`, `tabular-nums`).

## Usage notes
- The application UI should remain understated. Do not place slogans prominently inside the main product surface.
- Use color as reinforcement, never the sole signifier. State glyphs must remain distinct without color.
- Prefer thin borders, fine grid lines, and compact spacing over decorative effects.
- Highlights should feel like instrument emphasis, not neon signage.

## State glyphs
- **Live:** filled diamond
- **Superseded:** open circle
- **Pruned:** x mark
- **Testing:** concentric dot / ring
- **Queued / Untested:** dashed open diamond

## Export notes
Logo and social SVG text is converted to vector paths for portable rendering. Light variants use #0054b8 for the mark for contrast. No font files are bundled. The product previews are browser renders of the existing Layout A prototype, with supplied sample data rather than production telemetry.
