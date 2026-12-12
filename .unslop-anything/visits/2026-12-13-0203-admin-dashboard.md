# Admin dashboard — treat pass (2026-12-13)

Scope: `admin/web` (React + Tailwind v4 telemetry dashboard). User direction:
"more minimalist, still professional dashboard". Case called **light**:
layout, navigation, controls, and data flow unchanged; chrome flattened.

## Diagnosis (before)

Detector (`detect.js --platform web`): tracked-caps labels ×5, icon-tile ×2,
status-dot ×2, `transition-all`, Inter-first font stack. Visually: blue-tinted
slate palette, translucent (`/70`) panels, `rounded-xl` cards everywhere,
blurred sticky header, tinted-square logo icon, uppercase tracked labels over
every section, 3xl bold KPI numbers with teal colouring on non-error values,
rainbow feed dots, saturated teal primary/active buttons.

## Changes

- Tokens (`index.css`): neutral zinc palette (`#09090b` bg), system font stack
  (Inter removed as lead; it was never loaded, only matched if installed),
  global `:focus-visible` ring, `::selection`, themed scrollbar, and
  `scroll-margin-top` on sections so programmatic scrolls clear the sticky
  header.
- Shared components: cards `rounded-xl` + translucent → flat `rounded-lg`
  solid zinc-900, hairline borders, medium-weight sentence-case titles;
  KPI labels sentence case (no uppercase/tracking), values `text-2xl
  semibold` tabular, teal colouring removed (rose stays for errors only).
- Header: solid background (blur removed), logo icon inline without tinted
  tile, health status as plain text+dot, subtitle now names the product
  ("TikTok live recordings · anonymous telemetry").
- Actions: primary/active states neutral zinc-100 on dark text (was saturated
  teal); teal now reserved for data series (chart completed bars, share bars)
  and focus rings.
- Feed dots neutralised (rose only for failed/error; the text label already
  carries the event type). Table/distribution headings sentence case.
- Charts: `transition-all` removed; bars solid zinc-700 on a baseline rule;
  zero-event buckets render a 2% baseline tick instead of an empty void;
  bars expose `role="img"` + `aria-label` (were title-tooltip-only).
- KPI row: six floating cards → one divided panel (`gap-px` hairlines) —
  the one-decision change from the fresh-look neighbor test.

## Fresh look

Fresh-context reviewer (after-screenshots only) said the screens could belong
to any telemetry SaaS; only copy tied them to this product. Addressed by the
KPI-strip decision, product subtitle, and keeping tabular mono identifiers.
It also flagged sticky-header clipping on programmatic scroll (fixed via
scroll-margin) and the Activity panel reading as an empty box (zero-height
bars; fixed with baseline ticks). Remaining detector hits: 2 status dots,
both legitimate (health dot has a text label; feed dot is neutral with rose
reserved for failures, always beside a text label).

## Verification

- `npm run typecheck` ✓ · `npm test` 33 passed ✓ · `npm run build:web` ✓
- Live local run (Vite + Wrangler dev + seeded local D1): login, dashboard
  top, recording/errors/health, feed/installations screens screenshot-checked
  before and after. Seeded data only; production untouched.
- Not profiled: performance/Lighthouse not run. Checked one viewport width
  (~1000px browser pane) in dark only — light theme does not exist here
  (`color-scheme: dark`), and 375/1920 widths were not screenshot-checked.
  Keyboard: focus-visible ring added globally; full tab walk not performed.
