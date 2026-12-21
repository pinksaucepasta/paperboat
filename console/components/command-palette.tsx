"use client"

import { MagnifyingGlassIcon, UserCircleIcon } from "@phosphor-icons/react"
import { useRouter } from "next/navigation"
import { useEffect, useSyncExternalStore } from "react"
import { useDebounced } from "@/hooks/use-debounced"
import { machineListQuery } from "@/lib/machine-list"
import { machineSearchQuery, useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { navigationGroups } from "@/lib/sections"
import { MachineOptionLabel } from "@/components/machine-status"
import {
  Command,
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandList,
} from "@/components/ui/command"
import { Kbd } from "@/components/ui/kbd"
import { useShellState } from "@/lib/use-shell-state"

/** The shortcut as this computer's keyboard names it; the server cannot know, so ⌘K until hydrated. */
const useShortcut = () =>
  useSyncExternalStore(
    () => () => {},
    () => (/Mac|iPhone|iPad/.test(navigator.platform) ? "⌘K" : "Ctrl K"),
    () => "⌘K",
  )

const pages = navigationGroups.flatMap((group) => group.items)

/** ⌘K / Ctrl+K: jump to any page or machine. Machine search runs on the server, so size does not matter. */
export function CommandPalette() {
  const [open, setOpen] = useShellState("command-palette.tsx:open", false)
  const [search, setSearch] = useShellState("command-palette.tsx:search", "")
  const query = useDebounced(search.trim(), 200)
  const router = useRouter()
  const shortcut = useShortcut()
  const workspace = useWorkspace()
  // Without a search: the first page in name order (revoked left out by the server), not every machine.
  const page = useApiQuery({ ...machineListQuery(workspace?.id ?? "", "", {}, 1), enabled: open && Boolean(workspace) })
  const results = useApiQuery({
    ...machineSearchQuery(workspace?.id ?? "", query),
    enabled: open && Boolean(workspace) && query.length > 0,
    placeholderData: (previous) => previous,
  })

  useEffect(() => {
    const onKey = (event: KeyboardEvent) => {
      if (event.key.toLowerCase() === "k" && (event.metaKey || event.ctrlKey)) {
        event.preventDefault()
        setOpen((current) => !current)
      }
    }
    window.addEventListener("keydown", onKey)
    return () => window.removeEventListener("keydown", onKey)
  }, [setOpen])

  const go = (href: string) => {
    setOpen(false)
    setSearch("")
    router.push(href)
  }

  const needle = search.trim().toLowerCase()
  const matchingPages = pages.filter((section) => !needle || section.title.toLowerCase().includes(needle))
  const machines: Machine[] = query ? (results.data?.items ?? []) : (page.data?.items.slice(0, 5) ?? [])

  return (
    <>
      <button
        type="button"
        onClick={() => setOpen(true)}
        className="flex h-8 items-center gap-2 rounded-md px-2 text-sm text-muted-foreground transition-colors outline-none hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/30 md:w-60 md:bg-surface md:px-2.5"
        aria-label="Search"
      >
        <MagnifyingGlassIcon className="size-4" />
        <span className="hidden flex-1 text-left md:inline">Search</span>
        <Kbd className="hidden md:inline-flex">{shortcut}</Kbd>
      </button>
      <CommandDialog
        open={open}
        onOpenChange={(next) => {
          setOpen(next)
          if (!next) setSearch("")
        }}
        title="Search"
        description="Jump to a page or machine"
        className="top-[12vh]"
      >
        <Command shouldFilter={false}>
          <CommandInput placeholder="Search pages and machines" value={search} onValueChange={setSearch} />
          <CommandList className="max-h-96">
            <CommandEmpty>{results.isFetching ? "Searching…" : "Nothing found"}</CommandEmpty>
            {machines.length > 0 && (
              <CommandGroup heading="Machines">
                {machines.map((machine) => (
                  <CommandItem
                    key={machine.id}
                    value={`machine:${machine.id}`}
                    onSelect={() => go(`/machines/${machine.id}`)}
                  >
                    <MachineOptionLabel machine={machine} />
                  </CommandItem>
                ))}
              </CommandGroup>
            )}
            {matchingPages.length > 0 && (
              <CommandGroup heading="Pages">
                {matchingPages.map(({ href, title, icon: Icon }) => (
                  <CommandItem key={href} value={`page:${href}`} onSelect={() => go(href)}>
                    <Icon className="text-muted-foreground" />
                    {title}
                  </CommandItem>
                ))}
                {(!needle || "account".includes(needle)) && (
                  <CommandItem value="page:/account" onSelect={() => go("/account")}>
                    <UserCircleIcon className="text-muted-foreground" />
                    Account
                  </CommandItem>
                )}
              </CommandGroup>
            )}
          </CommandList>
        </Command>
      </CommandDialog>
    </>
  )
}
