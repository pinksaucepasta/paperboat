/** Work a closed page would end, such as a download or an upload: until it is let go, leaving the page asks first. */
const held = new Set<object>()
const ask = (event: BeforeUnloadEvent) => event.preventDefault()

/** Asks before the page is left until the returned function runs. */
export function keepPage(): () => void {
  const work = {}
  if (held.size === 0) window.addEventListener("beforeunload", ask)
  held.add(work)
  return () => {
    if (held.delete(work) && held.size === 0) window.removeEventListener("beforeunload", ask)
  }
}
