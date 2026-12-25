import type { InboxFile } from "@/lib/files"

/*
 * What is selected in an Inbox, across its folders, by id. A ticked folder stands for everything in it, so nothing under
 * it is in the selection beside it and nothing goes twice. `above`: the ids of the folders an entry lies in, outermost first.
 */
export type Picked = { file: InboxFile; above: string[] }
export type Selection = ReadonlyMap<string, Picked>
/** What a folder holds, as last listed; undefined while it isn't. */
export type Children = (folderId: string) => InboxFile[] | undefined

/** Selected itself, or by a folder it lies in. */
export const isTicked = (selection: Selection, { file, above }: Picked) =>
  selection.has(file.id) || above.some((id) => selection.has(id))

/** A folder that isn't ticked but has something selected inside. */
export const isPartly = (selection: Selection, entry: Picked) =>
  !isTicked(selection, entry) && [...selection.values()].some((one) => one.above.includes(entry.file.id))

const without = (selection: Selection, folderId: string) =>
  new Map([...selection].filter(([, one]) => !one.above.includes(folderId)))

/** Ticking a folder selects it alone: what was selected inside it is part of it now. */
export function tick(selection: Selection, { file, above }: Picked): Selection {
  return without(selection, file.id).set(file.id, { file, above })
}

/**
 * Unticking something under a ticked folder selects the folder's other content instead, at each level down to it.
 */
export function untick(selection: Selection, { file, above }: Picked, children: Children): Selection {
  const next = without(selection, file.id)
  next.delete(file.id)
  const from = above.findIndex((id) => next.has(id))
  if (from < 0) return next
  next.delete(above[from])
  const path = [...above, file.id]
  for (let level = from; level < above.length; level++)
    for (const child of children(above[level]) ?? [])
      if (child.id !== path[level + 1]) next.set(child.id, { file: child, above: above.slice(0, level + 1) })
  return next
}

/**
 * The selection without what a listing no longer has (`top`: the Inbox itself). What isn't listed right now stays.
 * The same selection when nothing left it.
 */
export function prune(selection: Selection, top: InboxFile[] | undefined, children: Children): Selection {
  const kept = [...selection].filter(([id, { above }]) =>
    [...above, id].every((one, level) => {
      const listed = level ? children(above[level - 1]) : top
      return !listed || listed.some((file) => file.id === one)
    }),
  )
  return kept.length === selection.size ? selection : new Map(kept)
}
