"use client"

import { useRouter } from "next/navigation"
import { useState } from "react"
import { errorHref, machineHref, regionHref, teamHref, userHref } from "@/components/links"
import { SearchButton } from "@/components/search-button"
import { Command, CommandDialog, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { useDebounced } from "@/hooks/use-debounced"
import { useApiQuery, useOperator, type Data } from "@/lib/api"
import { pagesFor } from "@/lib/sections"

type Found = Data<"/v1/admin/search">["results"][number]

const kinds: { kind: Found["kind"]; title: string; href: (found: Found) => string }[] = [
  { kind: "user", title: "Users", href: (f) => userHref(f.id) },
  { kind: "team", title: "Teams", href: (f) => teamHref(f.id) },
  { kind: "machine", title: "Machines", href: (f) => machineHref(f.id) },
  { kind: "tunnel", title: "Tunnels", href: (f) => machineHref(f.machine_id ?? "") },
  { kind: "support_reference", title: "Errors", href: (f) => errorHref(f.id) },
  { kind: "region", title: "Regions", href: (f) => regionHref(f.id) },
]

/** Search on every page (⌘K / Ctrl+K): it takes anything someone may have in hand and opens the record. */
export function CommandSearch() {
  const [open, setOpen] = useState(false)
  return (
    <>
      <SearchButton onOpen={() => setOpen(true)} onShortcut={() => setOpen((current) => !current)} />
      <CommandDialog open={open} onOpenChange={setOpen} title="Search" description="Opens a user, team, machine, tunnel, error, region or page" className="top-[12vh] sm:max-w-lg">
        {open && <Results close={() => setOpen(false)} />}
      </CommandDialog>
    </>
  )
}

function Results({ close }: { close: () => void }) {
  const router = useRouter()
  const operator = useOperator()
  const role = operator?.role
  const [search, setSearch] = useState("")
  const typed = search.trim()
  const q = useDebounced(typed, 200)
  // One letter finds everything, so the server answers from two.
  const found = useApiQuery<Data<"/v1/admin/search">>(["search", q], q.length > 1 ? `/v1/admin/search?q=${encodeURIComponent(q)}` : null)
  const results = q.length > 1 ? (found.data?.results ?? []) : []
  const pages = role ? pagesFor(role, operator?.features).filter((page) => page.title.toLowerCase().includes(typed.toLowerCase())) : []
  const groups = [
    ...kinds.map(({ kind, title, href }) => ({
      title,
      items: results.filter((f) => f.kind === kind).map((f) => ({ key: f.id, href: href(f), title: f.title, detail: f.detail })),
    })),
    { title: "Pages", items: pages.map((page) => ({ key: page.href, href: page.href, title: page.title, detail: "" })) },
  ]
  return (
    <Command shouldFilter={false} loop>
      <CommandInput autoFocus placeholder="Email, name, id, address or IP" value={search} onValueChange={setSearch} />
      <CommandList className="max-h-[60vh]">
        <CommandEmpty>{typed !== q || found.isFetching ? "Searching…" : "No match."}</CommandEmpty>
        {groups.map(
          ({ title, items }) =>
            items.length > 0 && (
              <CommandGroup key={title} heading={title}>
                {items.map((item) => (
                  <CommandItem
                    key={item.key}
                    value={`${title}:${item.key}`}
                    onSelect={() => {
                      close()
                      router.push(item.href)
                    }}
                  >
                    <span className="min-w-0 truncate">{item.title}</span>
                    {item.detail && item.detail !== item.title && <span className="ml-auto max-w-[50%] truncate text-xs text-muted-foreground">{item.detail}</span>}
                  </CommandItem>
                ))}
              </CommandGroup>
            ),
        )}
        {found.isError && (
          <p role="alert" className="px-3 py-2 text-xs text-destructive">
            Couldn’t search. Try again.
          </p>
        )}
      </CommandList>
    </Command>
  )
}
