"use client"

import { PlusIcon } from "@phosphor-icons/react"
import { useDeferredValue } from "react"
import { useApiQuery, useWorkspace, type Machine } from "@/lib/api"
import { servicesQuery } from "@/lib/services"
import { useShellState } from "@/lib/use-shell-state"
import { SearchField, ViewToggle } from "@/components/list-toolbar"
import { SectionHeading } from "@/components/section"
import { DiscoveredList } from "@/components/services/discovered-list"
import { PublishDialog, type PublishDraft } from "@/components/services/publish-dialog"
import { PublishedList } from "@/components/services/published-list"
import { Button } from "@/components/ui/button"

type View = "published" | "discovered"

/** The Services section of the Network page. */
export function ServicesSection() {
  return (
    <section id="services" className="flex flex-col gap-3">
      <SectionHeading title="Services" />
      <ServicesView />
    </section>
  )
}

/**
 * Published services and what a scan found, for every machine or for one (`machine`: its own tab). Publishing is
 * one dialog, opened by the button or by a discovered host with its fields filled in.
 */
export function ServicesView({ machine }: { machine?: Machine }) {
  const workspace = useWorkspace()
  // Owners and admins (everyone in a personal workspace) publish names that cover more than one machine.
  const wide = workspace?.kind === "personal" || workspace?.role === "owner" || workspace?.role === "admin"
  const [view, setView] = useShellState<View>("services/services-view.tsx:view", "published")
  const [search, setSearch] = useShellState("services/services-view.tsx:search", "")
  const [publishing, setPublishing] = useShellState<PublishDraft | null>("services/services-view.tsx:publishing", null)
  const q = useDeferredValue(search.trim())
  const services = useApiQuery(servicesQuery(machine?.id, "", 1))
  // With nothing published the empty state carries the one primary button.
  const none = services.data?.total === 0

  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        {!none && (
          <div className="w-full sm:w-auto sm:max-w-sm sm:flex-1">
            <SearchField value={search} onChange={setSearch} placeholder="Search services" />
          </div>
        )}
        <ViewToggle
          value={view}
          onChange={setView}
          views={[
            { value: "published", label: "Published", count: services.data?.total },
            { value: "discovered", label: "Discovered" },
          ]}
        />
        {!none && (
          <div className="ml-auto">
            <Button size="lg" onClick={() => setPublishing({})}>
              <PlusIcon data-icon="inline-start" />
              Publish a service
            </Button>
          </div>
        )}
      </div>
      {view === "published" ? (
        <PublishedList machine={machine} q={q} onPublish={() => setPublishing({})} />
      ) : (
        <DiscoveredList machine={machine} q={q} onPublish={setPublishing} />
      )}
      {publishing && (
        <PublishDialog machine={machine} draft={publishing} wide={wide} onClose={() => setPublishing(null)} />
      )}
    </div>
  )
}
