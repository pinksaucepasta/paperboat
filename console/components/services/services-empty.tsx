import { PlusIcon, ShareNetworkIcon } from "@phosphor-icons/react"
import { Button } from "@/components/ui/button"
import { Empty, EmptyContent, EmptyHeader, EmptyMedia, EmptyTitle } from "@/components/ui/empty"

const steps = [
  { title: "Discover", line: "Scan a machine’s network." },
  { title: "Publish", line: "Give a host or port a name." },
  { title: "Allow", line: "Add an access rule for others." },
]

export function PublishButton({ onClick }: { onClick: () => void }) {
  return (
    <Button size="lg" onClick={onClick}>
      <PlusIcon data-icon="inline-start" />
      Publish a service
    </Button>
  )
}

/** No service yet: the three steps in order, and the one button that starts them. */
export function ServicesEmpty({ action }: { action: React.ReactNode }) {
  return (
    <Empty className="py-16">
      <EmptyHeader>
        <EmptyMedia variant="icon">
          <ShareNetworkIcon />
        </EmptyMedia>
        <EmptyTitle>No services yet</EmptyTitle>
      </EmptyHeader>
      <EmptyContent>
        <ol className="grid w-full max-w-xl gap-4 text-left text-sm sm:grid-cols-3">
          {steps.map((step, index) => (
            <li key={step.title} className="flex flex-col gap-0.5">
              <span className="font-medium">
                {index + 1}. {step.title}
              </span>
              <span className="text-muted-foreground">{step.line}</span>
            </li>
          ))}
        </ol>
        {action}
      </EmptyContent>
    </Empty>
  )
}
