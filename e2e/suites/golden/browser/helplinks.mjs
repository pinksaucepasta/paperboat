// G-27: judging the console sidebar's Docs and Support links against the configured targets. Pure: no page, no network.
export const STATUS = /^(system )?status$/i
export const DOCS = /^(docs|documentation)$/i
export const SUPPORT = /^support$/i

// The same address however it is written: scheme, host (case ignored), path without a trailing slash, and query.
export const sameDocs = (href, wanted) => {
  try {
    const norm = (value) => {
      const url = new URL(value)
      return `${url.protocol}//${url.host.toLowerCase()}${url.pathname.replace(/\/+$/, "")}${url.search}`
    }
    return norm(href) === norm(wanted)
  } catch {
    return false
  }
}

// The address of a mailto: link without its query, case ignored; "" for anything that is not a mailto:.
export const mailAddress = (value) => {
  if (!/^mailto:/i.test(value || "")) return ""
  try {
    return decodeURIComponent(value.slice(7).split("?")[0]).trim().toLowerCase()
  } catch {
    return ""
  }
}
export const sameSupport = (href, wanted) => mailAddress(href) !== "" && mailAddress(href) === mailAddress(wanted)

// links: [{label, href}] read from the sidebar. Returns {docs, support, problems}.
export const judgeSidebar = (links, wantedDocs, wantedSupport) => {
  const docs = links.find(({ label }) => DOCS.test(label))
  const support = links.find(({ label }) => SUPPORT.test(label))
  const problems = []
  if (!docs) problems.push("no Docs link in the sidebar")
  else if (!sameDocs(docs.href, wantedDocs)) problems.push(`the Docs link points at ${docs.href}, expected ${wantedDocs}`)
  if (!support) problems.push("no Support link in the sidebar")
  else if (!sameSupport(support.href, wantedSupport)) problems.push(`the Support link points at ${support.href}, expected ${wantedSupport}`)
  return { docs, support, problems }
}
