import type { Machine } from "@/lib/api"

/** What you may use on a machine you see only through a rule for its ports, services or exit node: "Ports 22, 8000-8100 · nas · Exit node". */
export function reachLabel(reach: NonNullable<Machine["reach"]>): string {
  const ports = reach.ports.split(",").filter(Boolean)
  return (
    [
      ports.length > 0 && `${ports.length === 1 && !ports[0].includes("-") ? "Port" : "Ports"} ${ports.join(", ")}`,
      ...reach.services,
      reach.exit_node && "Exit node",
    ]
      .filter(Boolean)
      .join(" · ") || "Recordings"
  )
}
