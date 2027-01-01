import { consoleUrl, docsUrl, sourceUrl } from "./site"
import { compares } from "./compare-data"
import { useCases } from "./features"
import { legalPages } from "./legal-data"

/** The site's navigation, in one place: the header and the footer both read it. */
export type NavLink = { href: string; label: string }

export const useCaseLinks: NavLink[] = useCases.map((item) => ({ href: `/use-cases/${item.slug}/`, label: item.name }))
export const compareLinks: NavLink[] = compares.map((item) => ({ href: `/compare/${item.slug}/`, label: item.label }))

/** The header's plain links, after the Features menu. */
export const topLinks: NavLink[] = [
  { href: "/pricing/", label: "Pricing" },
  { href: docsUrl, label: "Docs" },
  { href: "/compare/", label: "Compare" },
  { href: "/blog/", label: "Blog" },
]

/** The comparisons the footer lists by name; the rest are one click away on /compare. */
const footerCompares = ["tailscale", "ngrok", "cloudflare-tunnel", "teleport", "netbird"]

export const footerColumns: { title: string; links: NavLink[] }[] = [
  {
    title: "Product",
    links: [
      { href: "/features/", label: "Features" },
      { href: "/apps/", label: "Apps" },
      { href: "/pricing/", label: "Pricing" },
      { href: "/security/", label: "Security" },
      { href: docsUrl, label: "Docs" },
      { href: "/blog/", label: "Blog" },
      { href: consoleUrl, label: "Console" },
    ],
  },
  { title: "Use cases", links: useCaseLinks },
  {
    title: "Compare",
    links: [
      ...compareLinks.filter((link) => footerCompares.some((slug) => link.href === `/compare/${slug}/`)),
      { href: "/compare/", label: "All comparisons" },
    ],
  },
  {
    title: "Company",
    links: [
      { href: "/about/", label: "About" },
      { href: "/mission/", label: "Mission" },
      { href: "/careers/", label: "Careers" },
      { href: "/brand/", label: "Brand" },
      { href: "/contact/", label: "Contact" },
    ],
  },
  {
    title: "Resources",
    links: [
      { href: new URL("/quick-start", docsUrl).href, label: "Quick start" },
      { href: new URL("/self-hosting", docsUrl).href, label: "Self-hosting guide" },
      { href: new URL("/reference/pb", docsUrl).href, label: "Commands" },
      { href: new URL("/troubleshooting", docsUrl).href, label: "Troubleshooting" },
      { href: `${sourceUrl}/blob/main/ROADMAP.md`, label: "Roadmap" },
      { href: sourceUrl, label: "Source code" },
      { href: "/report-abuse/", label: "Report abuse" },
    ],
  },
]

/** The legal pages, in the footer's bottom row. */
export const legalLinks: NavLink[] = [
  ...legalPages.map((page) => ({ href: `/legal/${page.slug}/`, label: page.short })),
  { href: "/third-party-notices.txt", label: "Open-source licences" },
]
