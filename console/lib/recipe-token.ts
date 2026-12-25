"use client"

import { vaultCrypto } from "@/lib/envvault/crypto"

/*
 * A recipe token, `pbr_<id>_<secret>`, made by shared/recipe/token.go itself in the browser's vault engine
 * (cli/cmd/environmentvault-wasm, action `recipe-token`; the ENV vault may stay locked). The server gets only `auth`, so
 * it can admit a machine but never holds the secret, and `publicKey`, to which vault keys are wrapped.
 */

export type NewToken = { id: string; token: string; auth: string; publicKey: string }

/** The public id of a listed recipe's token (`pbr_<id>_…`). */
export const tokenId = (masked: string) => /^pbr_([a-z2-7]{10})_…$/.exec(masked)?.[1]

/** A token with a fresh secret; `id` keeps a recipe's token id (rotate), none makes a new one. */
export async function newToken(id?: string): Promise<NewToken> {
  const { public_key: publicKey, ...token } = await vaultCrypto<Omit<NewToken, "publicKey"> & { public_key: string }>({
    action: "recipe-token",
    token_id: id,
  })
  return { ...token, publicKey }
}
