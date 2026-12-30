# Console design rules

The console should feel at home to Tailscale, Cloudflare Tunnel, NetBird and ngrok users: quiet,
fast, obvious. These rules come from product review; follow them for every new screen.

## Words

- The product object is a **machine** (as in the API and the Go code), never "device", and the Paperboat app on a phone, tablet or TV is one too: one **Machines** list, one Machine ID. Each row offers only what that machine can do. A row's
  main action is a button beside its "…" menu, in the same place for every kind: "New terminal" on a computer, "Send
  files" on an app machine that receives files. "Device" stays only for the sign-in device code, other products' own words, and
  a **device on a machine's network** (a NAS, a printer) that has no Paperboat: in Services it is never called a host.
- No filler: no taglines, no explanatory paragraphs, no decorative badges or pills. A shadcn
  `Badge` (`variant="outline"`, muted text, normal weight) is fine for a short state label on a
  list item, like "Default". A short hint under a field
  is fine when it prevents a mistake ("Lowercase letters, numbers and dashes. Up to 63.").
- Mark optional fields with a muted "Optional" on the right of the label.
- Every sentence names its subject, or sits directly under a title or row that does ("Their
  machine isn't reporting them" under nothing is wrong). Dialog body text may say "it" only when
  the dialog title names the thing.
- Say what the user can do, not how it works. At most 20 words a sentence.
- Before writing a sentence, ask whether a user would miss it if it were gone; if not, leave it
  out. Keep only what the user can't see or must do. No descriptions under self-explanatory
  titles, no second sentence in an empty state that restates its title, no implementation facts
  (where TLS ends, how a value is read).
- No CLI names in body text; a command the user should run is a copyable `CommandBlock`.
- No raw server codes ("unknown", "route_unavailable"): map each to plain words, or show nothing.

## Brand

The brand guidelines live in the Paper file "Intuitive zephyr", page "Brand guidelines" (status in
`../paper.md`). In code:

- Mark on a 10 × 6 cell grid; render at heights divisible by 6 px (12, 18, 24, …).
- Lockup: wordmark Figtree SemiBold, lowercase, −0.025em, font-size = mark height, gap ⅔ of it
  (sidebar: 18 px mark and text, 12 px gap). Reversed (white on ink or on the blue brand bar) the
  wordmark is Medium 500, so it reads the same weight as SemiBold 600 on light grounds.
- Brand gradient top → bottom: #4275F8 0 %, #1D52EB 55 %, #0F3DD8 100 %. Boat fill #FFFFFF → #EAF0FF.

## Theme and components

- Use shadcn/ui (Base UI, `base-mira`) components as the registry ships them. Change look through
  the tokens in `packages/ui/styles/globals.css`, not by restyling components. Check with
  `bunx shadcn add <name> --diff` before editing a component in `packages/ui/components/ui`.
- Neutrals are pure greys; blue (the logo's mid blue, `--brand`) is only for primary actions and
  focus. No gradients on controls. The one gradient is the sidebar's brand bar (the logo
  gradient, with the boat animation on page load; `.brand-bar` in globals.css).
- Panels are filled (`surface` utility), not outlined. Lines inside lists use `border-divider`.
- Stat cards are dense, useful and calm: the figure with what explains it (counts, split, dates), filled top to bottom with
  no empty middle, and low (about 156 px), so the list below starts high. On a phone two small cards share a row. A count
  filters the list it counts; a label links to the page with the rest.
- Traffic is one chart everywhere (`components/usage/traffic.tsx`): bars whose height is the total, stacked in shades of
  the brand blue (`--path-direct/relay/edge`), a legend with each path's total, exact values on hover, touch or arrow keys.
- Large display panels (stat cards, Usage's traffic, edge tiles) use `surface-pattern`: the same fill with faint
  diagonal stripes drifting slowly (`--surface-pattern`, ΔL* 1.0 per theme, still under reduced
  motion); `StripedPanel` when something in it reaches past its edge. Controls, inputs and panels holding
  forms or lists stay plain `surface`.
- Numbers are tabular everywhere (global rule).
- A command people copy is a `CommandBlock` (in `add-machine-dialog.tsx`), never inline body text.
  Commands never wrap: one line per command, scrolling sideways under the copy icon. Copyable
  values (addresses, IDs) are a `CopyRow`, one line, truncated.
- No text arrows (→ ← ▸ ›) on screen: steps are words with Phosphor's `ArrowRightIcon` between them, as on the
  marketing site: the text's size (`size-[1em]`), muted, `aria-hidden`, and "then" for a screen reader.
- Icons: Phosphor. `regular` by default, `fill` for the selected item. Server-imported modules use
  `@phosphor-icons/react/dist/ssr`.

## Pages

- **One column.** Every page's content sits in one container owned by its frame (`SectionPage`,
  `MachineShell`, or a page main with the same classes: `max-w-6xl`, centered, the header's
  gutters); pages never add their own width wrapper (no `max-w-*` inside it). Lists, tables, dashboards and tools (the
  inspector) fill it. Pages made only of label–value rows (Account, Billing) fill it too: every
  page uses the one content column, so the content's edges are the same on every page.
- **No page title on section pages.** The breadcrumb names the page; the primary action sits at the
  right of the first toolbar or Section heading. An `h1` belongs only to an object's page (a machine, a
  tunnel, a team), where it is the object's editable name.
