// Share images (1200 x 630), drawn on every build: one per page in the sitemap, into dist/og/<name>.png, from the
// built page's h1 and label. Satori lays the image out, resvg turns it into a PNG. Base.astro links each page's.
import { readFileSync, mkdirSync, writeFileSync } from "node:fs"
import satori from "satori"
import { Resvg } from "@resvg/resvg-js"

const font = (pkg, file) => readFileSync(new URL(`./node_modules/@fontsource/${pkg}/files/${file}`, import.meta.url))
const fonts = [
  { name: "Figtree", data: font("figtree", "figtree-latin-500-normal.woff"), weight: 500 },
  { name: "Figtree", data: font("figtree", "figtree-latin-600-normal.woff"), weight: 600 },
  { name: "Geist", data: font("geist", "geist-latin-400-normal.woff"), weight: 400 },
]
const boatPath =
  "M270 0 H330 V60 H390 V120 H450 V180 H150 V120 H210 V60 H270 Z M0 180 H120 V240 H480 V180 H600 V240 H540 V300 H480 V360 H120 V300 H60 V240 H0 Z"
const sections = {
  features: "Features",
  "use-cases": "Use cases",
  compare: "Compare",
  pricing: "Pricing",
  security: "Security",
  docs: "Docs",
  blog: "Blog",
}
const unescape = (html) =>
  html
    .replace(/<[^>]+>/g, "")
    .replace(/&amp;/g, "&")
    .replace(/&lt;/g, "<")
    .replace(/&gt;/g, ">")
    .replace(/&#39;|&apos;/g, "'")
    .replace(/&quot;/g, '"')

const h = (type, style, ...children) => ({
  type,
  props: { style, children: children.length > 1 ? children : children[0] },
})
const boat = (height, fill) => ({
  type: "svg",
  props: {
    viewBox: "0 0 600 360",
    width: (height * 600) / 360,
    height,
    children: { type: "path", props: { d: boatPath, fill, fillRule: "evenodd" } },
  },
})
const lockup = h(
  "div",
  {
    display: "flex",
    alignItems: "center",
    gap: 16,
    fontFamily: "Figtree",
    fontWeight: 600,
    fontSize: 28,
    letterSpacing: -0.7,
  },
  boat(28, "#1d52eb"),
  "paperboat",
)

// The home image is the brand: the logo's gradient, the mark and wordmark in white, the headline under them.
// Centred and sized so a square crop (chat apps) keeps all of it.
const home = (headline) =>
  h(
    "div",
    {
      width: "100%",
      height: "100%",
      display: "flex",
      flexDirection: "column",
      alignItems: "center",
      justifyContent: "center",
      gap: 28,
      backgroundImage: "linear-gradient(to bottom, #4275f8 0%, #1d52eb 55%, #0f3dd8 100%)",
      color: "#fff",
      fontFamily: "Geist",
    },
    h(
      "div",
      {
        display: "flex",
        alignItems: "center",
        gap: 28,
        fontFamily: "Figtree",
        fontWeight: 500,
        fontSize: 84,
        lineHeight: 1,
      },
      boat(66, "#fff"),
      "paperboat",
    ),
    h("div", { fontSize: 24, color: "rgba(255,255,255,0.82)" }, headline),
  )

const inner = (label, headline, site) =>
  h(
    "div",
    {
      width: "100%",
      height: "100%",
      boxSizing: "border-box",
      display: "flex",
      flexDirection: "column",
      padding: "64px 80px",
      background: "#fafaf9",
      color: "#141414",
      fontFamily: "Geist",
    },
    lockup,
    h(
      "div",
      { display: "flex", flexDirection: "column", justifyContent: "flex-end", flexGrow: 1 },
      ...(label ? [h("div", { marginBottom: 18, fontSize: 26, color: "#6b6b6b" }, label)] : []),
      h(
        "div",
        {
          maxWidth: 1000,
          fontFamily: "Figtree",
          fontWeight: 600,
          fontSize: headline.length > 40 ? 64 : 76,
          lineHeight: 1.04,
          letterSpacing: headline.length > 40 ? -2.2 : -2.6,
        },
        headline,
      ),
    ),
    h(
      "div",
      {
        display: "flex",
        flexShrink: 0,
        justifyContent: "space-between",
        alignItems: "center",
        marginTop: 56,
        paddingTop: 28,
        borderTop: "1px solid #e8e8e6",
        fontSize: 24,
        color: "#6b6b6b",
      },
      h("div", {}, "Use every machine like it's right in front of you"),
      h("div", {}, site),
    ),
  )

/** llms.txt (llmstxt.org): every page's title and description, by section, for AI assistants and their search. */
function llms(pages, origin) {
  const home = pages.find((page) => page.path === "/")
  const groups = new Map()
  for (const page of pages) {
    if (page.path === "/") continue
    const section = sections[page.path.split("/")[1]] ?? "More"
    groups.set(section, [...(groups.get(section) ?? []), page])
  }
  const lines = ["# Paperboat", "", `> ${home?.description ?? ""}`, ""]
  for (const [section, list] of groups) {
    lines.push(`## ${section}`, "")
    for (const page of list)
      lines.push(`- [${page.title.replace(/ \| Paperboat.*$/, "")}](${origin}${page.path}): ${page.description}`)
    lines.push("")
  }
  return lines.join("\n")
}

/** The Astro integration: draws every page's share image after the build, and writes llms.txt. */
export default function og() {
  return {
    name: "paperboat-og",
    hooks: {
      "astro:build:done": async ({ dir, logger }) => {
        const dist = dir.pathname
        const sitemap = readFileSync(`${dist}sitemap.xml`, "utf8")
        const site = sitemap.match(/<loc>https?:\/\/([^/]+)/)[1]
        const paths = [...sitemap.matchAll(/<loc>https?:\/\/[^/]+([^<]*)<\/loc>/g)].map((match) => match[1])
        mkdirSync(`${dist}og`, { recursive: true })
        const index = []
        for (const path of paths) {
          const html = readFileSync(`${dist}${path}index.html`, "utf8")
          const headline = unescape(html.match(/<h1[^>]*>([\s\S]*?)<\/h1>/)[1])
            .replace(/\s+/g, " ")
            .trim()
          // The page's own label above its title (a feature's name, "Paperboat vs Tailscale"), else its section.
          const eyebrow = html.match(/class="eyebrow"[^>]*>([^<]*)</)?.[1]
          const label = eyebrow
            ? unescape(eyebrow).trim()
            : path.split("/").length > 3
              ? (sections[path.split("/")[1]] ?? "")
              : ""
          const svg = await satori(path === "/" ? home(headline) : inner(label, headline, site), {
            width: 1200,
            height: 630,
            fonts,
          })
          const name = path.replace(/^\/|\/$/g, "").replace(/\//g, "-") || "home"
          writeFileSync(`${dist}og/${name}.png`, new Resvg(svg).render().asPng())
          const title = unescape(html.match(/<title>([^<]*)<\/title>/)[1])
          const description = unescape(html.match(/<meta name="description" content="([^"]*)"/)?.[1] ?? "")
          index.push({ path, title, description })
        }
        writeFileSync(`${dist}llms.txt`, llms(index, sitemap.match(/<loc>(https?:\/\/[^/]+)/)[1]))
        logger.info(`${paths.length} share images`)
      },
    },
  }
}
