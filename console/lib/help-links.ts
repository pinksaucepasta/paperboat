/**
 * The sidebar's Docs and Support links, from PAPERBOAT_DOCS_URL and PAPERBOAT_SUPPORT_EMAIL (lib/runtime-config.ts); a link
 * whose value is empty is not shown. No address is written in code.
 */
export function helpLinks(docsUrl?: string, supportEmail?: string): { docsHref?: string; supportHref?: string } {
  return { docsHref: docsUrl || undefined, supportHref: supportEmail ? `mailto:${supportEmail}` : undefined }
}
