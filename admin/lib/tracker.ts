const head = 5

/**
 * The part of a stack that is open at first: up to its fifth frame of our own code, and the whole of what leads there.
 * A stack with fewer shows five frames, or more until the last of ours.
 */
export function firstFrames<F extends { in_app: boolean }>(frames: F[]): F[] {
  let ours = 0
  const fifth = frames.findIndex((frame) => frame.in_app && ++ours === head)
  const end = fifth < 0 ? Math.max(head, frames.findLastIndex((frame) => frame.in_app) + 1) : fifth + 1
  return frames.slice(0, end)
}

/** The one call our own record names, as a stack; none when it names no file. */
export function sourceFrames(file?: string, line?: number | string, name?: string) {
  return file ? [{ file, line: Number(line) || undefined, function: name, in_app: true }] : []
}

/** The error's own words in a tracker's event, when the title does not say them already. */
export function trackerSaid(event: { title?: string; type?: string; value?: string; tags: Record<string, string> }) {
  const thrown = [event.type, event.value].filter(Boolean).join(": ")
  return event.tags.error_message || (thrown === event.title ? "" : thrown)
}