- **Buttons and fields.** One height, 32 px, one text size and one side padding for every text button,
  toggle group (outer height), input, select and search field, on a page, in a row or in a dialog; icon
  buttons are 32 px too. The exceptions are a control inside another (a field's clear button, a key
  hint) and text edited where it stands. `variant="outline"` for secondary, `secondary` for a quiet one, the `destructive` variant for
  a destructive submit (never a red className). One primary per view. No height overrides. Cancel and Back are
  `outline`, left of the submit; a dialog with only a submit gets a Cancel; Done or Close alone is `secondary`.
  Submit is the default variant, last, and shows its `<Verb>ing…` while it runs. Secondary actions in toolbars,
  headers, cards and attention lines are `outline`; Load more and Show all are `secondary`; text in a sentence is
  `TextButton`. A destructive opener outside a Danger zone is `DangerButton`, inside one `DangerRow`; its confirm
  is the `destructive` variant. Retry is `outline` (primary only as the sole action of a full page). No "…" on
  buttons or menu items. Deny left, Allow right. Icons beside text carry `data-icon="inline-start"`. The picture
  checks of both apps fail on another height or a label on two lines.
- **shadcn's files are never edited** (`packages/ui/components/ui`). What we add is a thin wrapper of the same name in
  `packages/ui/components`, which everything imports; a size is chosen where it is used (`lg` by default, `icon-lg` for a square button).
  A button inside a line of text, a chip or a field is `TextButton`; a checkbox's or setting's label is `Label`
  (`packages/ui/components/label.tsx`). `packages/ui/components/sidebar.tsx` is our own, made from shadcn's: that one's Ctrl+B is tmux's.
  The `core-web` CI job compares shadcn's files with `packages/ui/shadcn.sha256` and says how to refresh that list.
- **Empty states.** A list that has never had items uses `Empty` (`className="py-16"`, icon, title,
  one line, the action). A search or filter with no matches is one muted centered line in the table.
- **Load errors.** A list or page that couldn't load shows `LoadError` (`packages/ui/components/load-error.tsx`):
  "Couldn't load X." with Retry, or the server's sentence for a refusal. Errors from an action sit
  under the control that failed, in `text-destructive`.

## Loading states

- A loading state is the loaded page with placeholders for the data: the same toolbar (real search
  fields, tabs and buttons), the same headings, the same row heights and card sizes.
- **Fixed text is never a skeleton.** Anything known without data renders as real text in the
  loading state: labels, section titles, card titles, column headers, button labels, tab names,
  radio choices, footnotes. Only values get placeholders, each sized like its value (width and
  line height), so the loaded value lands where its placeholder was. A placeholder for a line of
  text is a `TextSkeleton`, which is as high as that line in its own font (`line="text-xs"`). Text that depends on data ("No tags" against a list of tags) is a
  value.
- Draw the real component without its data: a `Table` without `items` (one placeholder per column, as many rows as
  it had the last time), a section with its own heading and buttons. `packages/ui/components/skeletons.tsx`
  has `TextSkeleton`, `SentenceSkeleton` (wraps like the sentence) and `ListSkeleton`. Never a generic grey box, and
  never a second placeholder after the first.
- What only the data decides (whether a list is empty, how many rows it has, whether a section is there) loads as it
  was the last time: `ListOrEmpty` for a list or its empty state, `useCount` for the rest
  (`packages/ui/lib/last-count.ts`: numbers in this browser, never names or content).
- What every page needs (user, workspaces, billing) is read on the server in the layout
  (`WithSession`); a page may add its own first reads (`<WithSession reads={…}>`) so its first HTML is
  filled in. Data already in the query cache never shows a skeleton again.
- `tools/web-loading.mjs` opens every page, tab and dialog of the console and the admin panel with slow answers and
  fails when a frame on the way is laid out differently from the loaded page, when something jumps, or when a page the
  browser already knows shows a placeholder. CI runs it with the console and admin jobs;
  `tools/circle-test.sh console -run loading` runs it alone.
