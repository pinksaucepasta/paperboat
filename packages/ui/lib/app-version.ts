import { hasHeldWork } from "@/lib/keep-page"

export const BUILD_HEADER = "x-paperboat-build"
export const STORAGE_KEY = "pb-app-version"
const MAX_REMEMBERED = 20

/** Per-tab record kept across reloads so a/b deploys never loop or revert to an older build this tab already left. */
export type VersionState = {
  older: string[]
  tried: string[]
  from?: string
}

type StorageLike = Pick<Storage, "getItem" | "setItem">

const emptyState = (): VersionState => ({ older: [], tried: [] })

const listOf = (value: unknown): string[] =>
  Array.isArray(value) ? value.filter((item): item is string => typeof item === "string" && item.length > 0) : []

const appendBounded = (list: string[], value: string): string[] =>
  [...list.filter((item) => item !== value), value].slice(-MAX_REMEMBERED)

/** Reads the tab's reload record, or null when storage is unavailable (never reload without loop protection). */
export function readVersionState(storage: StorageLike | undefined): VersionState | null {
  if (!storage) return null
  try {
    const raw = storage.getItem(STORAGE_KEY)
    if (!raw) return emptyState()
    const parsed = JSON.parse(raw) as Partial<VersionState> | null
    if (!parsed || typeof parsed !== "object") return emptyState()
    return {
      older: listOf(parsed.older),
      tried: listOf(parsed.tried),
      ...(typeof parsed.from === "string" && parsed.from.length > 0 ? { from: parsed.from } : {}),
    }
  } catch {
    return null
  }
}

function writeVersionState(storage: StorageLike | undefined, state: VersionState): boolean {
  if (!storage) return false
  try {
    storage.setItem(STORAGE_KEY, JSON.stringify(state))
    return true
  } catch {
    return false
  }
}

/**
 * After a reload we triggered, records the build we left as older only if this load actually landed on a different
 * build; landing on the same build (a/b overlap) clears `from` and leaves the target in `tried`.
 */
export function reconcileBuild(current: string, storage: StorageLike | undefined): void {
  if (!current) return
  const state = readVersionState(storage)
  if (!state?.from) return
  const older = state.from !== current ? appendBounded(state.older, state.from) : state.older
  writeVersionState(storage, { older, tried: state.tried })
}

/** True when `seen` is a different build this tab neither left behind nor already reloaded for. */
export function shouldQueueBuild(current: string, seen: string | null | undefined, state: VersionState): boolean {
  return Boolean(current && seen && seen !== current && !state.older.includes(seen) && !state.tried.includes(seen))
}

export type VersionTrackerOptions = {
  current: () => string
  storage: () => StorageLike | undefined
  online: () => boolean
  busy: () => boolean
  reload: () => void
}

/** Tracks a newer server build heard on normal responses and reloads once when the tab is idle and moves or returns. */
export function createVersionTracker(options: VersionTrackerOptions) {
  let pending: string | undefined

  const init = () => {
    reconcileBuild(options.current(), options.storage())
  }

  const note = (seen: string | null | undefined) => {
    const current = options.current()
    const state = readVersionState(options.storage())
    if (!state) return
    if (shouldQueueBuild(current, seen, state)) pending = seen!
  }

  const apply = (navigate?: () => void): boolean => {
    const current = options.current()
    const target = pending
    if (!current || !target || target === current) return false
    if (!options.online() || options.busy()) return false
    const storage = options.storage()
    const state = readVersionState(storage)
    if (!state || !shouldQueueBuild(current, target, state)) {
      pending = undefined
      return false
    }
    if (!writeVersionState(storage, { older: state.older, tried: appendBounded(state.tried, target), from: current }))
      return false
    pending = undefined
    if (navigate) navigate()
    else options.reload()
    return true
  }

  return { init, note, apply, pendingBuild: () => pending }
}

const dirtyFields = new Set<Element>()
const baselines = new WeakMap<Element, string | boolean>()

const isEditableField = (
  target: EventTarget | null,
): target is HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement | HTMLElement => {
  if (typeof HTMLElement === "undefined" || !(target instanceof HTMLElement)) return false
  if (target instanceof HTMLInputElement) {
    return !["hidden", "submit", "button", "reset"].includes(target.type)
  }
  return target instanceof HTMLTextAreaElement || target instanceof HTMLSelectElement || target.isContentEditable
}

const fieldValue = (el: HTMLElement): string | boolean => {
  if (el instanceof HTMLInputElement) {
    return el.type === "checkbox" || el.type === "radio" ? el.checked : el.value
  }
  if (el instanceof HTMLTextAreaElement || el instanceof HTMLSelectElement) return el.value
  return el.textContent ?? ""
}

const fieldDefaultValue = (el: HTMLElement): string | boolean => {
  if (el instanceof HTMLInputElement) {
    return el.type === "checkbox" || el.type === "radio" ? el.defaultChecked : el.defaultValue
  }
  if (el instanceof HTMLTextAreaElement) return el.defaultValue
  if (el instanceof HTMLSelectElement) {
    return [...el.options].find((option) => option.defaultSelected)?.value ?? el.options[0]?.value ?? ""
  }
  return ""
}

