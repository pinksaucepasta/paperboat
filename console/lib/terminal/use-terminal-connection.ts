"use client"

import "@wterm/dom/css"

import { WTerm, type SearchState } from "@wterm/dom"
import type { GhosttyCore } from "@wterm/ghostty"
import { useCallback, useEffect, useRef, useState } from "react"
import { api, ApiError, type Data } from "@/lib/api"
import { keepPage } from "@/lib/keep-page"
import { reportShownError } from "@/lib/sentry-report"
import { terminalFailure } from "@/lib/terminal/terminal-failure"
import { copyKeys, focusTerminal } from "@/lib/terminal/copy-keys"
import { loadGhosttyCores, resizeAsConpty } from "@/lib/terminal/ghostty-core"
import { historyCoreOptions } from "@/lib/terminal/history"
import { loadTerminalGlyphs } from "@/lib/terminal/glyphs"
import { guestApi } from "@/lib/terminal/queries"
import { identityMatchesPin, type RootPin } from "@/lib/terminal/browser-root-key"
import type { components } from "@/lib/api-schema"
import { droppedFiles, filesFor } from "@/lib/folder-upload"
import { openBrowserConnection, type Ticket, type TerminalRole } from "@/lib/terminal/inbox-upload"
import {
  loadBrowserTerminal,
  WorkerStopped,
  type BrowserTerminalAPI,
  type BrowserTerminalEvent,
} from "@/lib/terminal/browser-terminal-wasm"
import {
  classifyFilePaste,
  FilePasteError,
  FilePasteUploader,
  filePasteMessage,
  pasteLineCount,
  pastedAsOneLine,
  terminalPasteText,
  type FilePasteProgress,
} from "@/lib/terminal/file-paste"
import {
  applyMobileModifiers,
  mobileKeySequence,
  optionKeySequence,
  noMobileModifiers,
  type MobileKey,
  type MobileModifiers,
} from "@/lib/terminal/mobile-keys"
import { HeldInput, holdsInput } from "@/lib/terminal/held-input"
import {
  applyAttachedScreen,
  attachOutcome,
  drawsOwnSize,
  onlyWindow,
  sameSize,
  sizedElsewhere,
  terminalText,
  type TerminalSize,
} from "@/lib/terminal/reattach"
import { detailsOf, type TerminalDetails } from "@/lib/terminal/details"
import { useTerminalHistory } from "@/lib/terminal/use-terminal-history"
import { createLivenessProbe } from "@/lib/terminal/liveness-probe"
import {
  endedMessage,
  nextReconnectDelay,
  reconnectWait,
  terminalCloseCodes,
  ticketCloseCode,
  workerCloseCode,
} from "@/lib/terminal/close-codes"
import { terminalThemeColors, type TerminalTheme } from "@/lib/terminal/themes"

/**
 * The browser terminal's connection: an end-to-end encrypted channel to the machine (WASM worker), Ghostty's VT core and
 * wterm's renderer. The renderer depends on nothing of the session, so a shell still starting can be shown: with an
 * empty session id it takes keys at once and connects when the id arrives. To switch sessions, mount again (a `key`).
 */

export type TerminalSession = Data<"/v1/terminal-sessions/{session_id}/sharing">
export type { TerminalRole }
export type TerminalPhase =
  | "loading"
  | "connecting"
  | "attached"
  | "reconnecting"
  | "denied"
  | "closed"
  | "transport-error"
  /** The plan's browser-terminal limit is reached: `limit` holds the server's refusal. */
  | "limit"

const offlineMessage = "You are offline. Reconnecting when the network is back."
/** Why a reconnect is happening: while offline, that is the reason. */
const reconnectReason = (message: string) =>
  typeof navigator !== "undefined" && !navigator.onLine ? offlineMessage : message

/** Accepted close requests cannot be reopened before the runtime confirms them. */
export function terminalCanAttach(session: Pick<TerminalSession, "state" | "desired_state">): boolean {
  return session.desired_state === "open" && ["running", "unavailable"].includes(session.state)
}

function normalizeSequence(value: string): string {
  if (!/^\d{1,20}$/.test(value)) throw new Error("The terminal returned an invalid sequence number.")
  return value.replace(/^0+(?=\d)/, "")
}

function compareSequence(left: string, right: string): number {
  const a = normalizeSequence(left)
  const b = normalizeSequence(right)
  if (a.length !== b.length) return a.length < b.length ? -1 : 1
  return a === b ? 0 : a < b ? -1 : 1
}

function subtractSequence(left: string, right: string): string {
  const a = normalizeSequence(left)
  const b = normalizeSequence(right)
  if (compareSequence(a, b) < 0) throw new Error("Terminal output sequences moved backwards.")
  let borrow = 0
  let result = ""
  for (let offset = 0; offset < a.length; offset++) {
    const aIndex = a.length - 1 - offset
    const bIndex = b.length - 1 - offset
    let digit = Number(a[aIndex]) - borrow - (bIndex >= 0 ? Number(b[bIndex]) : 0)
    borrow = digit < 0 ? 1 : 0
    if (digit < 0) digit += 10
    result = String(digit) + result
  }
  return result.replace(/^0+(?=\d)/, "")
}

function sequenceOffset(later: string, earlier: string): number {
  const difference = subtractSequence(later, earlier)
  return difference.length > 7 ? Number.MAX_SAFE_INTEGER : Number(difference)
}

function apiErrorMessage(error: unknown): string {
  if (error instanceof ApiError) {
    if (error.status === 401) return "Your sign-in expired. Sign in again before opening this terminal."
    if (error.code === "terminal_session_closed")
      return "This terminal is closing, closed, or failed. Check its details before retrying."
    if (error.status === 403 || error.status === 404)
      return "This terminal is unavailable or your access has changed. Ask the owner."
    return "The terminal service could not be reached. You can retry safely."
  }
  return error instanceof Error ? error.message : "The terminal could not be opened."
}

const guestDeniedMessage =
  "This terminal is no longer shared with you, or its code has expired or been replaced. Ask its owner."

type RecordingState = components["schemas"]["RecordingState"]

/** A recording state the machine sent, or null when absent or malformed. */
function validRecording(value: unknown): RecordingState | null {
  const state = value as RecordingState | null | undefined
  return state && typeof state.id === "string" && state.id.startsWith("rec_") && typeof state.started_at === "string"
    ? state
    : null
}

function checkResult(value: void | { error: string; message: string }): void {
  if (value && typeof value === "object" && "error" in value) throw new Error(value.message)
}

function pasteIntoWTerm(textarea: HTMLTextAreaElement, text: string): boolean {
  try {
    const event = new Event("paste", { bubbles: true, cancelable: true })
    Object.defineProperty(event, "clipboardData", {
      value: { getData: (format: string) => (format === "text" || format === "text/plain" ? text : "") },
    })
    textarea.dispatchEvent(event)
    return event.defaultPrevented
  } catch {
    return false
  }
}

