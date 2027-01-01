"use client"

import { TextField } from "@/components/fields"

export type S3Values = {
  endpoint: string
  region: string
  bucket: string
  prefix: string
  access_key_id: string
  secret_access_key: string
}

/**
 * An S3-compatible bucket, asked for the same way everywhere. The caller keeps the values and passes what is its own
 * (a switch, what the key must be allowed to do) as children.
 */
export function S3Fields({
  id,
  value,
  onChange,
  keepsSecret,
  lowercaseRegion,
  wholeBucket,
  children,
}: {
  /** The fields' ids are `<id>-<name>`. */
  id: string
  value: S3Values
  onChange: (name: keyof S3Values, value: string) => void
  /** A secret is stored for this address, so an empty field keeps it. */
  keepsSecret: boolean
  /** The server takes the region in lowercase only. */
  lowercaseRegion?: boolean
  /** No folder is asked for. */
  wholeBucket?: boolean
  children?: React.ReactNode
}) {
  const field = (name: keyof S3Values, label: string, props: Partial<React.ComponentProps<typeof TextField>> = {}) => (
    <TextField
      id={`${id}-${name}`}
      label={label}
      value={value[name]}
      onChange={(next) => onChange(name, next)}
      autoComplete="off"
      spellCheck={false}
      {...props}
    />
  )
  return (
    <>
      {field("endpoint", "Endpoint", {
        type: "url",
        required: true,
        placeholder: "https://s3.eu-central-1.amazonaws.com",
      })}
      <div className="grid grid-cols-2 gap-3">
        {field("region", "Region", { required: true, lowercase: lowercaseRegion })}
        {field("bucket", "Bucket", { required: true, lowercase: true })}
      </div>
      {!wholeBucket && field("prefix", "Folder", { optional: true })}
      {field("access_key_id", "Access key ID", { required: true })}
      {field("secret_access_key", "Secret access key", {
        type: "password",
        required: !keepsSecret,
        placeholder: keepsSecret ? "Unchanged" : undefined,
      })}
      {children}
    </>
  )
}
