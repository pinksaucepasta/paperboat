"use client"

import "@wterm/dom/css"
import { PauseIcon, PlayIcon } from "@phosphor-icons/react"
import { WTerm } from "@wterm/dom"
import { useCallback, useEffect, useEffectEvent, useMemo, useRef, useState } from "react"
import { formatClock, playerClock, playerKey, skipPause, type Cast } from "@/lib/recordings"
import { loadGhosttyCores } from "@/lib/terminal/ghostty-core"
import { loadTerminalGlyphs } from "@/lib/terminal/glyphs"
import { terminalThemeColors, terminalThemeStyle } from "@/lib/terminal/themes"
import { useTerminalTheme } from "@/lib/terminal/use-terminal-theme"
import { Button } from "@/components/button"
import { HoverTip } from "@/components/hover-tip"
import { InfoTip } from "@/components/info-tip"
import { Label } from "@/components/label"
import { Switch } from "@/components/switch"
import { ToggleGroup, ToggleGroupItem } from "@/components/toggle-group"

/** JetBrains Mono's advance, in em, with room for a scroll bar. */
const characterWidth = 0.61
const speeds = [1, 2, 4, 8] as const

/** Output, and the size it was shown at, from the start of the recording up to `time`. */
function screenAt(cast: Cast, time: number) {
  let size = { columns: cast.width, rows: cast.height }
  let output = ""
  let next = 0
  for (; next < cast.events.length && cast.events[next].time <= time; next++) {
    const event = cast.events[next]
    if (event.code === "o") output += event.data
    else if (event.code === "r") size = parseSize(event.data) ?? size
  }
  return { size, output, next }
}

const parseSize = (data: string) => {
  const match = /^(\d{1,3})x(\d{1,3})$/.exec(data)
  return match ? { columns: Number(match[1]), rows: Number(match[2]) } : undefined
}

