"use client"

import { WarningCircleIcon } from "@phosphor-icons/react"
import { useMutation, useQueryClient } from "@tanstack/react-query"
import { patchRoute, routesQuery, tunnelHealthQuery } from "@/lib/tunnels"
import { useApiQuery } from "@/lib/api"
import { Button } from "@/components/button"
import { ErrorMessage } from "@/components/error-reference"

/** The certificate an app shows that can't be verified, and the button that trusts exactly that one; nothing without one. */
export function TrustCertificate({ id }: { id: string }) {
  const queryClient = useQueryClient()
  const found = useApiQuery(tunnelHealthQuery(id)).data?.untrusted_certificate
  const trust = useMutation({
    mutationFn: async (sent: NonNullable<typeof found>) => {
      const route = (await queryClient.fetchQuery(routesQuery(id))).find((each) => each.id === sent.route_id)
      if (!route) throw new Error("This tunnel’s route is gone.")
      const { scheme, address, service, preserve_host, host_override, tls } = route.origin
      await patchRoute(route, {
        origin: {
          scheme,
          address,
          ...(service && { service: { id: service.id, port: service.port } }),
          preserve_host,
          host_override,
          tls: { ...tls, verification: "pinned", ca_pem: undefined, pin: sent.pin },
        },
      })
    },
    onSettled: () => queryClient.invalidateQueries({ queryKey: ["tunnel", id] }),
  })
  if (!found) return null
  return (
    <>
      <p className="font-mono text-xs break-all text-muted-foreground">{found.pin}</p>
      {trust.isError && (
        <p className="text-sm text-destructive">
          <ErrorMessage error={trust.error} />
        </p>
      )}
      <Button size="lg" disabled={trust.isPending} onClick={() => trust.mutate(found)}>
        {trust.isPending ? "Saving…" : "Trust this certificate"}
      </Button>
    </>
  )
}

/** Asks about the certificate of a device just shared over HTTPS, then shows its address (`children`). */
export function CertificateFirst({
  id,
  name,
  ask,
  onDone,
  children,
}: {
  id: string
  /** The app or device. */
  name: string
  ask: boolean
  onDone: () => void
  children: React.ReactNode
}) {
  const health = useApiQuery({ ...tunnelHealthQuery(id), enabled: ask, refetchInterval: 2_000 }).data
  if (!ask || !health?.untrusted_certificate) return children
  return (
    <div className="flex flex-col items-center gap-3 py-4 text-center">
      <WarningCircleIcon weight="fill" className="size-10 text-warning" />
      <p className="font-medium">Trust the certificate of {name}?</p>
      <p role="status" className="text-sm text-muted-foreground">
        It can’t be verified, as with most devices, which make their own. The tunnel stays closed until you trust it,
        and closes again if another one shows up.
      </p>
      <TrustCertificate id={id} />
      <Button variant="secondary" size="lg" onClick={onDone}>
        Not now
      </Button>
    </div>
  )
}
