"use client"

import { MagnifyingGlassIcon, XIcon } from "@phosphor-icons/react"
import { useMutation, type UseMutationOptions } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { createContext, Suspense, useContext, useEffect, useEffectEvent, useLayoutEffect, useState } from "react"
import {
  AlertDialog,
  AlertDialogAction,
  AlertDialogCancel,
  AlertDialogContent,
  AlertDialogDescription,
  AlertDialogFooter,
  AlertDialogHeader,
  AlertDialogTitle,
} from "@/components/alert-dialog"
import { Field, FieldLabel } from "@/components/ui/field"
import { Input } from "@/components/input"
import { InputGroup, InputGroupAddon, InputGroupInput } from "@/components/input-group"
import { ErrorMessage } from "@/components/error-reference"
import { Part } from "@/components/part"
import { FilterChip, FilterMenu, type ListFilter } from "@/components/filters"
import { TextButton } from "@/components/text-button"
import { replaceParams } from "@/lib/replace-params"
import { cn } from "@/lib/utils"

/*
 * Pieces shared by the lists, so they look and behave the same: the toolbar (search, filters, actions),
 * the filters kept in the URL, and the confirmation for destructive row actions.
 */

/** The whole query string, as `UrlScope` reads it; null in the static shell, which cannot know it. */
const UrlParams = createContext<URLSearchParams | null>(null)

/** `?key=`, as `UrlScope` reads it; null when it is absent and outside a scope. */
export const useUrlValue = (key: string) => useContext(UrlParams)?.get(key) ?? null

/**
 * Reads the query string for the lists inside. A prerender can't know it, so the static shell renders the
 * same lists with nothing picked (their own loading state) instead of an empty page, and the
 * server's per-request render fills in the real one.
 */
export function UrlScope({ children }: { children: React.ReactNode }) {
  return (
    <Part fallback={children}>
      <FromUrl>{children}</FromUrl>
    </Part>
  )
}

/**
 * A page that is left starts again while hidden (ResetWhenHidden), when the address is the next page's. Once it is shown
 * again, before it is painted, what is inside starts again with its own: a list that only took its search would still draw
 * the rows of the other one first (useDeferredValue).
 */
function FromUrl({ children }: { children: React.ReactNode }) {
  const params = useSearchParams()
  const [drawn, setDrawn] = useState(params.toString())
  const shown = useEffectEvent(() => setDrawn(params.toString()))
  // eslint-disable-next-line react-hooks/set-state-in-effect -- the address is another one than when this was drawn
  useLayoutEffect(() => shown(), [])
  return (
    <UrlParams key={drawn} value={params}>
      {children}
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
      replaceParams((params) => params.delete(key))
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
      if (params) replaceParams((now) => write(next, now))
    },
  ]
}

export function SearchField({
  value,
  onChange,
  placeholder,
  wide,
}: {
  value: string
  onChange: (value: string) => void
  placeholder: string
  /** As wide as the dialog's other fields. */
  wide?: boolean
}) {
  return (
    <InputGroup className={cn("h-8 border-transparent bg-surface dark:bg-surface", !wide && "max-w-sm")}>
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
          <TextButton
            aria-label="Clear search"
            onClick={() => onChange("")}
            className="text-muted-foreground outline-none hover:text-foreground"
          >
            <XIcon className="size-3.5" />
          </TextButton>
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
  searchField,
  filters = [],
  summary,
  children,
}: {
  search?: { value: string; onChange: (value: string) => void; placeholder: string }
  /** A search field of the page's own, in the place of `search`. */
  searchField?: React.ReactNode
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
        {(search || searchField) && (
          <div
            className={cn("sm:w-auto sm:max-w-sm sm:flex-1", menu && children ? "w-full" : "min-w-0 flex-1 basis-52")}
          >
            {searchField ?? (search && <SearchField {...search} />)}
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
  destructive = true,
}: {
  open: boolean
  onOpenChange: (open: boolean) => void
  title: string
  description: React.ReactNode
  action: string
  pending: string
  mutation: UseMutationOptions<TData, Error, void>
  confirmName?: string
  /** False: it buys or allows something instead of taking it away. */
  destructive?: boolean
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
            variant={destructive ? "destructive" : undefined}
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
