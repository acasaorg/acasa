# Design system

Status: Partial · Step 1 · Risk: Green · Code: web, web/src/features/home, web/src/features/find, web/src/features/settings, web/src/ui, web/src/shell, design/tokens.json, design/icons.json, internal/settings

The one idea behind every screen, and the rules that follow from it. For everyone who builds a part of the interface.

## Rules

**The idea: a calm home, not a control room.** When everything works, the first thing you see is one sentence saying so, and your apps. Numbers, graphs and logs are one step away. Something wrong is impossible to miss and says what to do next. Test every screen against this sentence.

- Use the tokens in `design/tokens.json`. No raw colours in components.
- One card, list, row, button, field and chip for every page, in `web/src/ui`. A page adds no look of its own.
- Light and dark themes, both designed.
- Full keyboard use and WCAG AA contrast.
- Check each screen at phone width.
- Every screen handles loading, empty, error and offline.
- **Motion only as an answer.** The section below says what may move.
- **Glass only on what floats over the page,** and never one inside another.
- **After an action, one short message** (`tell` in `web/src/ui/message.tsx`): at the bottom, gone after a few seconds, and it stays while somebody points at it. It has Undo only if everything can be taken back. What can't be taken back asks first.
- **Show only what exists.** A part without a page has no row in the settings.

The speed limits are in [performance.md](performance.md).

## The look

**Calm grey surfaces with acasa's pink, in the roles of Material 3.** Everything is solid, flat and round. Surfaces differ by their grey, not by shadows or lines.

- **Colours:** roles such as `primary`, `primary-container`, `surface-container` and `on-surface-variant` say what a colour is for. `warn` and `problem` stay reserved for what is wrong. `design/tokens.json` holds them all, with a value for light and one for dark. `make generate` writes `web/src/tokens.css` from it, and Tailwind knows only these colours.
- **Apps** without a picture get a colour and a shape, chosen from their name. Only icons are on these `tint-` colours, never text.
- **Glass:** the bar at the top, the bar of a phone, dialogs and the search have a surface at 72% with a blur behind it. It is solid when somebody asks for less transparency. A menu isn't glass, because it lies on the page.
- **Type:** Google Sans, which has every Romanian letter. It is part of acasa and never loaded from elsewhere.
- **Icons:** Material Symbols Rounded, filled, 24 px. Add one by its name in `design/icons.json`, and `make generate` writes only its shape to `web/src/ui/symbols.ts`.
- **Shape:** cards have 24 px corners, rows in a list 6 px where they meet, buttons and search fields are pills.
- **Dialogs** are the `<dialog>` of the browser, through `web/src/ui/modal.tsx`. It keeps the focus inside, closes with Escape and needs no library.
- **Width:** the sidebar appears from 760 px, two columns in the settings from 1000 px, and a page is 1120 px wide at most.

## The pages

