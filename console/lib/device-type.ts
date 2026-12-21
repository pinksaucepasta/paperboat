/** A machine's device type ids, in the order the picker shows them. The list is shared/devicetype/devicetype.go's. */
export const DEVICE_KINDS = [
  { id: "laptop", label: "Laptop" },
  { id: "desktop", label: "Desktop" },
  { id: "server", label: "Server" },
  { id: "cloud", label: "Cloud VM" },
  { id: "mac-mini", label: "Mac mini" },
  { id: "mac-studio", label: "Mac Studio" },
  { id: "raspberry-pi", label: "Raspberry Pi" },
  { id: "phone", label: "Phone" },
] as const

export const DEVICE_LOGOS = [
  { id: "linux", label: "Linux" },
  { id: "macos", label: "macOS" },
  { id: "windows", label: "Windows" },
  { id: "android", label: "Android" },
] as const

export type DeviceType = (typeof DEVICE_KINDS)[number]["id"] | (typeof DEVICE_LOGOS)[number]["id"]

const labels = new Map<string, string>([...DEVICE_KINDS, ...DEVICE_LOGOS].map((type) => [type.id, type.label]))

/** The words for a type id; "" for no type or one this console does not know. */
export const deviceLabel = (id: string | null | undefined) => labels.get(id ?? "") ?? ""

/** The picker's first choice: the daemon's own pick, named when it has one. */
export const automaticLabel = (detected: string | null | undefined) => {
  const label = deviceLabel(detected)
  return label ? `Automatic (${label})` : "Automatic"
}
