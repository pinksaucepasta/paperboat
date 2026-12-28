export const regionIdLabel = "ID"

/** The short explanation under a region's ID field, shared by the console and the admin panel. */
export function RegionIdHint({ id, domain, wrong }: { id: string; domain?: string; wrong: boolean }) {
  if (wrong) return "Lowercase letters, digits and dashes. It starts with a letter and doesn’t end with a dash."
  return (
    <>
      Part of your TCP and UDP tunnel addresses:{" "}
      <span className="font-mono wrap-anywhere text-foreground">
        {id || "eu"}.{domain ?? "your-domain.com"}:12345
      </span>
      . It can’t be changed later.
    </>
  )
}