- **Bar at the top:** the name, the search, light and dark, alerts and the account.
- **Sidebar:** the pages with their names, and the open one in the pink container. A member sees only what they may open. `web/src/shell/pages.ts` is the one list. A narrow screen has four pages in a bar at the bottom, and the others in the settings.
- **Server status,** at the end of the sidebar: how full the disk is, whether this browser reaches the server, and the version of acasa. A phone has this line at the end of the settings. "Online" means that this browser has its live connection, so nothing extra is asked. Without one it says "Server offline" in words, and the last known version stays. The version opens a dialog with the name, the system and the uptime. An admin also reads here that there is a new version. In a low window, the disk disappears first.
- **Home:** the hostname of the device with one sentence about its state, four numbers for admins, the apps, and below them what is inside the server, addresses, network, activity and alerts. "Customize" lets each person choose and order these.
- **Apps:** a store with the tabs "Discover" and "Installed", categories and a search. Each app has a card. Its button installs the app, and then the card says how the app is. Above the cards, an admin reads why nothing can be installed right now. There is no export, import or custom app in v1.0 (see [apps.md](apps.md)).
- **The page of an app:** an icon on the home page or in the store opens it. Its first button opens the app itself, and a menu beside it holds the rest. As long as an app can't be opened, the first button starts, stops or installs it. Under the name stands how the app is, or what happens with it right now, also when another admin did it. Uninstalling asks first and keeps the data. "Delete with its data" asks for the password of the admin. An app that runs but can't be opened says why, and its first button is "Start". Below are facts, a switch for each member who may open it, what the app may do, and what is new.
- **Menu of an icon:** the right button, the menu key, Shift+F10 or a finger that stays for half a second opens it on the home page, with "Open" and "Details".
- **Settings:** one page at `/settings`. At the left who is here and how the server is, at the right a search, a filter and rows in groups. A row says how things are now and opens `/settings/<part>`. `web/src/features/settings/sections.ts` is the one list. People, disks, activity, updates and channels are the same components as elsewhere, and `Page` in `web/src/shell/page.tsx` draws them with a way back.
- **Search** (Ctrl or Cmd + K): finds pages, apps, settings, light and dark, and signing out.
- **Alerts** are at `/alerts`, behind the bell.
- **Empty pages** have a picture and one sentence, and a button where a next step helps. What is still on its way has a placeholder of its size, so that nothing jumps.

**The name of the server is the hostname of the device,** which `acasad` reads from the system (`GET /api/v1/system/specs`). Nobody types another one.

**What people choose is stored on the server** (`internal/settings`, `GET` and `PUT /api/v1/me/preferences`): light or dark, and the home page. It follows them to every device. Admins choose the default for light and dark. A copy in the browser only avoids a flash of the wrong colours. The language belongs to one browser, see [i18n.md](i18n.md).

## Motion

- **The click counts first.** What it does happens in the next frame. Movement runs on top of the finished page, nothing waits for it, and a second click ends it.
- **Short.** An answer to a press takes 140 ms, a page or an app icon that comes to its place 220 ms, a dialog 180 ms. Closing takes no time. The times are in `design/tokens.json`.
- **Cheap.** Only `transform` and `opacity` move. Corners and widths change only on small controls.
- **Never from nothing.** A page comes in from 60% visible and 14 px lower, so that it can be read from the first frame.
- **Nothing moves by itself,** except where something is really going on and nobody knows how long it takes. Lists don't come in one row after the other.
- **Off on request.** When a device asks for less motion, nothing moves.
- **No library.** CSS and the animations of the browser are enough.

| What is pressed | What it does |
| --- | --- |
| Buttons, tiles and cards | Get a little smaller (`press`). The click still counts at their edge |
| Rows of a list | Change only their colour (`state`) |
| One of a group of actions | Gets wider (`connected`) |
| One of several choices | The chosen one is round (`choices`) |
| An app icon | The page opens at once, and the icon is drawn from where it was clicked (`web/src/features/apps/fly.ts`) |

## When it fails

A broken part of the server never hides the rest: the screen says what happened, what it means for the user's data and what to do next.

## Why this way

One idea for the whole interface decides every smaller question. Silo's design guide works like that. We use how it is written, not its look.

- **The browser's view transitions** aren't used: they show a picture of the old page, and it takes no clicks meanwhile.
- **A fade between pages** would hide nothing, because the data is there already.
- **Opening a page when the button goes down** would be some 80 ms faster, but nobody could change their mind, or drag a link.
- **A desktop with windows** was rejected in favour of a home page with apps.

## Tests

- `web/src/tokens.test.ts` measures the contrast of every pair of colours, light and dark.
- `web/e2e` opens every screen in a real browser, on a laptop and a phone size, in English and Romanian. It checks them with axe and signs in with the keyboard only.

## Not yet

- Files.
- Pages for AI assistants, paired phones and the checks of `acasa doctor`. They have an API only.
- Starting, stopping and restarting an app, how much one app uses, and the progress of an installation. Installing saves the setup of an app and ends, see [apps.md](apps.md).
- Restarting and shutting down the server.
- A try with two people who don't run servers, on a phone and a laptop.
