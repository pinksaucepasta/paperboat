"use client"

import { useFeatures } from "@/lib/features"

/** Only a server with a mail server sends one; while that is not known nothing is claimed. */
export const ConfirmationMail = () =>
  useFeatures()?.includes("mail") ? <> A confirmation is on its way to your email.</> : null
