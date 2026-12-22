"use client"

// Loaded only when a diff is opened (policy-history.tsx), so this file is the one place that imports the diff library.
import {
  preloadHighlighter,
  registerCustomCSSVariableTheme,
  registerCustomLanguage,
  type FileDiffMetadata,
} from "@pierre/diffs"
import { FileDiff, Virtualizer } from "@pierre/diffs/react"

const mix = (color: string) => `color-mix(in oklab, ${color} 60%, var(--foreground))`

// The theme is the console's own CSS variables, so it follows light and dark by itself.
registerCustomCSSVariableTheme("paperboat", {
  foreground: "var(--foreground)",
  background: "var(--surface)",
  "token-keyword": mix("var(--brand)"), // JSON keys
  "token-string-expression": mix("var(--success)"),
  "token-constant": mix("var(--warning)"),
  "token-comment": "var(--muted-foreground)",
  "token-punctuation": "var(--muted-foreground)",
})
registerCustomLanguage("jsonc", () => import("@shikijs/langs/jsonc"))

const style = {
  // The host would otherwise follow the system's scheme rather than the console's theme.
  colorScheme: "inherit",
  "--diffs-font-family": "var(--font-jetbrains-mono)",
  "--diffs-header-font-family": "var(--font-sans)",
  "--diffs-font-size": "12px",
  "--diffs-line-height": "20px",
  "--diffs-addition-color-override": "var(--success)",
  "--diffs-deletion-color-override": "var(--destructive)",
} as React.CSSProperties

/** The grammar, theme and line diff, so that what renders next is complete. */
export async function loadDiff(before: string, after: string, signal: AbortSignal) {
  const [diff] = await Promise.all([
    new Promise<FileDiffMetadata>((resolve, reject) => {
      const worker = new Worker(new URL("./policy-diff.worker.ts", import.meta.url), { type: "module" })
      const stop = () => worker.terminate()
      signal.addEventListener("abort", stop)
      worker.onmessage = ({ data }) => {
        stop()
        resolve(data)
      }
      worker.onerror = () => {
        stop()
        reject(new Error("The diff could not be computed."))
      }
      worker.postMessage({ before, after })
    }),
    preloadHighlighter({ themes: ["paperboat"], langs: ["jsonc"] }),
  ])
  return diff
}

export function PolicyDiff({ diff, split }: { diff: FileDiffMetadata; split: boolean }) {
  return (
    // Only the lines in view are in the DOM, so a large file stays quick.
    <Virtualizer className="max-h-[70vh] overflow-auto">
      <FileDiff
        fileDiff={diff}
        style={style}
        options={{
          theme: "paperboat",
          diffStyle: split ? "split" : "unified",
          overflow: "wrap",
          lineDiffType: "word",
          disableFileHeader: true,
        }}
      />
    </Virtualizer>
  )
}
