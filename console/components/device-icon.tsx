import {
  CloudIcon,
  CpuIcon,
  CubeIcon,
  DesktopIcon,
  DeviceMobileIcon,
  HardDriveIcon,
  HardDrivesIcon,
  LaptopIcon,
  MonitorIcon,
} from "@phosphor-icons/react/dist/ssr"
import type { ComponentProps, ComponentType } from "react"
import { cn } from "cn"
import { OsLogoIcon, type OsLogo } from "@/components/os-logos"
import type { DeviceType } from "@/lib/device-type"

type Glyph = ComponentType<ComponentProps<"svg">>

function logo(id: OsLogo): Glyph {
  function Logo(props: ComponentProps<"svg">) {
    return <OsLogoIcon logo={id} {...props} />
  }
  return Logo
}

/** The one map from a device type id to its icon (a test keeps it equal to the server's list). */
export const DEVICE_ICONS: Record<DeviceType, Glyph> = {
  laptop: LaptopIcon,
  desktop: DesktopIcon,
  server: HardDrivesIcon,
  cloud: CloudIcon,
  "mac-mini": HardDriveIcon,
  "mac-studio": CubeIcon,
  "raspberry-pi": CpuIcon,
  phone: DeviceMobileIcon,
  linux: logo("linux"),
  macos: logo("macos"),
  windows: logo("windows"),
  android: logo("android"),
}

/** A machine's device icon; a neutral monitor when its type is unknown or empty. */
export function DeviceIcon({ type, className }: { type: string | null | undefined; className?: string }) {
  const Icon = type && Object.hasOwn(DEVICE_ICONS, type) ? DEVICE_ICONS[type as DeviceType] : MonitorIcon
  return <Icon data-device-type={type || ""} className={cn("size-4 shrink-0 text-muted-foreground", className)} />
}

/** The device an app (a signed-in phone) is shown as: its Android logo, or the phone glyph for any other platform. */
export const appIconType = (app: { platform: string }) => (app.platform === "android" ? "android" : "phone")
