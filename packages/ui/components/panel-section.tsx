import { InfoTip } from "@/components/info-tip"

/** A titled part of a service's panel; `info` is what its ⓘ says. */
export function PanelSection({
  title,
  info,
  children,
}: {
  title: string
  info?: React.ReactNode
  children: React.ReactNode
}) {
  return (
    <section className="flex flex-col gap-3">
      <h3 className="flex items-center gap-1.5 text-sm font-medium">
        <span className="trim-cap">{title}</span>
        {info && <InfoTip label={`About ${title.toLowerCase()}`}>{info}</InfoTip>}
      </h3>
      {children}
    </section>
  )
}
