# Building a page

How the console and the admin panel turn [DESIGN.md](../../../DESIGN.md) into pages. Paths are in `packages/ui/` unless they
name an app.

## Which component

| For                                      | Use                                                                                                                             |
| ---------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------- |
| A list                                   | `Table` (`components/data-table.tsx`): columns, row menu, loading rows. In groups: `ListTable` with a `Head` and several `Rows` |
| A table that is no list (ports, headers) | `ListTable` (`components/list-table.tsx`)                                                                                       |
| The row above a list                     | `ListToolbar` (`components/list-toolbar.tsx`), also when it only has a search                                                   |
| Filters                                  | `ListFilter[]` (`components/filters.tsx`); one that always has a value: `FilterChip` with `required`                            |
| Views of a page                          | `PageTabs` (`components/page-tabs.tsx`); the content gets `tabPanelProps(tab)`                                                  |
| A choice in a form                       | `ToggleGroup variant="segmented"`; beside other controls `variant="outline" spacing={0}`                                        |
| The page's column                        | `SectionPage`, `MachineShell` or `PageMain`; never a `max-w-*` inside                                                           |
| A list without items                     | `Empty` with `className="py-16"`                                                                                                |
| A list that did not load                 | `LoadError` (`components/load-error.tsx`)                                                                                       |
| An explanation the page can do without   | `InfoTip` (`components/info-tip.tsx`)                                                                                           |
| A command; an address or ID              | `CommandBlock`; `CopyRow`                                                                                                       |
| A button inside text, a chip or a field  | `TextButton`                                                                                                                    |
| A destructive opener                     | `DangerButton`, in a Danger zone `DangerRow`; the confirmation is an `AlertDialog`                                              |
| A time in a table                        | `<Time relative>` in a column of at least `w-36`                                                                                |
| A panel; a large display panel           | the utilities `surface`; `surface-pattern`, with `StripedPanel` when something reaches past its edge                            |

A list page, whole:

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

## shadcn's files

`components/ui/` holds shadcn's components as the registry ships them; `shadcn.sha256` records them and CI compares. What we add is a
thin wrapper of the same name in `components/`, and everything imports that one. Choose a size where the component is used: `lg`, or
`icon-lg` for a square button. `components/sidebar.tsx` is our own version, because its Ctrl+B belongs to tmux.

## Loading

- Render the real component without its data: a `Table` without `items`, a section with its heading and buttons. Fixed text is never a
  placeholder. `components/skeletons.tsx` has `TextSkeleton` (as high as a line of its font), `SentenceSkeleton` and `ListSkeleton`.
- What only the data decides loads as it was the last time: `ListOrEmpty`, `KeptPart`, `KeptWidth` and `useCount`. This browser keeps
  counts only, never names or content.
- What every page needs is read on the server in the layout (`WithSession`), which waits 300 ms; later answers follow in the same
  response. A page adds its own first reads with `<WithSession reads={…}>`.
- CI opens every page, tab and dialog with slow answers and fails when something jumps: `RUN=loading tools/ci/job.sh console`.

## Text beside icons

The line box differs by font and browser, so centring on it drifts.

- Give the text `trim-cap` and keep `items-center` on the row. A text that can overflow also takes `truncate-x`, not `truncate`.
- A row of trimmed text has a fixed height, `h-[1lh]`, so that an optional badge does not change it.
- Texts of different sizes align with `items-baseline`; an icon inside takes `self-center`.
- `StatusDot` stands on the middle of its letters: `letters="small"` beside a machine's name, `letters="mixed"` in a mixed list.
- Never nudge with `translate` or `top`.

## Dialogs

- `DialogContent className="gap-4 sm:max-w-md"`, a `DialogTitle`, no description line. `components/add-machine-dialog.tsx` of the console is
  the model.
- A `Field` has its label, the control, then an error or one hint. Results stand under what they describe, not in the footer.
- Mount the body only while the dialog is open, so that it starts from current data.
- Next keeps visited pages mounted. Every route folder with two or more child routes has a `template.tsx` that re-exports
  `ResetWhenHidden`, so that leaving a page ends its dialogs and drafts. What must survive a reload lives in the URL.
- No view transitions.
