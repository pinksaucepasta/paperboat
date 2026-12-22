// Package legalconsent owns the wording a buyer agrees to before any payment, and its version.
// The wording is published at the Refund Policy page; change Version whenever Text changes.
package legalconsent

import (
	"crypto/sha256"
	"encoding/hex"
)

// Version is the date the wording was published (the Refund Policy's "updated" date).
const Version = "2026-12-22"

// Text is what the buyer ticks on Stripe's payment page, and what pb asks to accept with --accept-terms.
// It asks for the service to start at once, so an EU/UK consumer who withdraws within 14 days pays for the
// service up to then (Directive 2011/83/EU art. 8(8), 14(3); UK Consumer Contracts Regulations 2013 reg 36).
const Text = "I agree to the Terms of Service and the Refund Policy. The plan renews automatically until I cancel, " +
	"and payments are not refunded except where the law requires it. Start the service now: if I withdraw " +
	"within the 14 days EU and UK law gives me, I pay for the days used."

// TextSHA256 identifies the exact wording a consent record refers to.
func TextSHA256() string {
	sum := sha256.Sum256([]byte(Text))
	return hex.EncodeToString(sum[:])
}

// InvoiceFooter is printed on every invoice and receipt Stripe sends, so the customer keeps the consent, its
// version and how to cancel on a durable medium (Directive 2011/83/EU art. 8(7)-(8)).
func InvoiceFooter() string {
	return "Accepted at checkout (consent version " + Version + "): " + Text +
		" Cancel any time in the console under Billing; cancelling stops the next renewal."
}
