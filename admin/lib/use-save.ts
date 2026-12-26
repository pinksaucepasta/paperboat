"use client"

import { useMutation, useQueryClient } from "@tanstack/react-query"
import { errorToastOf } from "@/components/error-reference"
import { operatorAction } from "@/lib/api"
import { idempotencyKey } from "@/lib/request"

/** Saves a setting that is changed in its own row. `shown` is the new value until the server's answer is read again. */
export function useSave<T extends object>(path: string, target: string, queryKey: string[]) {
  const client = useQueryClient()
  const save = useMutation({
    // One after the other: each sends every setting of its place.
    scope: { id: path },
    mutationFn: (body: T) => operatorAction("PUT", path, { target, key: idempotencyKey() }, body),
    onError: errorToastOf,
    onSettled: () => client.invalidateQueries({ queryKey }),
  })
  return { save: save.mutate, shown: save.isPending ? save.variables : undefined }
}
