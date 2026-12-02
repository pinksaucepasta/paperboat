/** Helpers the comparison files share (kept out of compare-data.ts so those files don't import it at run time). */
import type { Cells, RowId } from "../compare-data"

/** Builds cells from `[text, source key]` pairs and the product's source pages. */
export function cells(sources: Record<string, string>, values: Record<RowId, [string, string?]>): Cells {
  return Object.fromEntries(
    Object.entries(values).map(([row, [text, key]]) => {
      if (key && !sources[key]) throw new Error(`compare-data: unknown source ${key} for ${row}`)
      return [row, { text, source: key ? sources[key] : undefined }]
    }),
  ) as Cells
}
