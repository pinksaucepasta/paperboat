// Package vaultprotocoltest builds the largest ENV requests, for the tests of everything that carries them.
package vaultprotocoltest

import (
	"strings"

	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

// LargestTeamRotate is a new key for a team of that many members with every field at its protocol maximum.
func LargestTeamRotate(members int) vaultprotocol.VaultTeamRotate {
	encoded := func(letter string, bytes int) string { return strings.Repeat(letter, (bytes*8+5)/6) }
	grant, id := encoded("A", vaultprotocol.MaximumKeyDeliveryBytes), strings.Repeat("a", 128)
	record := encoded("B", 20+1024+64+16) // the smallest variable, with 1,024 bytes of claims
	request := vaultprotocol.VaultTeamRotate{
		OperationID:      strings.Repeat("o", 128),
		RemoveAccountIDs: make([]string, members),
		GrantEnvelopes:   make([]string, members),
		ScopeEnvelope:    encoded("C", vaultprotocol.MaximumScopeEnvelopeBytes),
		VaultEnvelope:    encoded("D", vaultprotocol.MaximumPasswordVaultBytes),
	}
	for i := range members {
		request.GrantEnvelopes[i], request.RemoveAccountIDs[i] = grant, id
	}
	request.Records.ExpectedSequence = 1 << 52
	for range vaultprotocol.MaximumScopeRecords {
		request.Records.Envelopes = append(request.Records.Envelopes, record)
		request.Records.DocumentIDs = append(request.Records.DocumentIDs, "sha256:"+strings.Repeat("0", 64))
	}
	return request
}
