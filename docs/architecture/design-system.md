# Design system

Status: Planned · Step 0 · Risk: Green · Code: web, design/tokens.json

The one idea behind every screen, and the rules that follow from it. For everyone who builds a part of the interface.

## Rules

**The idea: a calm home, not a control room.** When everything works, the first thing you see is one sentence saying so, and your apps. Numbers, graphs and logs are one step away. Something wrong is impossible to miss and says what to do next. Test every screen against this sentence.

- Default shadcn styling must not be recognisable.
- Use the tokens in `design/tokens.json`. No raw colours in components.
- Light and dark themes, both designed.
- Full keyboard use and WCAG AA contrast.
- Motion explains where things went, and respects the reduced-motion setting.
- Every screen handles loading, empty, error and offline.
- Check each screen at phone width.

The speed limits are in [performance.md](performance.md).

## How it works

**Design before code.** In step 0, make clickable versions of three screens with example data: home, installing an app, and the file manager. They decide type, colour, spacing, depth and motion for everything else. Write the result to `design/tokens.json` and to this doc.

**What makes it feel modern**

- A command palette (Ctrl or Cmd + K) that finds apps, files, settings and actions.
- Real progress for installs: downloaded size, current step and time left. Never an endless spinner.
- An app opens from its icon with one continuous movement.

## When it fails

A broken part of the server never hides the rest: the screen says what happened, what it means for the user's data and what to do next.

## Why this way

Silo shows why one idea matters: its design guide starts from one and derives every choice from it. Jellyfin has similar features and feels older. We use how Silo's guide is written, not its look.

A desktop with windows was rejected in favour of a home screen with apps and widgets.

## Tests

In step 0, two people who don't run servers try the three screens on a phone and a laptop.

## Not yet

The three screens, the tokens and every component. The web interface shows one empty page with the product name, in the browser's own colours.
