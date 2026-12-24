import { InfoIcon, WarningIcon, WarningOctagonIcon, XIcon } from "@phosphor-icons/react/dist/ssr"

type Shown = { title: string; body: string; link: string }

const icons: Record<string, React.ReactNode> = {
  info: <InfoIcon weight="fill" className="size-4 shrink-0" />,
  warning: <WarningIcon weight="fill" className="size-4 shrink-0 text-amber-600 dark:text-amber-400" />,
  critical: <WarningOctagonIcon weight="fill" className="size-4 shrink-0 text-destructive" />,
}

/** A banner as the console draws it (console/components/announcement-banner.tsx). */
export function BannerPreview({
  title,
  body,
  link,
  severity,
  dismissible,
}: Shown & { severity: string; dismissible: boolean }) {
  return (
    <div className="flex items-start gap-3 rounded-lg bg-surface px-4 py-2.5 text-sm" data-preview="banner">
      <span className="flex h-[1lh] items-center">{icons[severity]}</span>
      <p className="min-w-0 flex-1 wrap-anywhere">
        <span className="font-medium">{title || "Title"}</span>
        {body && <span className="text-muted-foreground"> {body}</span>}
        {link && <span className="ml-3 font-medium whitespace-nowrap underline underline-offset-4">Learn more</span>}
      </p>
      {dismissible && (
        <XIcon aria-label="Users can close it" className="mt-0.5 size-4 shrink-0 text-muted-foreground" />
      )}
    </div>
  )
}

/** A row of the console's bell. */
export function BellPreview({ title, body, link }: Shown) {
  return (
    <div className="flex flex-col gap-2 rounded-lg bg-surface px-4 py-3 text-sm" data-preview="bell">
      <span className="flex min-w-0 items-center gap-2">
        <span className="size-2 shrink-0 rounded-full bg-primary" aria-hidden />
        <span className="min-w-0 font-medium wrap-anywhere">{title || "Title"}</span>
      </span>
      {body && <p className="wrap-anywhere text-muted-foreground">{body}</p>}
      <span className="flex items-center gap-3 text-xs text-muted-foreground">
        Just now
        {link && <span className="font-medium underline underline-offset-4">Learn more</span>}
      </span>
    </div>
  )
}
