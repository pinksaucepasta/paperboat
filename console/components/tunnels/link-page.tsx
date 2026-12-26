"use client"

import { ArrowSquareOutIcon } from "@phosphor-icons/react"
import Link from "next/link"
import { Fragment, type ReactNode } from "react"
import { ApiError, useMachine } from "@/lib/api"
import { hostOf, isWebAddress } from "@/lib/tunnels"
import { CopyIcons, useCopy } from "@/components/copy-button"
import { Detail } from "@/components/detail"
import { SectionHeading } from "@/components/section"
import { Button } from "@/components/button"
import { Skeleton } from "@/components/ui/skeleton"

/*
 * The page of a tunnel, temporary or lasting: the link and its state, what people come to do with it, then who can open
 * it, and the facts last. Both pages are built from these parts, so they read the same.
 */

/** The top of the page. A temporary tunnel's link is its title; a lasting one's name is, with the link under it. */
export function LinkHeader({
  title,
  link,
  state,
  children,
}: {
  title?: ReactNode
  /** The address as a link, with its own controls beside it. */
  link: ReactNode
  /** Status, where it runs, when it ends. */
  state: ReactNode
  /** The page's actions, Open last. */
  children?: ReactNode
}) {
  return (
    <div className="flex flex-wrap items-start justify-between gap-x-4 gap-y-4" data-link-header>
      <div className="flex min-w-0 flex-1 basis-80 flex-col gap-2">
        {title}
        {link}
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm text-muted-foreground">{state}</div>
      </div>
      {children && <div className="flex flex-wrap items-center gap-2 max-sm:w-full max-sm:*:flex-1">{children}</div>}
    </div>
  )
}

/** An address that breaks, where it is too long for the line, after a dot or an IPv6 group: not in a word, nor before its port. */
export function AddressText({ value }: { value: string }) {
  if (/^[\d.]+(:\d+)?$/.test(value)) return value
  return value.split(value.startsWith("[") ? /(?<=[^\]]:)/ : /(?<=\.)/).map((part, index) => (
    <Fragment key={index}>
      {index > 0 && <wbr />}
      {part}
    </Fragment>
  ))
}

/** The address, opened on click; a host:port is only text. */
export function LinkAddress({ href, className }: { href: string; className?: string }) {
  const text = <AddressText value={hostOf(href)} />
  if (!isWebAddress(href)) return <span className={`min-w-0 font-mono wrap-anywhere ${className ?? ""}`}>{text}</span>
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener"
      className={`min-w-0 font-mono wrap-anywhere underline-offset-4 outline-none hover:underline focus-visible:underline ${className ?? ""}`}
    >
      {text}
    </a>
  )
}

/** Copy link, then Open: what most visits are for. */
export function LinkActions({
  href,
  command,
}: {
  href: string
  /** It is a pb command, not an address. */ command?: boolean
}) {
  const { copied, copy } = useCopy(href)
  return (
    <>
      <Button variant="outline" size="lg" onClick={copy}>
        <CopyIcons copied={copied} data-icon="inline-start" />
        {copied ? "Copied" : isWebAddress(href) ? "Copy link" : command ? "Copy command" : "Copy address"}
      </Button>
      {isWebAddress(href) && (
        <Button size="lg" render={<a href={href} target="_blank" rel="noopener" />} nativeButton={false}>
          <ArrowSquareOutIcon data-icon="inline-start" />
          Open
        </Button>
      )}
    </>
  )
}

/** "on homelab", linked to that machine's Tunnels tab; a placeholder until its name is known, and
 *  "a machine" when it could not be read, so what is below stays put. */
export function OnMachine({ id }: { id: string }) {
  const { data: machine, isPending, error } = useMachine(id)
  // Not found: a machine that is gone or not shared with you, so nothing is said about it.
  const unread = error && !(error instanceof ApiError && error.status === 404)
  if (!machine && !unread)
    return isPending && id ? (
      <span className="whitespace-nowrap">
        on <Skeleton className="inline-block h-3 w-16 align-middle" />
      </span>
    ) : null
  return (
    <span>
      on{" "}
      <Link
        href={`/machines/${encodeURIComponent(id)}/tunnels`}
        className="text-foreground underline-offset-4 hover:underline"
      >
        {machine?.alias ?? "a machine"}
      </Link>
    </span>
  )
}

/** The current answer to "who can open it", with what it means beside it; `choice` makes it changeable. */
export function AudienceRow({ label, detail, choice }: { label: string; detail?: string; choice?: ReactNode }) {
  return (
    <div className="flex min-h-12 flex-wrap items-center gap-x-3 gap-y-0.5 border-b border-divider py-3 text-sm">
      {choice ?? <span className="font-medium">{label}</span>}
      <span className="text-muted-foreground">{detail}</span>
    </div>
  )
}

/** The loaded page with placeholders for its values. */
export function LinkPageSkeleton({ titled, details }: { titled?: boolean; details: string[] }) {
  return (
    <>
      <LinkHeader
        title={titled && <Skeleton className="my-1 h-6 w-48" />}
        link={<Skeleton className={titled ? "my-0.5 h-4 w-72 max-w-full" : "my-1 h-5 w-80 max-w-full"} />}
        state={<Skeleton className="my-0.5 h-4 w-56" />}
      >
        <Skeleton className="h-9 w-20" />
        <Skeleton className="h-9 w-32" />
        <Skeleton className="h-9 w-28" />
        <Skeleton className="h-9 w-20" />
      </LinkHeader>
      <section className="flex flex-col gap-3">
        <SectionHeading title="Who can open it" />
        <div className="flex h-12 items-center border-y border-divider">
          <Skeleton className="h-4 w-40" />
        </div>
      </section>
      <section className="flex flex-col gap-3">
        <SectionHeading title="Details" />
        <dl className="grid border-t border-divider sm:grid-cols-2 sm:gap-x-10">
          {details.map((label) => (
            <Detail key={label} label={label}>
              <Skeleton className="h-4 w-32 max-w-full" />
            </Detail>
          ))}
        </dl>
      </section>
    </>
  )
}
