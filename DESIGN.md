---
version: alpha
name: Paperboat
description: The look and language of the Paperboat console and admin panel. Quiet, fast and obvious.
colors:
  primary: "#1D52EB"
  on-primary: "#FAFAFA"
  brand-top: "#4275F8"
  brand-bottom: "#0F3DD8"
  light:
    background: "#FFFFFF"
    surface: "#F7F7F7"
    on-surface: "#0D0D0D"
    on-surface-muted: "#6C6C6C"
    secondary: "#F4F4F4"
    border: "#E7E7E7"
    divider: "#EEEEEE"
    input-border: "#D4D4D4"
    error: "#DC2627"
    success: "#10AE65"
    warning: "#E48E26"
    path-direct: "#0B3FD8"
    path-relay: "#437BF3"
    path-edge: "#80ADFF"
  dark:
    background: "#121212"
    surface: "#191919"
    on-surface: "#F5F5F5"
    on-surface-muted: "#9B9B9B"
    secondary: "#222222"
    border: "#FFFFFF14"
    divider: "#1E1E1E"
    input-border: "#FFFFFF29"
    error: "#F75D5C"
    success: "#22C373"
    warning: "#F7AC4D"
    path-direct: "#2E64EA"
    path-relay: "#6496F4"
    path-edge: "#A0C2FC"
typography:
  figure:
    fontFamily: Geist
    fontSize: 24px
    fontWeight: 500
    lineHeight: 1.33
  headline:
    fontFamily: Figtree
    fontSize: 15px
    fontWeight: 500
    lineHeight: 22px
  body:
    fontFamily: Geist
    fontSize: 15px
    fontWeight: 400
    lineHeight: 22px
  label:
    fontFamily: Geist
    fontSize: 13px
    fontWeight: 500
    lineHeight: 22px
  caption:
    fontFamily: Geist
    fontSize: 13px
    fontWeight: 400
    lineHeight: 18px
  code:
    fontFamily: JetBrains Mono
    fontSize: 14px
    fontWeight: 400
    lineHeight: 20px
rounded:
  sm: 6px
  md: 8px
  lg: 10px
  xl: 14px
spacing:
  xs: 4px
  sm: 6px
  md: 12px
  lg: 16px
  xl: 24px
  control-height: 32px
  header-height: 48px
  content-max: 1152px
motion:
  state-change:
    duration: 150ms
    timingFunction: ease-out
  surface-enter:
    duration: 100ms
    timingFunction: ease-out
components:
  button-primary:
    backgroundColor: "{colors.primary}"
    textColor: "{colors.on-primary}"
    typography: "{typography.label}"
    rounded: "{rounded.md}"
    height: "{spacing.control-height}"
    padding: 10px
  button-secondary:
    backgroundColor: "{colors.light.secondary}"
    textColor: "{colors.light.on-surface}"
    typography: "{typography.label}"
    rounded: "{rounded.md}"
    height: "{spacing.control-height}"
    padding: 10px
  input:
    textColor: "{colors.light.on-surface}"
    typography: "{typography.label}"
    rounded: "{rounded.md}"
    height: "{spacing.control-height}"
    padding: 10px
  panel:
    backgroundColor: "{colors.light.surface}"
    textColor: "{colors.light.on-surface}"
    rounded: "{rounded.lg}"
  dialog:
    backgroundColor: "{colors.light.background}"
    textColor: "{colors.light.on-surface}"
    rounded: "{rounded.xl}"
    padding: "{spacing.lg}"
    width: 448px
---

# Paperboat design

## Overview

Paperboat is a tool people open to do one thing and leave. Its pages are quiet, fast and obvious: dense lists, plain words,
one blue that means something, and no decoration that explains nothing.

This file covers the console and the admin panel, which look and behave the same. The tokens above describe the theme in
`packages/ui/styles/globals.css`, which is what the apps use. How to build a page from the shared components is in
[packages/ui/docs/pages.md](packages/ui/docs/pages.md).

- **Same thing, same look.** One kind of list, one toolbar, one dialog, one control height, on every page of both apps.
- **Show, don't explain.** A page that needs a paragraph is not finished.
- **Nothing jumps.** A page that loads already has the shape of the loaded page.

## Colors

Neutrals are pure greys, without a warm or cold tint. Light and dark are equal; every screen works in both.

