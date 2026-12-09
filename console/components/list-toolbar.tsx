"use client"

import { MagnifyingGlassIcon, XIcon } from "@phosphor-icons/react"
import { useMutation, type UseMutationOptions } from "@tanstack/react-query"
import { useSearchParams } from "next/navigation"
import { createContext, Suspense, useContext, useState } from "react"
import { useMachines, type Machine } from "@/lib/api"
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
import { Skeleton } from "@/components/ui/skeleton"
import { ToggleGroup, ToggleGroupItem } from "@/components/ui/toggle-group"
import { ErrorMessage } from "@/components/error-reference"

/*
 * Pieces shared by the machine-scoped lists (Terminals, Previews, Tunnels), so they look and
 * behave the same: the search field, the view toggle with counts, the machine scope, and the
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

/**
 * A filter that lives in the URL (`?key=value`, absent at its default). Next shows the static shell
 * of a page first on a client navigation and swaps in the server-rendered page a second or two
 * later, which remounts it: plain state chosen meanwhile would be lost, the URL is not. Needs `UrlScope`.
 */
export function useUrlFilter(key: string, initial: string): [string, (value: string) => void] {
  const params = useContext(UrlParams)
  const [value, setValue] = useState(params?.get(key) ?? initial)
  return [
    value,
    (next) => {
      setValue(next)
      if (!params) return
      const url = new URL(window.location.href)
      if (next === initial) url.searchParams.delete(key)
      else url.searchParams.set(key, next)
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
  const machines = useMachines()
  const scope = tabMachine?.id ?? picked
  const machine = tabMachine ?? machines.data?.find((entry) => entry.id === picked)
  const aliasOf = (id: string) => machines.data?.find((entry) => entry.id === id)?.alias
  return { scope, machine, aliasOf }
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

/** Two or three views of one list (Open / Closed, Live / Ended) with their counts. */
export function ViewToggle<View extends string>({
  value,
  onChange,
  views,
}: {
  value: View
  onChange: (view: View) => void
  views: { value: View; label: string; count?: number }[]
}) {
  return (
    <ToggleGroup
      value={[value]}
      onValueChange={(next) => next[0] && onChange(next[0] as View)}
      variant="outline"
      spacing={0}
    >
      {views.map((view) => (
        <ToggleGroupItem key={view.value} value={view.value} className="gap-1.5">
          {view.label}{" "}
          {"count" in view && view.count === undefined ? (
            // The count is coming: hold its place so the toggle doesn't widen when it lands.
            <Skeleton className="h-2.5 w-3" />
          ) : (
            <span className="text-muted-foreground tabular-nums">{view.count ?? ""}</span>
          )}
        </ToggleGroupItem>
      ))}
    </ToggleGroup>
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
