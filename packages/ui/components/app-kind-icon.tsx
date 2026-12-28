import { cn } from "cn"

const places = [56, 128, 200]

/** The shared icon for a machine running the Paperboat app: nine dots, as heavy as the filled system logos beside it. */
export function AppKindIcon({ className }: { className?: string }) {
  return (
    <svg viewBox="0 0 256 256" fill="currentColor" aria-hidden className={cn("size-4 shrink-0", className)}>
      {places.flatMap((y) => places.map((x) => <circle key={`${x} ${y}`} cx={x} cy={y} r={26} />))}
    </svg>
  )
}
