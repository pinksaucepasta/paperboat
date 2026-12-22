// next.config.ts puts this in place of the diff library's lists of every grammar and theme: the console registers the
// one grammar and theme it draws with (components/access/policy-diff.tsx), and the build would otherwise ship them all.
export const bundledLanguages = {}
export const themes = { getTheme: () => undefined }
export default {}