export function useTerminalConnection({
  session,
  theme,
  hostRef,
  accessMethod = "account",
  targetPlatform,
  shown,
}: {
  session: TerminalSession
  theme: TerminalTheme
  /** "code" for guests who joined with a join code: they get a guest ticket and have no account. */
  accessMethod?: "account" | "code"
  /** The machine's platform. A multi-line paste into a Windows target asks first: its shell runs each line as it arrives. */
  targetPlatform?: string
  /** Its pane is on the page now, not under another tab. */
  shown: boolean
  /** The element wterm renders into. The caller owns it, so the returned state holds no refs. */
  hostRef: React.RefObject<HTMLDivElement | null>
}) {
  const sessionID = session.id
  const [phase, setPhase] = useState<TerminalPhase>(() => (terminalCanAttach(session) ? "connecting" : "closed"))
  const [error, setError] = useState(() =>
    terminalCanAttach(session)
      ? ""
      : session.state === "closed"
        ? "This terminal has closed."
        : "This terminal is closing or failed.",
  )
  const [notice, setNotice] = useState("")
  const [role, setRole] = useState<TerminalRole>(session.role)
  const [mobileModifiers, setMobileModifiers] = useState<MobileModifiers>(noMobileModifiers)
  const [ready, setReady] = useState(false)
  // Transports opened after the first one; checks read it to prove a tab switch cost none.
  const [reconnects, setReconnects] = useState(0)
  // Reattaches that resumed from the page's sequence (kept the screen, replayed what they missed).
  const [replays, setReplays] = useState(0)
  // Checkpoints the machine sent again on one connection after the edge dropped output the page could
  // not keep up with: a repaint, not a reconnect.
  const [resyncs, setResyncs] = useState(0)
  // Reattaches that fell back to a fresh screen with the replay gap marker (output compacted past the page's cursor).
  const [gaps, setGaps] = useState(0)
  const attachedConnectionRef = useRef("")
  const shownRef = useRef(shown)
  // The last typed close ("<code> <close number> <transport cause>"), for checks and bug reports.
  const [lastClose, setLastClose] = useState("")
  // The window title the shell sets (OSC 0/2), seen as it happens.
  const [title, setTitle] = useState("")
  const [limit, setLimit] = useState<ApiError | null>(null)
  const [searchState, setSearchState] = useState<SearchState | null>(null)
  // Who is attached and what the terminal shows, pushed by its machine; null until the first such event.
  const [details, setDetails] = useState<TerminalDetails | null>(null)
  // The session's live recording (shared/recording State): from the attach, then every "recording" event.
  const [recording, setRecording] = useState<RecordingState | null>(null)
  const [filePasteProgress, setFilePasteProgress] = useState<FilePasteProgress | null>(null)
  const [filePasteNotice, setFilePasteNotice] = useState("")
  const [fileDragOver, setFileDragOver] = useState(false)
  // A multi-line paste into a Windows target, waiting for the choice in the paste confirmation.
  const [pendingPaste, setPendingPaste] = useState<string | null>(null)
  const targetPlatformRef = useRef(targetPlatform)
  const [filePasteBusy, setFilePasteBusyState] = useState(false)

  const terminalRef = useRef<WTerm | null>(null)
  const coreRef = useRef<GhosttyCore | null>(null)
  const newCoreRef = useRef<(() => GhosttyCore) | null>(null)
  // How many cells fit in this window (its own size, whatever the host's is), and the size last offered to the host.
  const ownSizeRef = useRef<(() => TerminalSize | null) | null>(null)
  const offeredSizeRef = useRef<TerminalSize | null>(null)
  const apiRef = useRef<BrowserTerminalAPI | null>(null)
  const connectionIDRef = useRef("")
  const sessionRef = useRef(session)
  const themeRef = useRef(theme)
  const roleRef = useRef<TerminalRole>(session.role)
  const mobileModifiersRef = useRef<MobileModifiers>(noMobileModifiers)
  const phaseRef = useRef<TerminalPhase>(phase)
  const filePasteBusyRef = useRef(false)
  const insertingReceiptRef = useRef<{ sends: Promise<boolean>[] } | null>(null)
  const filePasteUploaderRef = useRef<FilePasteUploader | null>(null)
  const filePasteNoticeTimerRef = useRef<number | undefined>(undefined)
  const fileDragDepthRef = useRef(0)
  const ackSequenceRef = useRef("0")
  const pendingAckRef = useRef<{ connectionID: string; next: string; sending: boolean } | null>(null)
  const displaySequenceRef = useRef<string | null>(null)
  // The host's size as of displaySequenceRef (attach screens and size changes in the output), and the end of a
  // resumed reattach's replay still to come (the page's own fit and size offers wait for it).
  const hostSizeRef = useRef<TerminalSize | null>(null)
  const ownerTimerRef = useRef<number | undefined>(undefined)
  const [otherWindowSize, setOtherWindowSize] = useState(false)
  // No other window is attached; the button was pressed; the size a fresh screen was already asked for.
  const onlyWindowRef = useRef(false)
  const askedRef = useRef(false)
  const healedRef = useRef("")
  const replayEndRef = useRef<string | null>(null)
  const reconnectTimerRef = useRef<number | undefined>(undefined)
  const resizeTimerRef = useRef<number | undefined>(undefined)
  const ticketAbortRef = useRef<AbortController | null>(null)
  const retryDelayRef = useRef(1000)
  // When the current outage began (0 while attached); see nextReconnectDelay.
  const outageStartRef = useRef(0)
  // An immediate reconnect (close-codes.ts reconnectWait) was used since the last attach.
  const immediateSpentRef = useRef(false)
  // The last connection ended because access changed: a ticket refused next says the share is over, not the terminal.
  const revokedRef = useRef(false)
  const disposedRef = useRef(false)
  const busyRef = useRef(false)
  const startedOnceRef = useRef(false)
  // Keys typed while the terminal is connecting or reconnecting, sent once when it attaches (bounded).
  const [heldInput] = useState(() => new HeldInput())
  // The connection that was live when the browser went offline.
  const offlineConnectionRef = useRef("")
  const startConnectionRef = useRef<((retry?: boolean) => Promise<void>) | null>(null)

  useEffect(() => {
    targetPlatformRef.current = targetPlatform
  }, [targetPlatform])
  // A refreshed session (name, sharing) must not restart the terminal.
  useEffect(() => {
    sessionRef.current = session
  }, [session])
  useEffect(() => {
    themeRef.current = theme
    // Recolours what's already on screen too: the core re-resolves its cells.
    terminalRef.current?.setThemeColors(terminalThemeColors(theme))
  }, [theme])

  // The machine sizes the shell to the typing window that was last used: a click counts, typing does on its own, showing
  // or focusing the window does not (a phone may be in use on the same terminal). Viewers have no say.
  // The machine only knows a window's size once it has been told, and a window it knows nothing about
  // can never become the one the size follows: offer ours after every attach and before a click.
  // The hint waits: right after this window changed size, the machine still has the old one.
  const checkOwner = useCallback(() => {
    window.clearTimeout(ownerTimerRef.current)
    const elsewhere = () => sizedElsewhere(hostSizeRef.current, offeredSizeRef.current)
    if (!elsewhere()) {
      askedRef.current = false
      return setOtherWindowSize(false)
    }
    ownerTimerRef.current = window.setTimeout(() => {
      const offered = `${offeredSizeRef.current?.columns}x${offeredSizeRef.current?.rows}`
      // With no other window, or when asked to take the size, the page may have missed the machine's answer: a fresh
      // screen names the size the machine has. Once per size, then the hint says what the machine said.
      if (elsewhere() && (onlyWindowRef.current || askedRef.current) && healedRef.current !== offered) {
        askedRef.current = false
        healedRef.current = offered
        void apiRef.current?.resync(connectionIDRef.current).catch(() => undefined)
        return
      }
      setOtherWindowSize(elsewhere())
    }, 1000)
  }, [])
  useEffect(() => () => window.clearTimeout(ownerTimerRef.current), [])

  const offerSize = useCallback(async () => {
    const browser = apiRef.current
    const own = ownSizeRef.current?.()
    if (
      !browser ||
      !own ||
      !connectionIDRef.current ||
      phaseRef.current !== "attached" ||
      roleRef.current === "viewer" ||
      replayEndRef.current !== null
    )
      return
    const before = offeredSizeRef.current
    offeredSizeRef.current = own
    checkOwner()
    try {
      checkResult(await browser.resize(connectionIDRef.current, own.columns, own.rows))
    } catch (reason) {
      // A size that never left is not offered: the next change of the window tries again.
      offeredSizeRef.current = before
      throw reason
    }
  }, [checkOwner])

  /** Size the remote terminal to this window: using the window makes it the one the size follows. */
  const takeSize = useCallback(async () => {
    const browser = apiRef.current
    const connectionID = connectionIDRef.current
    if (roleRef.current === "viewer") return
    if (!browser || !connectionID || phaseRef.current !== "attached") throw new Error("The terminal is not connected.")
    await offerSize()
    checkResult(await browser.activity(connectionID))
  }, [offerSize])
  // On screen, the machine takes what a program finished as seen and calls nobody's phone to it.
  const tellVisible = useCallback(() => {
    if (!connectionIDRef.current || phaseRef.current !== "attached" || roleRef.current !== "owner") return
    const visible = shownRef.current && document.visibilityState === "visible"
    void apiRef.current?.visible(connectionIDRef.current, visible).catch(() => undefined)
  }, [])
  useEffect(() => {
    shownRef.current = shown
    if (phase === "attached") tellVisible() // a new connection has not been told yet
  }, [tellVisible, shown, phase])
  const markActive = useCallback(() => void takeSize().catch(() => undefined), [takeSize])
  const fitToWindow = useCallback(() => {
    askedRef.current = true
    healedRef.current = ""
    return takeSize()
  }, [takeSize])

  const writeTerminal = useCallback((data: Uint8Array | string) => {
    terminalRef.current?.write(data)
  }, [])

  const inputLocked = () =>
    filePasteBusyRef.current ||
    (phaseRef.current !== "attached" && !holdsInput(phaseRef.current)) ||
    roleRef.current === "viewer"

  const syncInputLock = useCallback(() => {
    const input = terminalRef.current?.element.querySelector("textarea")
    if (input) input.readOnly = inputLocked()
  }, [])

  const getFilePasteUploader = useCallback(() => {
    filePasteUploaderRef.current ??= new FilePasteUploader(() => {
      const browser = apiRef.current
      const connectionID = connectionIDRef.current
      if (!browser || !connectionID || roleRef.current !== "owner" || phaseRef.current !== "attached") return null
      return { api: browser, connectionID }
    }, setFilePasteProgress)
    return filePasteUploaderRef.current
  }, [])

  const setPhaseValue = useCallback(
    (next: TerminalPhase) => {
      if (next !== "attached" && (mobileModifiersRef.current.ctrl || mobileModifiersRef.current.alt)) {
        mobileModifiersRef.current = noMobileModifiers
        setMobileModifiers(noMobileModifiers)
      }
      phaseRef.current = next
      // During an outage every attempt starts as "connecting": the words stay "reconnecting" until one attaches.
      setPhase(next === "connecting" && outageStartRef.current ? "reconnecting" : next)
      // This connection will not attach: held keys must not reach a later one, and the user is told.
      if (next !== "attached" && !holdsInput(next) && heldInput.take())
        setNotice("The keys typed while the terminal was connecting were not sent.")
      syncInputLock()
    },
    [heldInput, syncInputLock],
  )

  const holdInput = useCallback(
    (data: Uint8Array) => {
      setNotice(
        heldInput.add(data)
          ? "Keys typed now are sent once the terminal is connected."
          : "Too much was typed while connecting; the rest was ignored.",
      )
    },
    [heldInput],
  )

  const showFilePasteNotice = useCallback((message: string) => {
    window.clearTimeout(filePasteNoticeTimerRef.current)
    setFilePasteNotice(message)
    filePasteNoticeTimerRef.current = window.setTimeout(() => setFilePasteNotice(""), 10000)
  }, [])

  const dismissFilePasteNotice = useCallback(() => {
    window.clearTimeout(filePasteNoticeTimerRef.current)
    setFilePasteNotice("")
  }, [])

  const setFilePasteBusy = useCallback(
    (value: boolean) => {
      filePasteBusyRef.current = value
      setFilePasteBusyState(value)
      syncInputLock()
      if (value) setNotice("")
    },
    [syncInputLock],
  )

  const uploadFiles = useCallback(
    async (chosen: File[] | Promise<File[]>) => {
      let files: File[]
      try {
        files = await filesFor(targetPlatformRef.current ?? "", await chosen)
      } catch (reason) {
        showFilePasteNotice((reason as Error).message)
        return
      }
      if (!files.length) return
      if (roleRef.current !== "owner") {
        showFilePasteNotice(filePasteMessage("owner_only"))
        return
      }
      if (phaseRef.current !== "attached" || !connectionIDRef.current) {
        showFilePasteNotice(filePasteMessage("not_connected"))
        return
      }
      const uploader = getFilePasteUploader()
      if (!uploader || filePasteBusyRef.current) {
        showFilePasteNotice(filePasteMessage("busy"))
        return
      }
      setFilePasteBusy(true)
      dismissFilePasteNotice()
      try {
        const paste = await uploader.upload(files).finally(keepPage())
        if (roleRef.current !== "owner") {
          showFilePasteNotice(
            "Files uploaded, but owner access changed before their paths could be pasted. Find them in Paperboat Inbox.",
          )
          return
        }
        if (phaseRef.current !== "attached" || !connectionIDRef.current) {
          showFilePasteNotice(
            "Files uploaded, but the terminal disconnected before their paths could be pasted. Find them in Paperboat Inbox.",
          )
          return
        }
        const textarea = terminalRef.current?.element.querySelector("textarea")
        if (!textarea) {
          showFilePasteNotice("Files uploaded, but their paths could not be pasted. Find them in Paperboat Inbox.")
          return
        }
        let pasted = false
        const receiptInsertion = { sends: [] as Promise<boolean>[] }
        insertingReceiptRef.current = receiptInsertion
        try {
          pasted = pasteIntoWTerm(textarea, paste)
        } finally {
          insertingReceiptRef.current = null
        }
        if (!pasted) {
          showFilePasteNotice("Files uploaded, but their paths could not be pasted. Find them in Paperboat Inbox.")
          return
        }
        const sent = await Promise.all(receiptInsertion.sends)
        if (!receiptInsertion.sends.length || sent.some((result) => !result)) {
          showFilePasteNotice(
            "Files uploaded, but their paths could not be sent to the terminal. Find them in Paperboat Inbox.",
          )
          return
        }
        showFilePasteNotice("Files uploaded and their paths pasted.")
      } catch (reason) {
        const code = reason instanceof FilePasteError ? reason.code : "file_transfer_failed"
        const cleanup =
          reason instanceof FilePasteError && reason.cleanupFailed
            ? " Couldn’t cancel the partial upload. It will expire automatically under the machine’s retention policy."
            : ""
        showFilePasteNotice(filePasteMessage(code) + cleanup)
      } finally {
        setFilePasteBusy(false)
      }
    },
    [dismissFilePasteNotice, getFilePasteUploader, setFilePasteBusy, showFilePasteNotice],
  )

  const cancelUpload = useCallback(async () => {
    const uploader = filePasteUploaderRef.current
    if (!uploader || !filePasteBusyRef.current) return
    try {
      const cleaned = await uploader.cancel()
      showFilePasteNotice(
        cleaned
          ? "Upload canceled. Partial data was removed."
          : "Couldn’t cancel the partial upload. It will expire automatically under the machine’s retention policy.",
      )
    } finally {
      setFilePasteBusy(false)
    }
  }, [setFilePasteBusy, showFilePasteNotice])

  // `waitMs` is the server's Retry-After; otherwise nextReconnectDelay.
  const scheduleReconnect = useCallback(
    (waitMs?: number) => {
      setPhaseValue("reconnecting")
      if (outageStartRef.current === 0) outageStartRef.current = Date.now()
      const wait = waitMs ?? retryDelayRef.current
      if (waitMs === undefined) retryDelayRef.current = nextReconnectDelay(wait, Date.now() - outageStartRef.current)
      window.clearTimeout(reconnectTimerRef.current)
      reconnectTimerRef.current = window.setTimeout(() => {
        void startConnectionRef.current?.(true)
      }, wait)
    },
    [setPhaseValue],
  )

  const probeRef = useRef<ReturnType<typeof createLivenessProbe> | null>(null)
  const history = useTerminalHistory({ hostRef, terminalRef, coreRef, newCoreRef, apiRef, connectionIDRef, themeRef })

  // Renderer: one Ghostty core and wterm per session.
  useEffect(() => {
    const host = hostRef.current
    if (!host || !terminalCanAttach(sessionRef.current)) return
    let disposed = false
    let terminal: WTerm | null = null
    let core: GhosttyCore | null = null
    let observer: ResizeObserver | null = null
    // The connection's runtime loads beside the renderer, not after it; a failure is reported by the connection.
    void loadBrowserTerminal().catch(() => undefined)

    const sendInput = (data: Uint8Array) => {
      const receiptInsertion = insertingReceiptRef.current
      if (filePasteBusyRef.current && !receiptInsertion) {
        setNotice("Terminal input is paused while files upload.")
        return
      }
      if (roleRef.current !== "viewer" && holdsInput(phaseRef.current) && !receiptInsertion) {
        holdInput(data)
        return
      }
      if (
        roleRef.current === "viewer" ||
        phaseRef.current !== "attached" ||
        !connectionIDRef.current ||
        !apiRef.current
      ) {
        if (receiptInsertion) receiptInsertion.sends.push(Promise.resolve(false))
        return
      }
      const sent = apiRef.current
        .sendInput(connectionIDRef.current, data)
        .then((result) => {
          checkResult(result)
          return true
        })
        .catch(() => {
          setNotice("Input could not be sent. Reconnecting will not close the remote process.")
          return false
        })
      if (receiptInsertion) receiptInsertion.sends.push(sent)
    }
    const ownSize = () => {
      if (!host.isConnected || !host.clientWidth) return null
      const style = getComputedStyle(host)
      const cellWidth = Number.parseFloat(style.getPropertyValue("--term-cell-width"))
      const rowHeight = Number.parseFloat(style.getPropertyValue("--term-row-height"))
      if (!(cellWidth > 0) || !(rowHeight > 0)) return null
      const columns = Math.min(500, Math.max(1, Math.floor(host.clientWidth / cellWidth)))
      const rows = Math.min(200, Math.max(1, Math.floor(host.clientHeight / rowHeight)))
      return { columns, rows }
    }
    const fit = () => {
      const own = ownSize()
      if (!terminal || !own || replayEndRef.current !== null) return
      if (
        drawsOwnSize(hostSizeRef.current, offeredSizeRef.current) &&
        !sameSize(own, { columns: terminal.cols, rows: terminal.rows })
      )
        terminal.resize(own.columns, own.rows)
      if (sameSize(own, offeredSizeRef.current)) return
      window.clearTimeout(resizeTimerRef.current)
      resizeTimerRef.current = window.setTimeout(
        () => void offerSize().catch(() => setNotice("The terminal size could not be changed.")),
        120,
      )
    }
    // The machine decides whose size wins (the window last active); every typing window offers its own.
    const refit = () => {
      if (roleRef.current !== "viewer" && phaseRef.current === "attached") fit()
    }
    const onOffline = () => {
      if (phaseRef.current !== "attached") return
      offlineConnectionRef.current = connectionIDRef.current
      setError(offlineMessage)
      setPhaseValue("reconnecting")
    }
    const onOnline = () => {
      const id = offlineConnectionRef.current
      offlineConnectionRef.current = ""
      // The network came back: the old connection cannot be trusted, so replace it at once.
      if (!id || connectionIDRef.current !== id) return
      connectionIDRef.current = ""
      apiRef.current?.leave(id)
      scheduleReconnect(0)
    }
    // The tab shown again or the window focused: the machine must answer within 5 s, else the connection died
    // without a close (sleep, VPN change, black hole) and is replaced at once, like a network that came back.
    const probe = createLivenessProbe(
      async () => {
        const browser = apiRef.current
        if (!browser || !connectionIDRef.current || phaseRef.current !== "attached") return undefined
        const sent = await browser.probe(connectionIDRef.current)
        return "request_id" in sent ? sent.request_id : undefined
      },
      () => {
        const id = connectionIDRef.current
        if (!id || phaseRef.current !== "attached") return
        connectionIDRef.current = ""
        apiRef.current?.leave(id)
        setError("The machine stopped answering.")
        scheduleReconnect(0)
      },
    )
    probeRef.current = probe
    const onActive = () => {
      tellVisible()
      if (document.visibilityState === "visible") void probe.start()
    }
    const onPasteCapture = (event: ClipboardEvent) => {
      const selection = classifyFilePaste(event.clipboardData)
      if (selection.kind === "text") {
        const text = event.clipboardData?.getData("text") ?? ""
        const textarea = event.target instanceof HTMLTextAreaElement ? event.target : null
        if (!textarea || !/\n/.test(text)) return
        // wterm sends (and wraps) the converted text; the repeat has no LF, so it passes this check.
        event.preventDefault()
        event.stopImmediatePropagation()
        // Windows Terminal and VS Code ask first: a Windows shell runs each pasted line as it arrives.
        if (targetPlatformRef.current === "windows" && pasteLineCount(text) > 1 && roleRef.current !== "viewer") {
          setPendingPaste(text)
          return
        }
        pasteIntoWTerm(textarea, terminalPasteText(text))
        return
      }
      event.preventDefault()
      event.stopImmediatePropagation()
      if (selection.kind === "files") void uploadFiles(droppedFiles(event.clipboardData))
      else showFilePasteNotice(filePasteMessage(selection.kind))
    }
    // macOS Option+Left/Right is word motion (ESC b / ESC f) and Option+letter sends the composed character, as in Terminal.app.
    const onOptionArrowCapture = (event: KeyboardEvent) => {
      const sequence = optionKeySequence(event, /^Mac/i.test(navigator.platform))
      if (!sequence || event.isComposing || (phaseRef.current !== "attached" && !holdsInput(phaseRef.current))) return
      event.preventDefault()
      event.stopPropagation()
      sendInput(new TextEncoder().encode(sequence))
    }
    const onCopyKeys = copyKeys(host, () => terminal, sendInput)
    const hasFiles = (transfer: DataTransfer | null) => !!transfer && Array.from(transfer.types ?? []).includes("Files")
    const onDragEnter = (event: DragEvent) => {
      if (!hasFiles(event.dataTransfer)) return
      event.preventDefault()
      fileDragDepthRef.current++
      setFileDragOver(true)
    }
    const onDragOver = (event: DragEvent) => {
      if (!hasFiles(event.dataTransfer)) return
      event.preventDefault()
      if (event.dataTransfer) event.dataTransfer.dropEffect = "copy"
      setFileDragOver(true)
    }
    const onDragLeave = (event: DragEvent) => {
      if (!hasFiles(event.dataTransfer)) return
      fileDragDepthRef.current = Math.max(0, fileDragDepthRef.current - 1)
      if (fileDragDepthRef.current === 0) setFileDragOver(false)
    }
    const onDrop = (event: DragEvent) => {
      const selection = classifyFilePaste(event.dataTransfer)
      fileDragDepthRef.current = 0
      setFileDragOver(false)
      if (selection.kind === "text") return
      event.preventDefault()
      event.stopImmediatePropagation()
      if (selection.kind === "files") void uploadFiles(droppedFiles(event.dataTransfer))
      else showFilePasteNotice(filePasteMessage(selection.kind))
    }

    void (async () => {
      try {
        const [cores, styleCell] = await Promise.all([
          loadGhosttyCores("/terminal/ghostty-vt-0.6.1.wasm"),
          loadTerminalGlyphs(host),
        ])
        const newCore = () =>
          resizeAsConpty(
            cores({
              ...historyCoreOptions,
              foregroundColor: themeRef.current.foreground,
              backgroundColor: themeRef.current.background,
            }),
            () => targetPlatformRef.current === "windows",
          )
        newCoreRef.current = newCore
        core = newCore()
        if (disposed) {
          core.dispose()
          return
        }
        terminal = new WTerm(host, {
          core,
          autoResize: false,
          cursorBlink: true,
          styleCell,
          onData: (value) => {
            if (filePasteBusyRef.current && !insertingReceiptRef.current) {
              setNotice("Terminal input is paused while files upload.")
              return
            }
            if (phaseRef.current !== "attached" && !holdsInput(phaseRef.current)) return
            const receiptInsertion = insertingReceiptRef.current !== null
            const modifiers = receiptInsertion ? noMobileModifiers : mobileModifiersRef.current
            if (!receiptInsertion && (modifiers.ctrl || modifiers.alt)) {
              mobileModifiersRef.current = noMobileModifiers
              setMobileModifiers(noMobileModifiers)
            }
            sendInput(new TextEncoder().encode(applyMobileModifiers(value, modifiers)))
          },
          onBinary: sendInput,
          onTitle: (next) => setTitle(next.slice(0, 256)),
          onSearchChange: setSearchState,
        })
        await terminal.init()
        terminal.setThemeColors(terminalThemeColors(themeRef.current))
        if (disposed) {
          terminal.destroy()
          core.dispose()
          return
        }
        host.style.height = "100%"
        const input = host.querySelector("textarea")
        if (input) {
          input.setAttribute("autocapitalize", "none")
          input.setAttribute("enterkeyhint", "enter")
          if (/Android/i.test(navigator.userAgent)) input.setAttribute("inputmode", "url")
          if (matchMedia("(pointer: coarse)").matches) input.blur()
        }
        terminalRef.current = terminal
        coreRef.current = core
        ownSizeRef.current = ownSize
        observer = new ResizeObserver(refit)
        observer.observe(host)
        // A zoom or another screen changes the size of a cell and maybe not of the pane, which the observer misses;
        // the renderer's own listener, added before this one, has measured the cell again by now.
        window.addEventListener("resize", refit)
        // E2E hook (a function, never serialized or sent): scrollback + screen as plain text.
        Object.assign(host, { paperboatTerminalText: () => (coreRef.current ? terminalText(coreRef.current) : "") })
        window.addEventListener("focus", onActive)
        window.addEventListener("keydown", onCopyKeys, true)
        window.addEventListener("offline", onOffline)
        window.addEventListener("online", onOnline)
        document.addEventListener("visibilitychange", onActive)
        host.addEventListener("click", markActive)
        host.addEventListener("paste", onPasteCapture, true)
        host.addEventListener("keydown", onOptionArrowCapture, true)
        host.addEventListener("dragenter", onDragEnter, true)
        host.addEventListener("dragover", onDragOver, true)
        host.addEventListener("dragleave", onDragLeave, true)
        host.addEventListener("drop", onDrop, true)
        setReady(true)
      } catch (reason) {
        terminal?.destroy()
        core?.dispose()
        if (disposed) return
        reportShownError(reason)
        setPhaseValue("transport-error")
        setError(
          reason instanceof Error
            ? "The terminal couldn’t start. Reload the page to try again."
            : "The terminal couldn’t start. Reload the page to try again.",
        )
      }
    })()
    return () => {
      disposed = true
      setReady(false)
      // Held keys belong to this session only.
      heldInput.take()
      observer?.disconnect()
      window.removeEventListener("resize", refit)
      delete (host as { paperboatTerminalText?: unknown }).paperboatTerminalText
      probe.clear()
      probeRef.current = null
      window.removeEventListener("focus", onActive)
      window.removeEventListener("keydown", onCopyKeys, true)
      window.removeEventListener("offline", onOffline)
      window.removeEventListener("online", onOnline)
      document.removeEventListener("visibilitychange", onActive)
      host.removeEventListener("click", markActive)
      host.removeEventListener("paste", onPasteCapture, true)
      host.removeEventListener("keydown", onOptionArrowCapture, true)
      host.removeEventListener("dragenter", onDragEnter, true)
      host.removeEventListener("dragover", onDragOver, true)
      host.removeEventListener("dragleave", onDragLeave, true)
      host.removeEventListener("drop", onDrop, true)
      window.clearTimeout(resizeTimerRef.current)
      history.stop()
      terminal?.destroy()
      coreRef.current?.dispose()
      terminalRef.current = null
      coreRef.current = null
      newCoreRef.current = null
      ownSizeRef.current = null
    }
  }, [
    hostRef,
    uploadFiles,
    scheduleReconnect,
    setPhaseValue,
    showFilePasteNotice,
    markActive,
    tellVisible,
    offerSize,
    heldInput,
    holdInput,
    history,
  ])

  const acknowledge = useCallback((connectionID: string, next: string) => {
    if (
      !apiRef.current ||
      connectionIDRef.current !== connectionID ||
      compareSequence(next, ackSequenceRef.current) <= 0
    )
      return
    let entry = pendingAckRef.current
    if (!entry || entry.connectionID !== connectionID) {
      entry = { connectionID, next, sending: false }
      pendingAckRef.current = entry
    } else if (compareSequence(next, entry.next) > 0) entry.next = next
    if (entry.sending) return
    entry.sending = true
    const active = entry
    // Keep one ACK in flight: pipelined output only advances this cursor, so it cannot pile
    // up promise callbacks or crowd input out of the worker's mailbox.
    void (async () => {
      try {
        while (pendingAckRef.current === active && connectionIDRef.current === connectionID) {
          const cursor = active.next
          checkResult(await apiRef.current!.ack(connectionID, cursor))
          if (connectionIDRef.current !== connectionID) return
          if (compareSequence(cursor, ackSequenceRef.current) > 0) ackSequenceRef.current = normalizeSequence(cursor)
          if (active.next === cursor) return
        }
      } catch {
        // The next output retries; a reconnect resumes from the last accepted ACK.
      } finally {
        active.sending = false
      }
    })()
  }, [])

  const dropConnection = useCallback((connectionID: string) => {
    connectionIDRef.current = ""
    apiRef.current?.leave(connectionID)
  }, [])

  const handleEvent = useCallback(
    (connectionID: string, pin: RootPin, event: BrowserTerminalEvent) => {
      if (disposedRef.current || connectionIDRef.current !== connectionID) return
      const terminal = terminalRef.current
      if (event.type === "event" && event.capability === "terminal.v1") {
        const payload = event.payload as {
          event?: string
          session_id?: string
          participants?: unknown
          program_status?: unknown
        }
        if (
          payload?.event === "participants" &&
          payload.session_id === sessionRef.current.id &&
          Array.isArray(payload.participants)
        ) {
          const told = detailsOf({ ...payload, status: payload.program_status })
          setDetails(told)
          onlyWindowRef.current = onlyWindow(told.participants)
          checkOwner()
        }
        if (payload?.event === "recording" && payload.session_id === sessionRef.current.id)
          setRecording(validRecording((payload as { recording?: unknown }).recording))
        return
      }
      if (event.type === "probe") probeRef.current?.answered(event.request_id)
      if (event.type === "output") probeRef.current?.answered()
      if (event.type === "identity-verified") {
        if (!identityMatchesPin(event, sessionRef.current.target.machine_id, pin)) {
          setPhaseValue("denied")
          setError("The machine’s identity did not match this terminal.")
          apiRef.current?.leave(connectionID)
        }
        return
      }
      if (event.type === "state") {
        if (event.state === "connecting") {
          setPhaseValue("connecting")
          return
        }
        if (!["reconnecting", "denied", "closed", "transport-error"].includes(event.state ?? "")) return
        // Every end of a connection is one typed outcome (close-codes.ts): the words and the next step.
        const code = workerCloseCode(event) ?? "edge_unavailable"
        const outcome = terminalCloseCodes[code]
        if (code === "revoked") revokedRef.current = true
        connectionIDRef.current = ""
        setLastClose([event.code ?? event.state, event.close, event.transport_cause].filter(Boolean).join(" "))
        if (outcome.phase === "reconnect") {
          setError(reconnectReason(outcome.message))
          scheduleReconnect(reconnectWait(outcome, immediateSpentRef.current))
          if (outcome.immediate) immediateSpentRef.current = true
          return
        }
        window.clearTimeout(reconnectTimerRef.current)
        if (outcome.phase === "transport-error")
          reportShownError(terminalFailure("terminal_ended", `terminal ended: ${event.close ?? event.state}`))
        else void filePasteUploaderRef.current?.cancel()
        setPhaseValue(outcome.phase)
        setError(
          outcome.phase === "denied" && accessMethod === "code"
            ? guestDeniedMessage
            : endedMessage(outcome, event.exit_status),
        )
        return
      }
      if (event.type === "attached") {
        const core = coreRef.current
        const outcome = attachOutcome(event)
        if (
          !terminal ||
          !core ||
          !(outcome.keepScreen || (event.screen instanceof Uint8Array && event.screen_sequence)) ||
          !event.columns ||
          !event.rows
        ) {
          reportShownError(terminalFailure("terminal_no_screen", "terminal attach without a screen"))
          setPhaseValue("transport-error")
          setError("The machine did not send a usable screen. Reconnect and try again.")
          apiRef.current?.leave(connectionID)
          return
        }
        setRecording(validRecording(event.recording))
        const resync = attachedConnectionRef.current === connectionID
        const reconnected = !resync && attachedConnectionRef.current !== ""
        if (resync) setResyncs((count) => count + 1)
        if (outcome.replay) setReplays((count) => count + 1)
        if (outcome.gap) setGaps((count) => count + 1)
        attachedConnectionRef.current = connectionID
        setPhaseValue("attached")
        retryDelayRef.current = 1000
        outageStartRef.current = 0
        immediateSpentRef.current = false
        revokedRef.current = false
        setError("")
        const nextRole: TerminalRole = event.role === "owner" || event.role === "interactive" ? event.role : "viewer"
        roleRef.current = nextRole
        setRole(nextRole)
        syncInputLock()
        if (nextRole === "viewer") {
          terminal.element.querySelector("textarea")?.blur()
          mobileModifiersRef.current = noMobileModifiers
          setMobileModifiers(noMobileModifiers)
        }
        const { columns, rows } = event
        // The machine still has the size this window gave it, perhaps for the window's own old connection, which it
        // has not seen die: the new one takes over. A size another window took in the meantime stays that window's.
        const takeBack = reconnected && sameSize(offeredSizeRef.current, { columns, rows })
        try {
          // A resumed reattach keeps the screen: the output it missed follows as output events from its sequence.
          replayEndRef.current = applyAttachedScreen(
            event,
            hostSizeRef.current ?? { columns, rows },
            displaySequenceRef.current,
            terminal,
            (screen, sequence) => {
              const screenSequence = normalizeSequence(sequence)
              // The host's screen is authoritative on every attach: it replaces the whole terminal, so partial
              // escape sequences, scrollback and the cells of the old screen cannot leak across attachments.
              const fresh = newCoreRef.current?.()
              if (!fresh) throw new Error("terminal renderer is not ready")
              fresh.init(columns, rows)
              terminal.bridge = fresh
              core.dispose()
              coreRef.current = fresh
              // The renderer still holds the rows it drew for the old screen and reuses them by position: a resize
              // makes it rebuild every row (the terminal is empty here).
              terminal.resize(columns, rows)
              hostSizeRef.current = { columns, rows }
              terminal.setThemeColors(terminalThemeColors(themeRef.current))
              writeTerminal(screen)
              displaySequenceRef.current = screenSequence
              ackSequenceRef.current = screenSequence
            },
          )
        } catch (reason) {
          reportShownError(reason)
          setPhaseValue("transport-error")
          setError("The terminal screen could not be restored. Reconnect and try again.")
          apiRef.current?.leave(connectionID)
          return
        }
        // Older output is the owner's: it loads by itself once the screen shows. A screen painted anew lost it.
        if (nextRole === "owner") history.attached(!outcome.keepScreen)
        // Keys typed while the terminal was connecting go out once, in order, now that it is attached.
        const cut = heldInput.cut
        const keys = heldInput.take()
        if (keys && nextRole === "viewer") {
          setNotice("The keys typed while the terminal was connecting were not sent: you can only watch it.")
        } else if (keys) {
          // The warning stays up when only the first part goes out: the line on the prompt is incomplete.
          setNotice(
            cut
              ? "Too much was typed while connecting; only the first part was sent. Check it before pressing Enter."
              : "",
          )
          void apiRef.current
            ?.sendInput(connectionID, keys)
            .then(checkResult)
            .catch(() => setNotice("Keys typed while connecting could not be sent."))
        }
        requestAnimationFrame(() => {
          if (connectionIDRef.current !== connectionID || roleRef.current === "viewer") return
          if (takeBack) markActive()
          else void offerSize().catch(() => undefined)
        })
        return
      }
      if (event.type === "output" && event.data && event.start_sequence && event.next_sequence) {
        const start = normalizeSequence(event.start_sequence)
        const next = normalizeSequence(event.next_sequence)
        const current = displaySequenceRef.current
        if (current !== null && compareSequence(next, current) <= 0) {
          acknowledge(connectionID, current)
          return
        }
        if (current !== null && compareSequence(start, current) > 0) {
          setError("Some output was lost. Restoring the current screen.")
          dropConnection(connectionID)
          scheduleReconnect()
          return
        }
        const data =
          current !== null && compareSequence(start, current) < 0
            ? event.data.subarray(sequenceOffset(current, start))
            : event.data
        try {
          if (event.channel === 2) {
            const geometry = /^\x1b\[8;([1-9]\d{0,2});([1-9]\d{0,2})t$/.exec(new TextDecoder().decode(data))
            if (!geometry || Number(geometry[1]) > 200 || Number(geometry[2]) > 500) throw new Error("invalid geometry")
            hostSizeRef.current = { columns: Number(geometry[2]), rows: Number(geometry[1]) }
            terminal?.resize(hostSizeRef.current.columns, hostSizeRef.current.rows)
            checkOwner()
          } else if (data.byteLength) {
            writeTerminal(data)
          }
          history.output({
            channel: event.channel ?? 1,
            start: current !== null && compareSequence(start, current) < 0 ? current : start,
            data,
          })
          displaySequenceRef.current = next
          acknowledge(connectionID, next)
          if (replayEndRef.current !== null && compareSequence(next, replayEndRef.current) >= 0) {
            replayEndRef.current = null // the replay is drawn at the host's size; now the page fits and offers its own
            void offerSize().catch(() => undefined)
          }
        } catch {
          setError("The output could not be displayed. Restoring the current screen.")
          dropConnection(connectionID)
          scheduleReconnect()
        }
      }
    },
    [
      accessMethod,
      acknowledge,
      dropConnection,
      heldInput,
      scheduleReconnect,
      offerSize,
      markActive,
      checkOwner,
      setPhaseValue,
      syncInputLock,
      writeTerminal,
      history,
    ],
  )

  const startConnection = useCallback(
    async (retry = false) => {
      if (busyRef.current || disposedRef.current || !terminalRef.current || !sessionRef.current.id) return
      const current = sessionRef.current
      busyRef.current = true
      if (!outageStartRef.current) setError("")
      setPhaseValue("connecting")
      const controller = new AbortController()
      ticketAbortRef.current = controller
      try {
        const browser = await loadBrowserTerminal()
        // The runtime is one worker shared by every terminal on the page: an unmounted view only leaves its own connection.
        if (disposedRef.current) return
        apiRef.current = browser
        const ticketPath = `terminal-sessions/${encodeURIComponent(current.id)}/${accessMethod === "code" ? "guest-browser-ticket" : "browser-ticket"}`
        const opened = await openBrowserConnection(browser, {
          session: { id: current.id, name: current.name, machineId: current.target.machine_id },
          // Resume from what is painted: an ACK still in flight must not make the host replay bytes already shown.
          fromSequence: displaySequenceRef.current ?? ackSequenceRef.current,
          canceled: () => disposedRef.current,
          fetchTicket: (key) =>
            (accessMethod === "code" ? guestApi<Ticket> : api<Ticket>)(ticketPath, {
              method: "POST",
              headers: { "content-type": "application/json" },
              body: JSON.stringify({ browser_public_key_sha256: key }),
              cache: "no-store",
              signal: controller.signal,
            }),
          onTicket: (ticket) => {
            setRole(ticket.role)
            roleRef.current = ticket.role
            if (startedOnceRef.current) setReconnects((count) => count + 1)
            startedOnceRef.current = true
          },
          onEvent: handleEvent,
        })
        if (!opened) return
        connectionIDRef.current = opened.id
      } catch (reason) {
        if (disposedRef.current) return
        const code = ticketCloseCode(reason, revokedRef.current)
        const outcome = code && terminalCloseCodes[code]
        if (outcome) {
          setError(outcome.phase === "reconnect" ? reconnectReason(outcome.message) : outcome.message)
          if (outcome.phase === "reconnect") {
            scheduleReconnect(outcome.silent ? 0 : reason instanceof ApiError ? reason.retryAfterMs : undefined)
          } else {
            if (code === "limit") setLimit(reason as ApiError)
            setPhaseValue(outcome.phase)
            if (reason instanceof ApiError && reason.code === "team_sso_required") setError(reason.message)
            if (outcome.phase === "denied" && accessMethod === "code")
              setError(guestDeniedMessage)
          }
        } else if (reason instanceof WorkerStopped) {
          // Never a dead end: the next attempt starts a fresh worker.
          setError(reconnectReason(reason.message))
          scheduleReconnect()
        } else if (retry) {
          setError("The terminal service could not be reached. Retrying with a fresh key and ticket.")
          scheduleReconnect()
        } else {
          reportShownError(reason)
          setError(apiErrorMessage(reason))
          setPhaseValue("transport-error")
        }
      } finally {
        if (ticketAbortRef.current === controller) ticketAbortRef.current = null
        busyRef.current = false
      }
    },
    [accessMethod, handleEvent, scheduleReconnect, setPhaseValue],
  )

  useEffect(() => {
    startConnectionRef.current = (retry) => startConnection(retry)
  }, [startConnection])

  useEffect(() => {
    if (ready && sessionID && phaseRef.current === "connecting" && !connectionIDRef.current) void startConnection()
  }, [ready, sessionID, startConnection])

  useEffect(() => {
    disposedRef.current = false
    return () => {
      disposedRef.current = true
      window.clearTimeout(reconnectTimerRef.current)
      window.clearTimeout(filePasteNoticeTimerRef.current)
      ticketAbortRef.current?.abort()
      const browser = apiRef.current
      const connectionID = connectionIDRef.current
      const cleanup = filePasteUploaderRef.current?.dispose() ?? Promise.resolve(true)
      const finish = () => {
        if (connectionID) browser?.leave(connectionID)
        connectionIDRef.current = ""
        if (apiRef.current === browser) apiRef.current = null
      }
      if (filePasteBusyRef.current && browser) void cleanup.finally(finish)
      else finish()
    }
  }, [])

  const reconnect = useCallback(() => {
    window.clearTimeout(reconnectTimerRef.current)
    outageStartRef.current = 0
    if (terminalRef.current) void startConnection()
    else window.location.reload()
  }, [startConnection])

  const toggleMobileModifier = useCallback((modifier: "ctrl" | "alt") => {
    if (inputLocked()) return
    const next = { ...mobileModifiersRef.current, [modifier]: !mobileModifiersRef.current[modifier] }
    mobileModifiersRef.current = next
    setMobileModifiers(next)
  }, [])

  const sendMobileKey = useCallback(
    (key: MobileKey) => {
      if (!terminalRef.current || inputLocked()) return
      const modifiers = mobileModifiersRef.current
      mobileModifiersRef.current = noMobileModifiers
      setMobileModifiers(noMobileModifiers)
      const sequence = mobileKeySequence(key, coreRef.current?.cursorKeysApp() ?? false, modifiers)
      if (holdsInput(phaseRef.current)) {
        holdInput(new TextEncoder().encode(sequence))
        return
      }
      const browser = apiRef.current
      if (!browser || !connectionIDRef.current) {
        setNotice("Input could not be sent. Reconnecting will not close the remote process.")
        return
      }
      void browser
        .sendInput(connectionIDRef.current, new TextEncoder().encode(sequence))
        .then(checkResult)
        .catch(() => setNotice("Input could not be sent. Reconnecting will not close the remote process."))
    },
    [holdInput],
  )

  const focus = useCallback(() => {
    if (terminalRef.current) focusTerminal(terminalRef.current.element)
  }, [])
  const find = useCallback(
    (query: string, caseSensitive: boolean) => terminalRef.current?.search(query, { caseSensitive }),
    [],
  )
  const clearSearch = useCallback(() => terminalRef.current?.clearSearch(), [])
  const stepSearch = useCallback(
    (direction: 1 | -1) => void (direction > 0 ? terminalRef.current?.findNext() : terminalRef.current?.findPrevious()),
    [],
  )
  const answerPendingPaste = useCallback(
    (choice: "lines" | "one-line" | "cancel") => {
      const text = pendingPaste
      setPendingPaste(null)
      const textarea = terminalRef.current?.element.querySelector("textarea")
      if (text !== null && textarea && choice !== "cancel") {
        pasteIntoWTerm(textarea, choice === "lines" ? terminalPasteText(text) : pastedAsOneLine(text))
      }
      textarea?.focus()
    },
    [pendingPaste],
  )

  /** Starts or stops recording this session; resolves with a refusal code, or nothing when the machine agreed. */
  const controlRecording = useCallback(async (action: "record-start" | "record-stop"): Promise<string | undefined> => {
    const browser = apiRef.current
    if (!browser || !connectionIDRef.current) return "connection_closed"
    const reply = await browser
      .recordingControl(connectionIDRef.current, action)
      .catch(() => ({ error: "connection_closed", result: undefined }))
    if (reply.error) return reply.error
    // The "recording" event follows for every attached client; start answers the state at once.
    if (action === "record-start") setRecording(validRecording((reply.result as { recording?: unknown })?.recording))
    else setRecording(null)
  }, [])

  return {
    phase,
    role,
    reconnects,
    replays,
    resyncs,
    gaps,
    lastClose,
    error,
    notice,
    title,
    limit,
    details,
    recording,
    controlRecording,
    reconnect,
    fitToWindow,
    /** Another window (a phone) has the size: this one is drawn at that size until it is used or fitted. */
    sizedElsewhere: otherWindowSize && phase === "attached" && role !== "viewer",
    focus,
    search: { state: searchState, find, step: stepSearch, clear: clearSearch },
    paste: { lines: pendingPaste === null ? 0 : pasteLineCount(pendingPaste), answer: answerPendingPaste },
    upload: {
      progress: filePasteProgress,
      notice: filePasteNotice,
      dragOver: fileDragOver,
      busy: filePasteBusy,
      start: uploadFiles,
      cancel: cancelUpload,
      dismiss: dismissFilePasteNotice,
    },
    mobile: { modifiers: mobileModifiers, toggle: toggleMobileModifier, send: sendMobileKey },
  }
}

export type TerminalConnection = ReturnType<typeof useTerminalConnection>

/** One attachment as the host reports it: identities only, the server names them (`people`). */
export type HostParticipant = {
  attachment_id: string
  account_id: string
  client_id: string
  role: "owner" | "viewer" | "interactive"
  connected_at: string
  /** Typed within the last few seconds, while somebody else is attached. */
  typing?: boolean
}
