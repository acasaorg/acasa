# Design system

Status: Partial · Step 1 · Risk: Green · Code: web, web/src/features/home, web/src/features/find, design/tokens.json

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

## The look

**The server is a house.** On the home screen, its windows are lit while it answers, and dark when nobody does. The wall turns red when something needs the person. Everything else stays quiet, so that the house can speak.

- **Neutral grey with dark grey and light pink accents:** the dark grey wall frames the page, neutral greys carry surfaces and secondary text, dark grey (`#303030`) marks actions in light mode while light pink (`#f8b5cb`) marks actions in dark mode, lit windows and focus on the wall, and red stays reserved for problems.
- **Type:** Onest, which has every Romanian letter. One large sentence on each page, and small text for the rest.
- **Shape:** round buttons, softly rounded fields, thin lines between facts instead of boxes.
- **A name for each colour says what it is for,** such as `act` for what can be pressed. `design/tokens.json` holds them all, with a value for light and one for dark. `make generate` writes `web/src/tokens.css` from it, and Tailwind knows only these colours.

## How it works

**Design before code.** A clickable trial with example data showed three screens: home, installing an app, and the file manager. The look above comes from it. People who don't run servers have not tried it yet, so it can still change.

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

- `web/src/tokens.test.ts` measures the contrast of every pair of colours, light and dark.
- `web/e2e` opens every screen in a real browser, on a laptop and a phone size, in English and Romanian. It checks them with axe and signs in with the keyboard only.
- Two people who don't run servers try the clickable screens on a phone and a laptop.

## Not yet

Apps, files and settings. The command palette finds pages, colours and signing out so far. The "disk is almost full" message has no test in a browser. Its rule moves to the server with `acasa doctor`.
