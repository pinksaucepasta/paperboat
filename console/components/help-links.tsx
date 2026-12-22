"use client"

import { ArrowSquareOutIcon, BookOpenIcon, LifebuoyIcon, PulseIcon, QuestionIcon } from "@phosphor-icons/react"
import { createContext, useContext } from "react"
import { helpLinks } from "@/lib/help-links"
import { Button } from "@/components/ui/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "@/components/ui/dropdown-menu"

/** Where the status page is; the server knows it (lib/status-url.ts). */
export const StatusUrl = createContext<string | undefined>(undefined)

/** Docs, support and status, in the help menu and ⌘K; one whose address is not configured is left out. The NEXT_PUBLIC_ names are read literally so the build inlines them. */
export function useHelp() {
  const { docsHref, supportHref } = helpLinks(process.env.NEXT_PUBLIC_PAPERBOAT_DOCS_URL, process.env.NEXT_PUBLIC_PAPERBOAT_SUPPORT_EMAIL)
  const status = useContext(StatusUrl)
  return [
    { id: "docs", title: "Docs", words: "help documentation guide manual", icon: BookOpenIcon, href: docsHref },
    { id: "support", title: "Support", words: "help contact email mail bug", icon: LifebuoyIcon, href: supportHref },
    { id: "status", title: "Status", words: "help outage incident uptime", icon: PulseIcon, href: status },
  ].flatMap(({ href, ...entry }) => (href ? [{ ...entry, href, page: !href.startsWith("mailto:") }] : []))
}

/** "?" beside the account menu, at the foot of the sidebar on every page. */
export function HelpMenu() {
  const entries = useHelp()
  if (!entries.length) return null
  return (
    <DropdownMenu>
      <DropdownMenuTrigger
        render={
          <Button variant="ghost" size="icon" aria-label="Help" className="shrink-0 text-muted-foreground hover:text-foreground" />
        }
      >
        <QuestionIcon className="size-4" />
      </DropdownMenuTrigger>
      <DropdownMenuContent side="top" align="end" className="min-w-44">
        {entries.map(({ id, title, icon: Icon, href, page }) => (
          <DropdownMenuItem key={id} render={<a href={href} {...(page && { target: "_blank", rel: "noopener noreferrer" })} />}>
            <Icon /> {title}
            {page && <ArrowSquareOutIcon aria-hidden className="ml-auto text-muted-foreground" />}
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
