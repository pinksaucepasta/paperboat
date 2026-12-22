"use client"

import { MagnifyingGlassIcon, XIcon } from "@phosphor-icons/react"
import { useMutation, type UseMutationOptions } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { createContext, Suspense, useContext, useEffect, useEffectEvent, useState } from "react"
import { useMachine, useMachines, type Machine } from "@/lib/api"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/ui/alert-dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/ui/input"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/ui/input-group"
import { ErrorMessage } from "@/components/error-reference"
import { FilterChip, FilterMenu, type ListFilter } from "@/components/filters"
import { Skeleton } from "@/components/ui/skeleton"
import { cn } from "@/lib/utils"

/*
 * Pieces shared by the machine-scoped lists (Terminals, Previews, Tunnels), so they look and
 * behave the same: the toolbar (search, filters, actions), the machine scope, and the
 * confirmation for destructive row actions.
 */

/** `?machine=`, as `UrlScope` reads it; null outside one (machine tabs pass their machine instead). */
const PickedMachine = createContext<string | null>(null)
/** `?view=`, as `UrlScope` reads it (the Terminals page opens on Recordings from a link). */
const PickedView = createContext<string | null>(null)
/** The whole query string, as `UrlScope` reads it; null in the static shell, which cannot know it. */
const UrlParams = createContext<URLSearchParams | null>(null)

export const usePickedView = () => useContext(PickedView)

/**
 * Reads `?machine=` for the lists inside. A prerender can't know it, so the static shell renders the
 * same lists with no machine picked (their own loading state) instead of an empty page, and the
 * server's per-request render fills in the real one.
 */
export function UrlScope({ children }: { children: React.ReactNode }) {
  return (
    <Suspense fallback={children}>
      <FromUrl>{children}</FromUrl>
    </Suspense>
  )
}

function FromUrl({ children }: { children: React.ReactNode }) {
  const params = useSearchParams()
  return (
    <UrlParams value={params}>
      <PickedMachine value={params.get("machine")}>
        <PickedView value={params.get("view")}>{children}</PickedView>
      </PickedMachine>
    </UrlParams>
  )
}

/** `UrlScope` for a page that already read its address: `search` is the query string. */
export function UrlValues({ search, children }: { search: string; children: React.ReactNode }) {
  return <UrlParams value={new URLSearchParams(search)}>{children}</UrlParams>
}

const urlOpened = "pb:url-opened"

/** Search (⌘K) opened another view of the page you are on: the filters kept in the URL take their values from `href`. */
export function openedUrl(href: string) {
  window.dispatchEvent(new CustomEvent(urlOpened, { detail: new URL(href, window.location.href).search }))
}

/** Calls `open` with the query string each time `openedUrl` opens another view of this page. */
export function useOpenedUrl(open: (search: string) => void, enabled = true) {
  const opened = useEffectEvent(open)
  useEffect(() => {
    if (!enabled) return
    const listener = (event: Event) => opened((event as CustomEvent<string>).detail)
    window.addEventListener(urlOpened, listener)
    return () => window.removeEventListener(urlOpened, listener)
  }, [enabled])
}

/**
 * A filter that lives in the URL (`?key=value`, absent at its default). Next shows the static shell
 * of a page first on a client navigation and swaps in the server-rendered page a second or two
 * later, which remounts it: plain state chosen meanwhile would be lost, the URL is not. Needs `UrlScope`.
 */
export function useUrlFilter(key: string, initial: string): [string, (value: string) => void] {
  return useUrlState(
    (params) => params.get(key) ?? initial,
    (value, params) => (value === initial ? params.delete(key) : params.set(key, value)),
  )
}

/**
 * What a link to this page asks for once (`?key=value`), until `done`. Next keeps a visited page's state, so a second
 * link to it is noticed by the query string changing, not by the page starting again.
 */
export function useUrlRequest(key: string): [string, () => void] {
  const linked = useContext(UrlParams)?.get(key) ?? ""
  const [seen, setSeen] = useState(linked)
  const [asked, setAsked] = useState(linked)
  if (linked !== seen) {
    setSeen(linked)
    setAsked(linked)
  }
  return [
    asked,
    () => {
      setAsked("")
      const url = new URL(window.location.href)
      url.searchParams.delete(key)
      window.history.replaceState(null, "", url)
    },
  ]
}

/**
 * Several filters kept in the URL together, like `useUrlFilter`: `read` takes them from the query
 * string, `write` puts them back (leaving other keys alone). Needs `UrlScope`.
 */
export function useUrlState<T>(
  read: (params: URLSearchParams) => T,
  write: (value: T, params: URLSearchParams) => void,
): [T, (value: T) => void] {
  const params = useContext(UrlParams)
  const [value, setValue] = useState(() => read(new URLSearchParams(params?.toString())))
  useOpenedUrl((search) => setValue(read(new URLSearchParams(search))), params !== null)
  return [
    value,
    (next) => {
      setValue(next)
      if (!params) return
      const url = new URL(window.location.href)
      write(next, url.searchParams)
      window.history.replaceState(null, "", url)
    },
  ]
}

/**
 * The machine a list is narrowed to: the machine page's own tab, or the machine picked in the
 * section header (`?machine=`). `machine` is undefined while the machines load or for a machine
 * outside this workspace; `scope` still filters by its ID.
 */
