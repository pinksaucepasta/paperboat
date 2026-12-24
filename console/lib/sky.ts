/** The sky of the overview's sea card at the viewer's local hour. */
export function skyAt(hour: number): "dawn" | "day" | "dusk" | "night" {
  if (hour < 5 || hour >= 20) return "night"
  if (hour < 8) return "dawn"
  return hour < 17 ? "day" : "dusk"
}
