/** The sea card's sky at any moment of the viewer's day (components/paperboat-card.tsx). Hours are 0 to 24. */

/** Hour, sky top, sky bottom, front wave, strength of the back wave. The colours blend from one row to the next. */
const colours: [number, string, string, string, number][] = [
  [0, "#10162c", "#1f2c54", "#172241", 0.07],
  [4.6, "#141b36", "#2a3560", "#1a2646", 0.07],
  [5.7, "#3d4a86", "#c98a86", "#3b4680", 0.12],
  [6.8, "#5f7fc4", "#f0c09c", "#4967ad", 0.17],
  [8.5, "#4482db", "#94bfec", "#3c76d2", 0.19],
  [12.5, "#3476da", "#82b4ed", "#386fce", 0.18],
  [16, "#3f79d2", "#9dbbe2", "#3b6cc3", 0.18],
  [17.4, "#5268b4", "#eeb183", "#45569f", 0.16],
  [18.3, "#3e3f7c", "#cd7672", "#40407c", 0.13],
  [19.4, "#1f2750", "#574a78", "#262d58", 0.09],
  [21, "#10162c", "#1f2c54", "#172241", 0.07],
  [24, "#10162c", "#1f2c54", "#172241", 0.07],
]

export const clamp = (x: number) => Math.max(0, Math.min(1, x))

const mix = (a: string, b: string, f: number) =>
  "#" +
  [1, 3, 5]
    .map((i) =>
      Math.round(parseInt(a.slice(i, i + 2), 16) * (1 - f) + parseInt(b.slice(i, i + 2), 16) * f)
        .toString(16)
        .padStart(2, "0"),
    )
    .join("")

export const hourOf = (at = new Date()) => at.getHours() + at.getMinutes() / 60

/** One arc, from `from` for `length` hours: `t` is how far along (0 to 1, the card places it), `y` highest in the middle. */
function arc(hour: number, from: number, length: number) {
  const gone = ((hour - from + 24) % 24) / length
  const t = gone > 1.5 ? gone - 24 / length : gone
  return { t: clamp(t), y: 122 - 96 * Math.sin(Math.PI * Math.min(1.08, Math.max(-0.08, t))) }
}

export function skyAt(hour: number) {
  const next = colours.findIndex((row) => row[0] > hour)
  const i = next < 1 ? colours.length - 1 : next
  const a = colours[i - 1]
  const b = colours[i]
  const f = (hour - a[0]) / (b[0] - a[0])
  const sun = arc(hour, 5.6, 12.8)
  const high = clamp((104 - sun.y) / 60)
  return {
    top: mix(a[1], b[1], f),
    bottom: mix(a[2], b[2], f),
    front: mix(a[3], b[3], f),
    back: a[4] + (b[4] - a[4]) * f,
    sun: {
      ...sun,
      up: hour > 5.2 && hour < 18.8,
      core: mix("#ffd9a0", "#fffbe6", high),
      rim: mix("#ff9a5c", "#ffe07a", high),
    },
    moon: { ...arc(hour, 18.2, 11.6), opacity: clamp(hour > 12 ? (hour - 18.3) / 1.2 : 6 - hour) },
    stars: clamp(hour > 12 ? (hour - 18.6) / 1.8 : (5.8 - hour) / 1.3),
  }
}

/** The moon as it is at `at`: 0 new, 0.5 full. */
export const moonPhase = (at: Date) => ((((at.getTime() / 864e5 - 10962.76) / 29.530588) % 1) + 1) % 1

/** The lit part of a moon of radius 15 around (16, 16). */
export function litMoon(phase: number) {
  const k = Math.cos(phase * 2 * Math.PI)
  const waxing = phase < 0.5
  return `M16 1A15 15 0 0 ${waxing ? 1 : 0} 16 31A${Math.abs(k) * 15} 15 0 0 ${k > 0 === waxing ? 0 : 1} 16 1Z`
}