- `scripts/check-skeletons.mjs` covers the static shell without JavaScript and refused reads: it holds every API read, then releases it: zero layout shift after the
  data lands, no control may move, and no placeholder may sit where fixed text loads (text written
  in the source outside a conditional). Run it at 1440 and 390 wide, light and dark, before pushing a
  page change.

## Aligning things with text

Icons, status dots and badges beside text line up with the **letters**, not the line box: the
line box's spacing differs by font and browser (Safari sits about 1px off Chrome), so plain
`items-center` drifts.

- In a centered row, give the text beside the item `trim-cap` (globals.css: trims its box to cap
  height and baseline), and keep `items-center` on the row.
- A trimmed text that can overflow uses `truncate-x`, not `truncate`; `overflow: hidden` would cut
  off descenders that now hang outside its box.
- A status dot sits on the middle of the letters it is beside. Centred in the row that is a capital's ("Online"); beside a
  machine's name, always lowercase, `StatusDot` takes `letters="small"`, and in a list that mixes machines with app machines
  ("Pixel 9") `letters="mixed"`, one line between the two. Set it in the text's own font size.
  `scripts/check-status-dots.mjs` measures the rendered pixels.
- A row holding trimmed text gets a fixed height, `h-[1lh]`, and every text in it is trimmed.
  Otherwise an optional extra (a status word, a badge) changes the row's height, and the same
  row no longer lines up across cards or list items that lack it.
- Rows of text in different sizes (a label and a big number) align with `items-baseline`. An icon
  inside such a label gets `self-center` in an `inline-flex items-baseline` wrapper, so the
  label's baseline comes from its text: an icon's own baseline is its bottom edge.
- Never nudge with `translate`/`top` offsets.
- Badges and buttons are shadcn components; put `trim-cap` on the `Badge` itself when it sits
  next to text, so its own label is centered the same way.

## Dialogs

Model every dialog on **Add machine** (`components/add-machine-dialog.tsx`):

- `DialogContent` with `className="gap-4 sm:max-w-md"`, a `DialogTitle` only (no description line).
- Lead with the thing the user came for (the command, the choice), then options below a
  `border-t border-divider` rule.
- Fields: `Field` with `gap-1.5`, `FieldLabel` (+ "Optional" when optional), the control, then
  either `FieldError` or one muted `text-xs` hint.
- Results and status sit directly under the thing they describe (status line under the command),
  not in a footer.
- **Sharing** reads the same everywhere: "Share <name>" as the title, one main button in the footer, "Shared with" and
  "Stop sharing" for what is shared, a toast that names the team. Never a button that only opens another page, except
  "Create a team" for someone who has none. A machine is shared from either side in `components/share-machine-dialog.tsx`.
- **What can be found is offered, not asked for.** New service lists what listens on the machine and what its scan saw,
  as rows that fill in the fields; the scan's button is beside them. A name shows as the address it makes, live.
- Footer buttons (`DialogFooter`, Cancel + primary, `size="lg"`) only for forms that commit on
  submit. A "New" dialog always is one: nothing in it saves on a switch. Destructive confirmations use `AlertDialog`
  with a `destructive` action.
- Mount dialog bodies only while open, so each opening starts from current data.
- **Leaving a page ends its flows.** Next keeps visited pages mounted but hidden, so a dialog's
  `open`, a wizard's step and a draft would return with the page. Every route directory with two or
  more child routes (its page counts) has a `template.tsx` that re-exports `ResetWhenHidden`
  (`components/reset-when-hidden.tsx`): hiding the page remounts it fresh. A flow that must survive
  a reload lives in the URL (`?create=1`) and is removed with `router.replace` once handled.
  `scripts/check-flow-state.mjs` enforces the templates and drives every flow.

An object's own fields are edited **in place** on its page: hovering the title shows a pencil;
the title and description become inputs with the same type and position, only a faint dashed
underline, small ✓ / ✕ icon buttons, Enter to save, Escape to cancel, and a hint line only when
something needs saying. From lists, the same edit opens as a dialog ("Edit…" in the row menu),
sharing one save and validation hook. Removal sits in a **Danger zone** at the end of the
object's page and in the row menu; both open the same confirmation that asks you to type the
object's name.

## Destructive actions

- A Danger zone is a faint red panel (`bg-destructive/5`, `dark:bg-destructive/10`), no border.
- Its button is a light chip with red text: shadcn `secondary` with `bg-background` in light mode
  and `dark:bg-white/10` in dark, so it sits lighter than the red panel
  and opens the confirmation; the confirm button is shadcn's `destructive` variant as shipped.

## Lists and menus

