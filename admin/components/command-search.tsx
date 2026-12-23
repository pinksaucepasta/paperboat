"use client"

import { MagnifyingGlassIcon } from "@phosphor-icons/react"
import { useRouter } from "next/navigation"
import { useEffect, useState } from "react"
import { Command, CommandDialog, CommandEmpty, CommandGroup, CommandInput, CommandItem, CommandList } from "@/components/ui/command"
import { Kbd } from "@/components/ui/kbd"
import { useDebounced } from "@/hooks/use-debounced"
import { useApiQuery, useOperator, type Data } from "@/lib/api"
import { isSupportReference } from "@/lib/error-reference"
import { navigationFor } from "@/lib/sections"

type Found = { group: string; items: { key: string; href: string; title: string; detail?: string }[] }

/**
 * Search from any page (⌘K / Ctrl+K): a user, team or machine by email, name or id, a support reference, or a
 * page. The lists are searched on the server.
 */
export function CommandSearch() {
  const [open, setOpen] = useState(false)
  const [search, setSearch] = useState("")
  const router = useRouter()
  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key.toLowerCase() === "k" && (event.metaKey || event.ctrlKey)) {
        event.preventDefault()
        setOpen((current) => !current)
      }
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [])
  const change = (next: boolean) => {
    setOpen(next)
    if (!next) setSearch("")
  }
  return (
    <>
      <button
        type="button"
        onClick={() => setOpen(true)}
        aria-label="Search"
        data-search-open
        className="flex size-10 shrink-0 items-center justify-center gap-2 rounded-md text-sm text-muted-foreground outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 md:h-8 md:w-64 md:justify-start md:bg-surface md:px-2.5"
      >
        <MagnifyingGlassIcon className="size-5 md:size-4" />
        <span className="hidden flex-1 text-left md:block">Search</span>
        <Kbd className="hidden md:inline-flex">⌘K</Kbd>
      </button>
      <CommandDialog open={open} onOpenChange={change} title="Search" description="A user, team, machine, support reference or page" className="top-[12vh] sm:max-w-lg">
        {open && (
          <Results
            search={search}
            onSearch={setSearch}
            go={(href) => {
              change(false)
              router.push(href)
            }}
          />
        )}
      </CommandDialog>
    </>
  )
}

function Results({ search, onSearch, go }: { search: string; onSearch: (v: string) => void; go: (href: string) => void }) {
  const role = useOperator()?.role
  const typed = search.trim()
  const q = useDebounced(typed, 200)
  const people = role === "admin" || role === "support" || role === "billing"
  const path = (list: string) => `/v1/admin/${list}?q=${encodeURIComponent(q)}&limit=5`
  const users = useApiQuery<Data<"/v1/admin/accounts">>(["search", "accounts", q], q && people ? path("accounts") : null)
  const teams = useApiQuery<Data<"/v1/admin/teams">>(["search", "teams", q], q && people ? path("teams") : null)
  const machines = useApiQuery<Data<"/v1/admin/machines">>(["search", "machines", q], q && role ? path("machines") : null)
  // The three lists appear at once: one that came first would be selected, and Enter would open it instead of the first row.
  const together = q !== "" && !users.isLoading && !teams.isLoading && !machines.isLoading
  const reference = isSupportReference(typed) ? typed : ""
  const pages = (role ? navigationFor(role) : []).flatMap((group) => group.items).filter((p) => p.title.toLowerCase().includes(typed.toLowerCase()))
  const groups: Found[] = [
    { group: "Support reference", items: reference && people ? [{ key: reference, href: `/support?reference=${reference}`, title: "Look up this reference" }] : [] },
    { group: "Users", items: (together ? (users.data?.accounts ?? []) : []).map((a) => ({ key: a.id, href: `/users/${encodeURIComponent(a.id)}`, title: a.primary_email, detail: a.status === "suspended" ? "Banned" : a.display_name })) },
    { group: "Teams", items: (together ? (teams.data?.teams ?? []) : []).map((t) => ({ key: t.id, href: `/teams/${encodeURIComponent(t.id)}`, title: t.id, detail: t.suspended ? "Banned" : undefined })) },
    { group: "Machines", items: (together ? (machines.data?.machines ?? []) : []).map((m) => ({ key: m.id, href: `/machines/${encodeURIComponent(m.id)}`, title: m.alias, detail: m.id })) },
    { group: "Pages", items: pages.map((p) => ({ key: p.href, href: p.href, title: p.title })) },
  ]
  const searching = typed !== q || users.isFetching || teams.isFetching || machines.isFetching
  const failed = users.isError || teams.isError || machines.isError
  return (
    <Command shouldFilter={false} loop>
      <CommandInput autoFocus placeholder={people ? "Email, name, id or support reference" : "Machine name or id"} value={search} onValueChange={onSearch} />
      <CommandList className="max-h-[60vh]">
        <CommandEmpty>{searching ? "Searching…" : "No match."}</CommandEmpty>
        {groups.map(
          ({ group, items }) =>
            items.length > 0 && (
              <CommandGroup key={group} heading={group}>
                {items.map((item) => (
                  <CommandItem key={item.key} value={`${group}:${item.key}`} onSelect={() => go(item.href)}>
                    <span className="min-w-0 truncate">{item.title}</span>
                    {item.detail && <span className="ml-auto max-w-[40%] truncate text-xs text-muted-foreground">{item.detail}</span>}
                  </CommandItem>
                ))}
              </CommandGroup>
            ),
        )}
        {failed && <p role="alert" className="px-3 py-2 text-xs text-destructive">Some results couldn’t be loaded.</p>}
      </CommandList>
    </Command>
  )
}
