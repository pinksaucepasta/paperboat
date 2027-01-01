"use client"

import { useState } from "react"
import { CodeField } from "@/components/code-field"
import { TextField } from "@/components/fields"

/** What adding a way to sign in asks for first: the password and a code, where the person has them. */
export type SignInProof = { password: boolean; code: boolean }
export type ProofValue = { password?: string; code?: string }

/** The fields of that proof; `value` is what goes to the server. */
export function useProof(asks: SignInProof) {
  const [password, setPassword] = useState("")
  const [code, setCode] = useState("")
  return {
    ready: (!asks.password || password !== "") && (!asks.code || code !== ""),
    value: { ...(asks.password && { password }), ...(asks.code && { code }) } satisfies ProofValue,
    fields: (error: Error | null) => (
      <>
        {asks.password && (
          <TextField
            label="Password"
            type="password"
            autoComplete="current-password"
            required
            autoFocus
            value={password}
            onChange={setPassword}
          />
        )}
        {asks.code && <CodeField autoFocus={!asks.password} value={code} onChange={setCode} error={error} />}
      </>
    ),
  }
}