- Every list, here and in the admin panel, is one component: `Table` (`packages/ui/components/data-table.tsx`). A page gives
  it columns (header, cell, width, on which screens it hides, placeholder) and the row's menu; the header, rows, loading
  rows and the "…" and right-click menus are its own. A list in groups puts its `Head` and several `Rows` in a `ListTable`.
  It is built on shadcn's table (`components/ui/table.tsx`) through `list-table.tsx`; what is a table but not a list (ports,
  headers, live requests) uses `ListTable`. No `<table>` in a page.
- Tables: no outer box, faint row dividers, status as a dot after the name with a tooltip.
- A row's "…" menu holds only actions the row cannot do itself. Anything reachable by clicking
  the row, a tab or an inline control does not belong in it. Exception: copying the row's
  identifiers (hostname, IP), so right-clicking anywhere on the row reaches them.
- Anything copyable copies when its value is clicked; the copy icon shows the result.

- Kinds of the same thing share one table with a Type column (icon and word) and a Type filter: apps, devices, networks
  and exit nodes are all Services. No section, empty state or button of its own per kind.

## Tabs and filters

One tab bar, one toolbar, one filter control, in one order on every page: **object title → tabs → toolbar
(search, Filter, actions on the right) → applied filters as chips → the list**.

- **Tabs** are `PageTabs` (`packages/ui/components/page-tabs.tsx`), the first thing above the content they switch, never
  inside or after the search row. Use them for views of a page, including views of one list (Open / Closed)
  with their `count` (pass `count: undefined` while it loads). Tabs that are routes take `href`;
  the others take `onChange`, and their content gets `{...tabPanelProps(tab)}`. The space under a tab bar is
  `gap-6`. `ToggleGroup` is only for a choice inside a form or a player, never for views or filters.
  In a form or dialog it is `variant="segmented"`: the full width, equal parts, the inputs' height. Beside other
  controls (a section's heading, a player, a row of inputs) it is `variant="outline" spacing={0}`.
- **Toolbar** is `ListToolbar` (`packages/ui/components/list-toolbar.tsx`): `search`, `filters`, and the list's actions
  as children. Every list uses it, also when it only has a search.
- **Filters** are a `ListFilter[]` (`packages/ui/components/filters.tsx`): label, value (undefined when off), options and
  `onChange` (undefined removes it). They open from one Filter button and show as chips under the toolbar only while
  applied, so there is no "All …" option. A setting that always has a value (a period) is a `FilterChip` with `required`.

```tsx
<section className="flex flex-col gap-6">
  <PageTabs label="Terminals" tabs={[{ id: "open", title: "Open", count }, …]} value={view} onChange={setView} />
  <div {...tabPanelProps(view)} className="flex flex-col gap-3">
    <ListToolbar
      search={{ value: search, onChange: setSearch, placeholder: "Search terminals" }}
      filters={[{ key: "kind", label: "Kind", value: kind, options: { http: "HTTP" }, onChange: setKind }]}
    >
      <NewTerminalButton />
    </ListToolbar>
    <Table items={terminals} columns={…} rowKey={…} />
  </div>
</section>
```

- **Explanations** the page can do without go in an `InfoTip` (`packages/ui/components/info-tip.tsx`, the ⓘ of a
  `SectionHeading` too): it opens on hover, tap and keyboard. No sentence above a list.
- **Times** in a table are `<Time relative>`; it never wraps, so give its column at least `w-36`.

## Navigation

- Docs, Support and Status are in the account menu at the foot of the sidebar, and in ⌘K. No button of their own there.
- The sidebar is global ("All machines"). A machine page has tabs for the same sections scoped to
  that machine; each tab is a route under `/machines/<id>`.
- **One word: tunnel.** A tunnel that ends by itself is a temporary tunnel. Tunnels
  is one list, there and on a machine's page, with Live, Paused and Ended tabs (each with its count), opening on Live.
- One New tunnel dialog makes every tunnel (`components/tunnels/link-settings.tsx`): Web app or TCP / UDP, then the same fields.
- **One field style in dialogs**: a `Field` with its `FieldLabel` above and one boxed control (`Input`, `<Choice field>`,
  `<MachinePicker field>`, `fieldBox`), all of one height. A value with a caret and no box is for a page's own line.
- Pickers that can grow (machines) show a short smart list and search the server when typing.
- Every breadcrumb picker (workspace, machine) is built the same way: `CrumbPickerTrigger`
  (`packages/ui/components/crumb-picker.tsx`; the crumb brightens on hover and while open, no box), a
  popover with a search field, rows with the name on the left and one muted detail on the right
  (IP, role), and the current item in bold instead of a check. In a form or dialog the machine picker is
  a field (`<MachinePicker field>`): full width, bordered, the inputs' height.

## Motion

No view transitions (React ViewTransition, startViewTransition, ::view-transition CSS); user decision 2026-11-11.
