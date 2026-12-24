// The logo files the brand page offers for download, drawn from the brand guidelines (02 to 04, 07):
// the mark on its 10 x 6 grid, the lockup (wordmark at the mark's height, gap 4 cells, 2 cells of clear
// space) and the app icon. Run by hand after a brand change: node brand-assets.mjs. Writes public/brand/.
import { readFileSync, mkdirSync, writeFileSync } from "node:fs"
import satori from "satori"
import { Resvg } from "@resvg/resvg-js"

const font = (file) => readFileSync(new URL(`./node_modules/@fontsource/figtree/files/${file}`, import.meta.url))
const fonts = [
  { name: "Figtree", data: font("figtree-latin-500-normal.woff"), weight: 500 },
  { name: "Figtree", data: font("figtree-latin-600-normal.woff"), weight: 600 },
]
const boatPath =
  "M270 0 H330 V60 H390 V120 H450 V180 H150 V120 H210 V60 H270 Z M0 180 H120 V240 H480 V180 H600 V240 H540 V300 H480 V360 H120 V300 H60 V240 H0 Z"
const colors = { ink: "#141414", white: "#ffffff", sky: "#4275f8", cobalt: "#1d52eb", deep: "#0f3dd8", hull: "#eaf0ff" }
const out = new URL("./public/brand/", import.meta.url)
mkdirSync(out, { recursive: true })

const write = (name, svg, pngWidth) => {
  writeFileSync(new URL(`${name}.svg`, out), svg)
  writeFileSync(
    new URL(`${name}.png`, out),
    new Resvg(svg, { fitTo: { mode: "width", value: pngWidth } }).render().asPng(),
  )
}

// The mark alone, with 2 cells (120 units) of clear space on every side.
const gradient = (id) =>
  `<defs><linearGradient id="${id}" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="${colors.sky}"/><stop offset=".55" stop-color="${colors.cobalt}"/><stop offset="1" stop-color="${colors.deep}"/></linearGradient></defs>`
const mark = (fill, defs = "") =>
  `<svg xmlns="http://www.w3.org/2000/svg" viewBox="-120 -120 840 600" width="840" height="600">${defs}<path fill="${fill}" fill-rule="evenodd" d="${boatPath}"/></svg>`
write("paperboat-mark-ink", mark(colors.ink), 840)
write("paperboat-mark-white", mark(colors.white), 840)
write("paperboat-mark-blue", mark("url(#g)", gradient("g")), 840)

// The lockup: mark height H, wordmark font-size H, gap 4 cells (2/3 H), clear space 2 cells (1/3 H).
const H = 120
const lockup = async (markFill, wordColor, weight) => {
  const svg = await satori(
    {
      type: "div",
      props: {
        style: { display: "flex", alignItems: "center", padding: H / 3, gap: (H * 2) / 3 },
        children: [
          {
            type: "svg",
            props: {
              viewBox: "0 0 600 360",
              width: (H * 600) / 360,
              height: H,
              children: { type: "path", props: { d: boatPath, fill: markFill, fillRule: "evenodd" } },
            },
          },
          {
            type: "div",
            props: {
              style: {
                fontFamily: "Figtree",
                fontWeight: weight,
                fontSize: H,
                lineHeight: 1,
                letterSpacing: -0.025 * H,
                color: wordColor,
              },
              children: "paperboat",
            },
          },
        ],
      },
    },
    { height: H + (H * 2) / 3, fonts },
  )
  return svg
}
write("paperboat-lockup-color", await lockup(colors.cobalt, colors.ink, 600), 1200)
write("paperboat-lockup-ink", await lockup(colors.ink, colors.ink, 600), 1200)
write("paperboat-lockup-white", await lockup(colors.white, colors.white, 500), 1200)

// The app icon: 1024 canvas, 824 tile (Apple grid), radius 22.5 %, brand gradient, boat 600 x 360 in white to hull.
const icon = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1024 1024" width="1024" height="1024">${gradient("t").replace("</defs>", "")}<linearGradient id="b" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="${colors.white}"/><stop offset="1" stop-color="${colors.hull}"/></linearGradient></defs><rect x="100" y="100" width="824" height="824" rx="185.4" fill="url(#t)"/><path transform="translate(212 332)" fill="url(#b)" fill-rule="evenodd" d="${boatPath}"/></svg>`
write("paperboat-app-icon", icon, 1024)
console.log("brand assets written to public/brand/")