export function useListScope(tabMachine?: Machine) {
  const picked = useContext(PickedMachine)
  const found = useMachine(tabMachine ? null : picked).data
  return { scope: tabMachine?.id ?? picked, machine: tabMachine ?? found }
}

/** Names the machine of a row that carries only its id (tunnels, previews); a placeholder until the machines are in. */
export function useMachineAlias() {
  const machines = useMachines()
  return function aliasOf(id: string): React.ReactNode {
    if (machines.isPending) return <Skeleton className="inline-block h-2.5 w-16 align-middle" />
    return machines.data?.find((entry) => entry.id === id)?.alias
  }
}

export function SearchField({
  value,
  onChange,
  placeholder,
}: {
  value: string
  onChange: (value: string) => void
  placeholder: string
}) {
  return (
    <InputGroup className="h-8 max-w-sm border-transparent bg-surface dark:bg-surface">
      <InputGroupAddon>
        <MagnifyingGlassIcon className="size-4" />
      </InputGroupAddon>
      <InputGroupInput
        className="md:text-sm"
        placeholder={placeholder}
        value={value}
        onChange={(event) => onChange(event.target.value)}
        spellCheck={false}
      />
      {value && (
        <InputGroupAddon align="inline-end">
          <button
            type="button"
            aria-label="Clear search"
            onClick={() => onChange("")}
            className="text-muted-foreground outline-none hover:text-foreground"
          >
            <XIcon className="size-3.5" />
          </button>
        </InputGroupAddon>
      )}
    </InputGroup>
  )
}

/**
 * The row above every list (DESIGN.md, Tabs and filters): search, Filter, and the list's actions on the right;
 * the applied filters are chips on the line below, with `summary` after them ("12 machines"). On a phone the
 * search takes its own line when the controls beside it need the room.
 */
export function ListToolbar({
  search,
  filters = [],
  summary,
  children,
}: {
  search?: { value: string; onChange: (value: string) => void; placeholder: string }
  filters?: ListFilter[]
  summary?: React.ReactNode
  /** The list's actions, at the right end. */
  children?: React.ReactNode
}) {
  const applied = filters.filter((filter) => filter.value)
  const menu = filters.some((filter) => !filter.required)
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        {search && (
          <div className={cn("sm:w-auto sm:max-w-sm sm:flex-1", menu && children ? "w-full" : "min-w-0 flex-1 basis-52")}>
            <SearchField {...search} />
          </div>
        )}
        {menu && <FilterMenu filters={filters} />}
        {children && <div className="ml-auto flex shrink-0 items-center gap-2">{children}</div>}
      </div>
      {applied.length > 0 && (
        <div className="flex flex-wrap items-center gap-2" data-applied-filters>
          {applied.map((filter) => (
            <FilterChip key={filter.key} filter={filter} />
          ))}
          {summary && <span className="px-1 text-xs text-muted-foreground tabular-nums">{summary}</span>}
        </div>
      )}
    </div>
  )
}

/**
 * Confirms a destructive action and runs it. The dialog stays open while it runs and shows the
 * server's error in place if it fails, so nothing looks done before it is. Removing an object
 * for good passes `confirmName`, which must be typed first (DESIGN.md: Danger zone).
 */
export function ConfirmAction<TData>({
  open,
  onOpenChange,
  title,
  description,
  action,
  pending,
  mutation,
  confirmName,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description: React.ReactNode
  action: string
  pending: string
  mutation: UseMutationOptions<TData, Error, void>
  confirmName?: string
}) {
  const [typed, setTyped] = useState("")
  const confirmed = !confirmName || typed.trim() === confirmName
  const run = useMutation({
    ...mutation,
    onSuccess: async (...args) => {
      await mutation.onSuccess?.(...args)
      onOpenChange(false)
    },
  })
  return (
    <AlertDialog
      open={open}
      onOpenChange={(next) => {
        if (run.isPending) return
        if (!next) {
          run.reset()
          setTyped("")
        }
        onOpenChange(next)
      }}
    >
      <AlertDialogContent>
        <AlertDialogHeader>
          <AlertDialogTitle>{title}</AlertDialogTitle>
          <AlertDialogDescription>{description}</AlertDialogDescription>
        </AlertDialogHeader>
        {confirmName && (
          <form
            onSubmit={(event) => {
              event.preventDefault()
              if (confirmed) run.mutate()
            }}
          >
            <Field className="gap-1.5">
              <FieldLabel htmlFor="confirm-name" className="font-normal text-muted-foreground">
                Type <span className="font-mono font-medium text-foreground">{confirmName}</span> to confirm
              </FieldLabel>
              <Input
                id="confirm-name"
                autoFocus
                value={typed}
                onChange={(event) => setTyped(event.target.value)}
                autoComplete="off"
                spellCheck={false}
              />
            </Field>
          </form>
        )}
        {run.isError && (
          <p className="text-sm text-destructive">
            <ErrorMessage error={run.error} />
          </p>
        )}
        <AlertDialogFooter>
          <AlertDialogCancel disabled={run.isPending}>Cancel</AlertDialogCancel>
          <AlertDialogAction
            variant="destructive"
            disabled={!confirmed || run.isPending}
            onClick={(event) => {
              event.preventDefault()
              if (confirmed) run.mutate()
            }}
          >
            {run.isPending ? pending : action}
          </AlertDialogAction>
        </AlertDialogFooter>
      </AlertDialogContent>
    </AlertDialog>
  )
}
