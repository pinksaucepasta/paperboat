"use client"

import { CopyIcons, useCopy } from "@/components/copy-button"
import { cn } from "@/lib/utils"

/** A value that never wraps: one line that scrolls sideways, and the fade it goes out under at the right edge. */
export const scrollLine = "no-scrollbar min-w-0 flex-1 overflow-x-auto whitespace-pre"
export const lineFade = "bg-linear-to-l from-muted from-60% to-transparent pl-8"

/**
 * The command is the click target: clicking anywhere on it copies it. A command never wraps: it
 * stays one line (one per command when there are several) and scrolls sideways under the copy
 * icon, which fades the text out beneath it.
 */
export function CommandBlock({
  command,
  label = "Copy command",
  wrap,
}: {
  command: string
  label?: string
  /** Wrap a long value (a code shown once) or a text in `words` instead of scrolling it sideways. */
  wrap?: boolean | "words"
}) {
  const { copied, copy } = useCopy(command)
  // The text stays readable (screen readers read the command); only the copy icon is the labelled
  // button. A click anywhere on the block copies too, for the mouse.
  return (
    <div
      onClick={copy}
      className="group/copy relative flex w-full cursor-pointer rounded-lg bg-muted text-left hover:bg-accent has-focus-visible:ring-2 has-focus-visible:ring-ring/30"
    >
      <code
        className={cn(
          "py-3 pr-12 pl-3.5 font-mono text-xs leading-relaxed",
          wrap === "words"
            ? "min-w-0 flex-1 break-words whitespace-pre-wrap"
            : wrap
              ? "min-w-0 flex-1 break-all whitespace-normal"
              : scrollLine,
        )}
      >
        {wrap === "words"
          ? // A line ends between words, not at the hyphens of "--url"; only a word longer than the line breaks.
            command.split(/(\s+)/).map((word, index) => (
              <span key={index} className={index % 2 ? undefined : "inline-block max-w-full"}>
                {word}
              </span>
            ))
          : command}
      </code>
      <span
        className={cn(
          // The command's own type and padding: the icon sits on the middle of its first line, one or several.
          "pointer-events-none absolute inset-y-0 right-0 flex items-start py-3 pr-3 text-xs leading-relaxed",
          // A line that scrolls sideways fades out under the button; wrapped text ends before it.
          // Rounded as the block's own corners, which it covers here.
          !wrap && cn(lineFade, "rounded-r-lg group-hover/copy:from-accent"),
        )}
      >
        <button
          type="button"
          aria-label={copied ? "Copied" : label}
          onClick={(event) => {
            event.stopPropagation()
            copy()
          }}
          className="pointer-events-auto flex h-[1lh] items-center rounded-sm outline-none"
        >
          <CopyIcons
            copied={copied}
            className={copied ? undefined : "text-muted-foreground group-hover/copy:text-foreground"}
          />
        </button>
      </span>
    </div>
  )
}
