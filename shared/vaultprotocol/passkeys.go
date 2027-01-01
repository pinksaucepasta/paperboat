package vaultprotocol

// PasskeyContext names one passkey of one account's vault in everything derived from it, wrapped for it or signed about it.
// marshal is the caller's canonical CBOR encoder.
func PasskeyContext(marshal func(any) ([]byte, error), issuer, account, id string, salt []byte) ([]byte, error) {
	return marshal([]any{"paperboat.environment.vault-passkey", uint64(FormatVersion), issuer, account, id, salt})
}

// PasskeySignatureMessage is what the vault's writer signs of a passkey's public key. The server checks it when a passkey is
// added, and the client before it wraps a new password for the passkey.
func PasskeySignatureMessage(marshal func(any) ([]byte, error), issuer, account, id string, salt, publicKey []byte) ([]byte, error) {
	context, err := PasskeyContext(marshal, issuer, account, id, salt)
	if err != nil {
		return nil, err
	}
	return marshal([]any{"paperboat.environment.vault-passkey-signature", uint64(FormatVersion), context, publicKey})
}