/** Plays a loaded recording in the terminal renderer, read-only. */
export function Player({ cast }: { cast: Cast }) {
  const { theme } = useTerminalTheme()
  const hostRef = useRef<HTMLDivElement>(null)
  const termRef = useRef<WTerm | null>(null)
  const coresRef = useRef<Awaited<ReturnType<typeof loadGhosttyCores>> | null>(null)
  const nextRef = useRef(0)
  const clockRef = useRef(0)
  const buildRef = useRef(0)
  const [time, setTime] = useState(0)
  const [playing, setPlaying] = useState(true)
  const [speed, setSpeed] = useState<(typeof speeds)[number]>(1)
  const [skipping, setSkipping] = useState(true)
  const [ready, setReady] = useState(false)
  const [columns, setColumns] = useState(cast.width)

  // A seek builds a fresh terminal at the target: Ghostty never forgets cells inside one instance (ghostty-core.ts).
  const seek = useCallback(
    async (target: number) => {
      const host = hostRef.current
      if (!host) return
      const build = ++buildRef.current
      clockRef.current = target // the next key moves on from here, also while this screen is still being built
      setTime(target)
      const styleCell = await loadTerminalGlyphs(host)
      coresRef.current ??= await loadGhosttyCores("/terminal/ghostty-vt-0.6.1.wasm")
      if (build !== buildRef.current) return
      const { size, output, next } = screenAt(cast, target)
      termRef.current?.destroy()
      host.replaceChildren()
      const core = coresRef.current({
        scrollbackLimit: 10000,
        foregroundColor: theme.foreground,
        backgroundColor: theme.background,
      })
      const term = new WTerm(host, {
        core,
        autoResize: false,
        cols: size.columns,
        rows: size.rows,
        cursorBlink: false,
        styleCell,
      })
      const focused = document.activeElement
      await term.init()
      // The renderer takes the focus for typing; nobody types here, and the seek bar or button in use keeps it.
      if (host.contains(document.activeElement)) (document.activeElement as HTMLElement).blur()
      if (focused instanceof HTMLElement && focused !== document.body) focused.focus({ preventScroll: true })
      if (build !== buildRef.current) return term.destroy()
      term.setThemeColors(terminalThemeColors(theme))
      term.write(output)
      termRef.current = term
      nextRef.current = next
      clockRef.current = target
      setColumns(size.columns)
      setTime(target)
      setReady(true)
    },
    [cast, theme],
  )

  useEffect(() => {
    void seek(clockRef.current)
    const builds = buildRef
    const term = termRef
    return () => {
      builds.current++ // a build still loading drops itself
      term.current?.destroy()
      term.current = null
    }
  }, [seek])

  useEffect(() => {
    if (!playing || !ready) return
    let last = performance.now()
    let frame = requestAnimationFrame(function tick(now) {
      const term = termRef.current
      clockRef.current = Math.min(cast.duration, clockRef.current + ((now - last) / 1000) * speed)
      if (skipping) clockRef.current = skipPause(cast.events, nextRef.current, clockRef.current)
      last = now
      let output = ""
      for (
        ;
        nextRef.current < cast.events.length && cast.events[nextRef.current].time <= clockRef.current;
        nextRef.current++
      ) {
        const event = cast.events[nextRef.current]
        if (event.code === "o") output += event.data
        else if (event.code === "r") {
          const size = parseSize(event.data)
          if (!size) continue
          term?.resize(size.columns, size.rows)
          setColumns(size.columns)
        }
      }
      if (output) term?.write(output)
      setTime(clockRef.current)
      if (clockRef.current >= cast.duration) return setPlaying(false)
      frame = requestAnimationFrame(tick)
    })
    return () => cancelAnimationFrame(frame)
  }, [playing, ready, speed, skipping, cast])

  const toggle = () => {
    if (!playing && clockRef.current >= cast.duration) void seek(0)
    setPlaying(!playing)
  }

  const onKey = useEffectEvent((event: KeyboardEvent) => {
    const key = ready && playerKey(event)
    if (!key) return
    event.preventDefault()
    event.stopPropagation()
    if ("toggle" in key) toggle()
    else if ("move" in key) void seek(Math.min(cast.duration, Math.max(0, clockRef.current + key.move)))
    else setSpeed(speeds[Math.min(speeds.length - 1, Math.max(0, speeds.indexOf(speed) + (key.faster ? 1 : -1)))])
  })
  useEffect(() => {
    const listener = (event: KeyboardEvent) => onKey(event)
    window.addEventListener("keydown", listener, true) // before the terminal, which would take it as typing
    return () => window.removeEventListener("keydown", listener, true)
  }, [])

  // Drawn again with every frame while playing, and a long recording has very many events.
  const marks = useMemo(() => cast.events.filter((event) => event.code === "m"), [cast])
  const played = cast.duration ? (time / cast.duration) * 100 : 0
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-3" data-recording-player data-playing={playing || undefined}>
      <div
        className="@container min-h-[24rem] flex-1 overflow-auto rounded-lg px-3 pt-2 pb-1"
        style={{ background: theme.background }}
      >
        {/* A recording wider than its place gets smaller type, down to what can still be read; then it scrolls. */}
        <div
          ref={hostRef}
          className="terminal-host"
          style={
            {
              ...terminalThemeStyle(theme),
              "--term-font-size": `clamp(9px, ${100 / (columns * characterWidth)}cqw, 14px)`,
              "--term-row-height": "calc(var(--term-font-size) * 1.22)",
            } as React.CSSProperties
          }
        />
      </div>
      <div className="flex flex-wrap items-center gap-3 text-sm">
        <Button
          variant="outline"
          size="icon-lg"
          aria-label={playing ? "Pause" : "Play"}
          data-recording-toggle={playing ? "pause" : "play"}
          disabled={!ready}
          onClick={toggle}
        >
          {playing ? <PauseIcon /> : <PlayIcon />}
        </Button>
        <div className="relative min-w-40 flex-1">
          {/* Inset by half the thumb, so that a mark is where the thumb stands at its time. */}
          <div className="absolute inset-x-[7px] bottom-full">
            {marks.map((mark, index) => (
              <div
                key={index}
                className="absolute bottom-0.5 -translate-x-1/2"
                style={{ left: `${cast.duration ? (mark.time / cast.duration) * 100 : 0}%` }}
              >
                <HoverTip
                  label={`${formatClock(mark.time)} ${mark.data}`}
                  trigger={<button type="button" data-recording-mark onClick={() => void seek(mark.time)} />}
                  content={<span className="h-2 w-0.5 rounded-full bg-foreground/60" />}
                />
              </div>
            ))}
          </div>
          <input
            type="range"
            aria-label="Position"
            className="block h-1.5 w-full cursor-pointer appearance-none rounded-full outline-none focus-visible:ring-2 focus-visible:ring-ring/30 [&::-moz-range-thumb]:size-3.5 [&::-moz-range-thumb]:rounded-full [&::-moz-range-thumb]:border-0 [&::-moz-range-thumb]:bg-(--brand) [&::-webkit-slider-thumb]:size-3.5 [&::-webkit-slider-thumb]:appearance-none [&::-webkit-slider-thumb]:rounded-full [&::-webkit-slider-thumb]:bg-(--brand)"
            style={{ background: `linear-gradient(to right, var(--brand) ${played}%, var(--muted) ${played}%)` }}
            min={0}
            max={cast.duration || 0}
            step={0.1}
            value={time}
            disabled={!ready}
            onChange={(event) => void seek(Number(event.target.value))}
          />
        </div>
        <span className="text-muted-foreground tabular-nums" data-recording-time>
          {playerClock(time, cast.duration)}
        </span>
        <ToggleGroup
          value={[String(speed)]}
          onValueChange={(next) => next[0] && setSpeed(Number(next[0]) as (typeof speeds)[number])}
          variant="outline"
          spacing={0}
          aria-label="Speed"
        >
          {speeds.map((value) => (
            <ToggleGroupItem key={value} value={String(value)} className="tabular-nums">
              {value}×
            </ToggleGroupItem>
          ))}
        </ToggleGroup>
        <Label>
          <Switch checked={skipping} onCheckedChange={setSkipping} />
          Skip pauses
        </Label>
        <InfoTip label="Keyboard shortcuts">
          Space plays and pauses. The left and right arrow keys move 5 seconds. &lt; and &gt; change the speed.
        </InfoTip>
      </div>
    </div>
  )
}