- **Primary (#1D52EB):** the logo's blue. Only for the one main action of a view, focus and selection.
- **Brand gradient (#4275F8, #1D52EB at 55 %, #0F3DD8):** only behind the logo in the sidebar's top bar. A self-hosted server
  shows a neutral bar there instead.
- **Surface:** the one quiet step that sets a panel apart from the page.
- **Error, success, warning:** states and destructive actions, never decoration.
- **Path colours:** three shades of the blue for traffic that went directly, through a relay or through an edge.

## Typography

- **Geist** for reading, **Figtree** for titles and the wordmark, **JetBrains Mono** for everything one could type or paste.
- Body text is 15px, secondary text and controls 13px. Hierarchy comes from weight and grey, rarely from size.
- Numbers are tabular everywhere, so they do not move when they change.

The wordmark is lowercase Figtree SemiBold at -0.025em, as high as the mark beside it, with a gap of two thirds of that height.
On blue or dark it is Medium, which looks equally heavy there. The mark stands on a 10 × 6 grid: use heights that divide by 6px.

## Layout

- **One column.** Every page uses the same centred column, at most 1152px wide. Nothing inside it sets a width of its own.
- **Fixed order.** Object title, tabs, toolbar (search, filter, actions on the right), applied filters, list.
- **No page title on a section's page.** The breadcrumb names it. A large title belongs only to one object, such as a machine
  or a tunnel, and is its editable name.
- **Density.** Lists start high on the page. Stat cards are low, filled, and say what explains the figure.
- **Phones.** Everything works at phone width without sideways scrolling; less important columns leave first.

## Elevation & Depth

Depth is tone, not shadow. Panels are filled one step away from the page and have no outline. Lines inside a list are fainter than
borders. Only what floats, such as menus, popovers and dialogs, has a hairline ring.

Large display panels may carry very faint drifting stripes. Controls, forms and lists never do.

## Shapes

Controls have 8px corners, panels 10px, dialogs 14px. Status is a round 8px dot. Nothing is pill-shaped except a switch.

## Motion & Micro-interaction

Motion answers an action: a menu opens, a row expands, a value is copied. It is short and never delays the next click.
There are no page transitions. The stripes and the boat on page load stop under `prefers-reduced-motion`.

## Voice & Content Strategy

- **Tone:** plain, short, calm. No slogans, no exclamation marks, no filler.
- **Length:** at most 20 words a sentence. Leave a sentence out when nobody would miss it: no descriptions under titles that
  explain themselves, no facts about how it works inside.
- **Capitals:** sentence case everywhere.
- **Names.** One word for one thing:

  | Say      | Not                 | Meaning                                                               |
  | -------- | ------------------- | --------------------------------------------------------------------- |
  | machine  | device, host, node  | a computer or phone with Paperboat                                    |
  | device   | host                | something on a machine's network without Paperboat, such as a printer |
  | tunnel   | preview, share link | any link to an app; one that ends by itself is a temporary tunnel     |
  | terminal | session             | a terminal on a machine                                               |
  | region   | edge, relay         | where Paperboat's own servers are                                     |

- **Buttons** say what happens: "Create tunnel", and while it runs "Creating tunnel…". No "…" on a button or menu item at rest.
- **Errors** say what failed and what to do: "Couldn't load machines." with Retry. Never a code such as `route_unavailable`.
- **Empty lists** say what belongs there in one line and offer the action. A search without a match is one muted line.
- **Optional fields** carry a muted "Optional". A hint under a field is there only to prevent a mistake.
- **Commands** stand in a block that copies, never in a sentence.
- **Times** are relative in lists ("3 min ago"), with the exact time on hover, in the reader's own time zone.
- **No arrow characters.** Steps are words with an icon between them, and "then" for a screen reader.

## Components

Components are shadcn/ui on Base UI, used as they ship; the look comes from the tokens. Icons are Phosphor, `regular`, and `fill`
for the selected item.

- **Buttons.** One height for every button, field and toggle: 32px. One primary per view, last in its row. Secondary actions are
  outlined, quiet ones filled grey. Cancel and Back stand left of the main action. Deny left, Allow right.
- **Lists.** No outer box, faint dividers, state as a dot beside the name. The row's main action is a button; the ⋮ menu holds only
  what the row cannot do itself, and opens on right-click too. Things of one kind share one list with a Type column.
- **Tabs** switch views of a page and stand above what they switch. A choice inside a form is a segmented control.
- **Filters** open from one button and show as chips only while they apply. There is no "All" option.
- **Dialogs** have a title and no subtitle, lead with what the person came for, and offer what can be found instead of asking for it.
  Cancel and the main action are at the bottom when something is submitted.
- **Editing.** An object's name and description are edited where they stand; Enter saves, Escape cancels.
- **Destructive actions** sit in a faint red zone at the end of the object's page. Their confirmation names what is lost; what cannot be
  undone asks for the object's name.
- **Copying.** Anything worth copying copies when it is clicked, and the icon shows that it worked.
- **Charts.** Traffic is one chart everywhere: bars for the total, stacked by path, exact values on hover, touch or arrow keys.

## Do's and Don'ts

- Do reuse the shared list, toolbar, dialog and empty state before drawing anything new.
- Do line icons and dots up with the letters beside them, not with the line box.
- Do draw a loading page as the loaded page: real labels and headings, placeholders only for values.
- Do keep 4.5:1 contrast for text, visible focus and full keyboard use.
- Don't add badges, pills, taglines or icons that carry no information.
- Don't use blue for anything that cannot be clicked, except the brand bar and charts.
- Don't change a control's height or a component's file to solve one page.
- Don't put a sentence above a list; use an info button if the page really needs one.