const inFormOrDialog = (el: HTMLElement) => Boolean(el.closest('form, [role="dialog"], [role="alertdialog"]'))

const isVisible = (el: Element): boolean => {
  if (!el.isConnected) return false
  if (typeof (el as HTMLElement).checkVisibility === "function") return (el as HTMLElement).checkVisibility()
  return el.getClientRects().length > 0
}

const hasVisible = (doc: Document, selector: string) => {
  for (const el of doc.querySelectorAll(selector)) {
    if (isVisible(el)) return true
  }
  return false
}

/** True when reloading would interrupt an open terminal, unsaved form/dialog input, an upload/download, or a recording. */
export function isPageBusy(
  doc: Document | undefined = typeof document === "undefined" ? undefined : document,
): boolean {
  if (hasHeldWork()) return true
  if (!doc) return false
  if (
    hasVisible(
      doc,
      '[data-terminal-phase]:not([data-terminal-phase="closed"]):not([data-terminal-phase="denied"]):not([data-terminal-phase="limit"])',
    )
  )
    return true
  if (hasVisible(doc, "[data-recording-player][data-playing]")) return true
  if (hasVisible(doc, "[data-unsaved]")) return true
  for (const el of dirtyFields) {
    if (!el.isConnected) {
      dirtyFields.delete(el)
      continue
    }
    if (isVisible(el)) return true
  }
  return false
}

const browserTracker = createVersionTracker({
  current: () => process.env.NEXT_PUBLIC_SENTRY_RELEASE ?? "",
  storage: () => (typeof window === "undefined" ? undefined : window.sessionStorage),
  online: () => typeof navigator === "undefined" || navigator.onLine !== false,
  busy: () => isPageBusy(),
  reload: () => window.location.reload(),
})

/** Records the server build carried on any same-origin response the page received anyway. */
export function noteBuildHeader(response: Pick<Response, "headers"> | undefined): void {
  if (typeof window === "undefined") return
  browserTracker.note(response?.headers?.get?.(BUILD_HEADER))
}

/** Watches form/dialog edits, tab returns, and link clicks so an idle tab loads a new build once. */
export function watchAppVersion(): () => void {
  if (typeof window === "undefined" || typeof document === "undefined") return () => {}
  browserTracker.init()

  const onFocusIn = (event: Event) => {
    const target = event.target
    if (!isEditableField(target) || !inFormOrDialog(target)) return
    if (!baselines.has(target)) baselines.set(target, fieldValue(target))
  }

  const onEdit = (event: Event) => {
    const target = event.target
    if (!isEditableField(target) || !inFormOrDialog(target)) return
    if (!baselines.has(target)) baselines.set(target, fieldDefaultValue(target))
    if (fieldValue(target) !== baselines.get(target)) dirtyFields.add(target)
    else dirtyFields.delete(target)
  }

  const onReset = (event: Event) => {
    const form = event.target
    if (!(form instanceof HTMLFormElement)) return
    for (const el of dirtyFields) {
      if (form.contains(el)) {
        dirtyFields.delete(el)
        baselines.delete(el)
      }
    }
  }

  const onClick = (event: MouseEvent) => {
    if (
      event.defaultPrevented ||
      event.button !== 0 ||
      event.metaKey ||
      event.ctrlKey ||
      event.shiftKey ||
      event.altKey
    )
      return
    const anchor = (event.target as Element | null)?.closest?.("a[href]") as HTMLAnchorElement | null
    if (!anchor || anchor.hasAttribute("download") || (anchor.target && anchor.target !== "_self")) return
    const url = new URL(anchor.href, window.location.href)
    if (url.origin !== window.location.origin) return
    if (url.pathname === window.location.pathname && url.search === window.location.search) return
    browserTracker.apply(() => {
      event.preventDefault()
      window.location.assign(url.href)
    })
  }

  const onPopState = () => void browserTracker.apply()
  const onVisibility = () => {
    if (document.visibilityState === "visible") browserTracker.apply()
  }

  let blurred = false
  const onBlur = () => {
    blurred = true
  }
  const onFocus = () => {
    if (!blurred) return
    blurred = false
    browserTracker.apply()
  }

  document.addEventListener("focusin", onFocusIn, true)
  document.addEventListener("input", onEdit, true)
  document.addEventListener("change", onEdit, true)
  document.addEventListener("reset", onReset, true)
  document.addEventListener("click", onClick, true)
  document.addEventListener("visibilitychange", onVisibility)
  window.addEventListener("popstate", onPopState)
  window.addEventListener("blur", onBlur)
  window.addEventListener("focus", onFocus)

  return () => {
    document.removeEventListener("focusin", onFocusIn, true)
    document.removeEventListener("input", onEdit, true)
    document.removeEventListener("change", onEdit, true)
    document.removeEventListener("reset", onReset, true)
    document.removeEventListener("click", onClick, true)
    document.removeEventListener("visibilitychange", onVisibility)
    window.removeEventListener("popstate", onPopState)
    window.removeEventListener("blur", onBlur)
    window.removeEventListener("focus", onFocus)
  }
}
