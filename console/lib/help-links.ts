/**
 * The sidebar's Docs and Support links, from NEXT_PUBLIC_PAPERBOAT_DOCS_URL and NEXT_PUBLIC_PAPERBOAT_SUPPORT_EMAIL (build
 * time, like the other public values); a link whose value is empty is not shown. No address is written in code.
 */
export function helpLinks(docsUrl?: string, supportEmail?: string): { docsHref?: string; supportHref?: string } {
  return { docsHref: docsUrl || undefined, supportHref: supportEmail ? `mailto:${supportEmail}` : undefined }
}
