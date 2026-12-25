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
