import { abuseMailbox } from "./site"

/**
 * The legal pages, and the facts only the company can supply. Every `TODO-USER` value below must be filled in
 * before launch; until then each legal page shows it highlighted and stays out of search (noindex).
 */
export type Legal = { slug: string; title: string; short: string; updated: string }

/** Date the current text of each page was written (ISO). Change it whenever the page's meaning changes. */
const updated = "2026-12-02"

export const legalPages: Legal[] = [
  { slug: "terms", title: "Terms of Service", short: "Terms", updated },
  { slug: "privacy", title: "Privacy Policy", short: "Privacy", updated },
  { slug: "acceptable-use", title: "Acceptable Use Policy", short: "Acceptable use", updated },
  { slug: "refunds", title: "Refund Policy", short: "Refunds", updated },
  { slug: "subprocessors", title: "Subprocessors", short: "Subprocessors", updated },
  { slug: "dpa", title: "Data Processing Addendum", short: "DPA", updated },
]

export const legalPage = (slug: string) => legalPages.find((page) => page.slug === slug)!

/** The legal mailboxes share the domain of the abuse mailbox the server publishes. */
function mailbox(name: string) {
  const domain = abuseMailbox?.split("@")[1]
  if (!domain) throw new Error("The server's client configuration publishes no abuse_mailbox; the legal pages need its domain")
  return `${name}@${domain}`
}

/** Facts about the operating company. Only the company can supply these; never guess them. */
export const company = {
  /** The two individuals who operate Paperboat (user decision 2026-11-19). */
  operators: "Pujan Modha and Anvit Dadape",
  /** Postal address for legal notices and the DMCA agent (user, 2026-11-19). */
  address: "3869 Miramar Street #4208, La Jolla, CA 92092, USA",
  law: "the State of California, United States, without regard to its conflict-of-law rules",
  courts: "the state and federal courts located in California",
  legalEmail: mailbox("legal"),
  abuseEmail: mailbox("abuse"),
  privacyEmail: mailbox("privacy"),
  /** General questions, press and careers (user, 2026-12-07). */
  contactEmail: mailbox("contact"),
  /** The user's final answer (2026-11-19). */
  effective: "14 November 2026",
}

/** True while any company fact is still missing: the pages are then drafts. */
export const legalDraft = Object.values(company).some((value) => value.startsWith("TODO-USER"))
