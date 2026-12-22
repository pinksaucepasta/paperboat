// Turbopack loader (next.config.ts) for the icon files of @phosphor-icons/react: each ships six weights and the console
// draws regular, bold and fill (lib/icon-weights.test.ts), so the other three stay out of the browser bundle.
const unused = /\n {2}\[\n {4}"(?:thin|light|duotone)",\n[\s\S]*?\n {2}\],?/g

module.exports = (source) => source.replace(unused, "")
