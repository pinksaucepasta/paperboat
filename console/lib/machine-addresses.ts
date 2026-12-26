/*
 * A machine, service or host has up to three addresses, shown under the same three names everywhere: Address (its name),
 * Computer IP (127.100.x.y) and App IP (100.127.x.y).
 */

export const addressTips = {
  computer: "Works on computers running pb",
  phone: "Works in the Paperboat app with the VPN on",
}

/** The hover text of an IP shown without its label. */
export const computerTitle = `Computer IP. ${addressTips.computer}`
export const phoneTitle = `App IP. ${addressTips.phone}`

/**
 * Where the app with the VPN on reaches a 127.100.x.y address, a ":port" kept; nothing for any other address
 * (deviceAddress and serviceAddress in cli/mobile).
 */
export function phoneAddress(computer: string | undefined): string | undefined {
  const match = /^127\.100\.(\d{1,3})\.(\d{1,3})(:\d+)?$/.exec(computer ?? "")
  if (!match) return
  const [third, fourth] = [Number(match[1]), Number(match[2])]
  if (third < 1 || third > 255 || fourth < 1 || fourth > 254) return
  return `100.127.${third}.${fourth}${match[3] ?? ""}`
}
