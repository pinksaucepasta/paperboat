import { InfoTip } from "@/components/info-tip"

/** A titled part of a service's panel; `info` is what its ⓘ says, `action` stands at the right of the title. */
export function PanelSection({
  title,
  info,
  action,
  children,
}: {
  title: string
  info?: React.ReactNode
  action?: React.ReactNode
  children: React.ReactNode
}) {
  const heading = (
    <h3 className="flex min-w-0 items-center gap-1.5 text-sm font-medium">
      <span className="truncate-x trim-cap" title={title}>
        {title}
      </span>
      {info && <InfoTip label={`About ${title.toLowerCase()}`}>{info}</InfoTip>}
    </h3>
  )
  return (
    <section className="flex flex-col gap-3">
      {action ? (
        <div className="flex items-center justify-between gap-3">
          {heading}
          {action}
        </div>
      ) : (
        heading
      )}
      {children}
    </section>
  )
}
