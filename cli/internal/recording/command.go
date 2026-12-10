package recording

import (
	"crypto/ecdh"
	"crypto/hpke"
	"strconv"
	"strings"
	"unicode/utf8"

	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

const (
	// MaxCommand bounds a recorded command line; wire.MaxCommandSealedBytes its sealed form (encapsulated key, line,
	// tag).
	MaxCommand      = 1024
	encapsulatedKey = 32 // DHKEM(X25519)
)

func commandContext(recordingID string, generation int64) (info, aad []byte) {
	return []byte("paperboat recording command v1"), []byte(recordingID + "\x00" + strconv.FormatInt(generation, 10))
}

// SealCommand seals a recorded command line to the team recording public key of one generation (the data key's
// HPKE suite, single shot): the encapsulated key followed by the ciphertext. The server stores it and never reads it.
func SealCommand(teamPublicKey []byte, recordingID string, generation int64, command string) ([]byte, error) {
	if recordingID == "" || generation < 1 || len(command) > MaxCommand || !utf8.ValidString(command) {
		return nil, ErrInvalid
	}
	public, err := hpke.DHKEM(ecdh.X25519()).NewPublicKey(teamPublicKey)
	if err != nil {
		return nil, ErrInvalid
	}
	info, aad := commandContext(recordingID, generation)
	enc, sender, err := hpke.NewSender(public, hpke.HKDFSHA256(), hpke.AES256GCM(), info)
	if err != nil || len(enc) != encapsulatedKey {
		return nil, ErrInvalid
	}
	ciphertext, err := sender.Seal(aad, []byte(command))
	if err != nil {
		return nil, ErrInvalid
	}
	return append(enc, ciphertext...), nil
}

// OpenCommand opens SealCommand's output with the team recording private key of the same generation.
func OpenCommand(teamPrivateKey []byte, recordingID string, generation int64, sealed []byte) (string, error) {
	if len(sealed) <= encapsulatedKey || len(sealed) > wire.MaxCommandSealedBytes {
		return "", ErrInvalid
	}
	private, err := hpke.DHKEM(ecdh.X25519()).NewPrivateKey(teamPrivateKey)
	if err != nil {
		return "", ErrInvalid
	}
	info, aad := commandContext(recordingID, generation)
	recipient, err := hpke.NewRecipient(sealed[:encapsulatedKey], private, hpke.HKDFSHA256(), hpke.AES256GCM(), info)
	if err != nil {
		return "", ErrInvalid
	}
	command, err := recipient.Open(aad, sealed[encapsulatedKey:])
	if err != nil || len(command) > MaxCommand || !utf8.Valid(command) {
		return "", ErrInvalid
	}
	return string(command), nil
}

// CommandLine joins argv the way a POSIX shell reads it back (words with other characters than these single-quoted),
// cut to MaxCommand bytes on a character boundary.
func CommandLine(argv []string) string {
	words := make([]string, len(argv))
	for i, word := range argv {
		words[i] = word
		if word == "" || strings.Trim(word, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_@%+=:,./-") != "" {
			words[i] = "'" + strings.ReplaceAll(word, "'", `'\''`) + "'"
		}
	}
	line := strings.ToValidUTF8(strings.Join(words, " "), "�")
	if len(line) <= MaxCommand {
		return line
	}
	cut := MaxCommand
	for cut > 0 && !utf8.RuneStart(line[cut]) {
		cut--
	}
	return line[:cut]
}
