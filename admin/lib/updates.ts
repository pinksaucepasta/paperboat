import type { components } from "@/lib/api-schema"

type Step = components["schemas"]["UpdateStep"]

export const stepStates: Record<Step["state"], string> = {
  waiting: "Waiting",
  running: "Updating",
  updated: "Updated",
  failed: "Failed",
  skipped: "Skipped",
}
export const weekdays = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday"]

/** A region the server's version has not reached: it can be updated by itself, never past the server. */
export const behind = (step: Step, serverVersion: string) =>
  step.part === "region" && Boolean(step.region) && step.state !== "updated" && step.version !== serverVersion

/** Every region in the order they are updated: the chosen ones first, then the others by their ID, as the server does it. */
export const inOrder = <R extends { id: string }>(regions: R[], order: string[]): R[] => {
  const place = (id: string) => (order.includes(id) ? order.indexOf(id) : order.length)
  return [...regions].sort((a, b) => place(a.id) - place(b.id) || (a.id < b.id ? -1 : 1))
}
