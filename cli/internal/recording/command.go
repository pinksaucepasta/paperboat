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
	// tag). MaxName bounds a name the same way (a terminal's is at most 64 characters).
	MaxCommand      = 1024
	MaxName         = 256
	encapsulatedKey = 32 // DHKEM(X25519)
)

// What a sealed value is; one can never be opened as another.
const (
	commandInfo = "paperboat recording command v1"
	nameInfo    = "paperboat recording name v1"
)

func sealedContext(kind, recordingID string, generation int64) (info, aad []byte) {
	return []byte(kind), []byte(recordingID + "\x00" + strconv.FormatInt(generation, 10))
}

// SealCommand seals what ran in a recording (a command line, a terminal's title) to the team recording public key of
// one generation. The server stores it and never reads it.
func SealCommand(teamPublicKey []byte, recordingID string, generation int64, command string) ([]byte, error) {
	if len(command) > MaxCommand || !utf8.ValidString(command) {
		return nil, ErrInvalid
	}
	return sealValue(commandInfo, teamPublicKey, recordingID, generation, []byte(command))
}

// OpenCommand opens SealCommand's output with the team recording private key of the same generation.
func OpenCommand(teamPrivateKey []byte, recordingID string, generation int64, sealed []byte) (string, error) {
	command, err := openValue(commandInfo, teamPrivateKey, recordingID, generation, sealed)
	if err != nil || len(command) > MaxCommand || !utf8.Valid(command) {
		return "", ErrInvalid
	}
	return string(command), nil
}

// ValidName reports whether name can name a recording: one line of printable text, as a terminal's name.
func ValidName(name string) bool {
	return name != "" && len(name) <= MaxName && utf8.ValidString(name) && name == strings.TrimSpace(name) && !strings.ContainsFunc(name, wire.Unprintable)
}

// SealName seals what a recording is called, as SealCommand.
func SealName(teamPublicKey []byte, recordingID string, generation int64, name string) ([]byte, error) {
	if !ValidName(name) {
		return nil, ErrInvalid
	}
	return sealValue(nameInfo, teamPublicKey, recordingID, generation, []byte(name))
}

// OpenName opens SealName's output.
func OpenName(teamPrivateKey []byte, recordingID string, generation int64, sealed []byte) (string, error) {
	name, err := openValue(nameInfo, teamPrivateKey, recordingID, generation, sealed)
	if err != nil || !ValidName(string(name)) {
		return "", ErrInvalid
	}
	return string(name), nil
}

// PublicKey is the public half of a team recording private key: a holder seals a new name to it.
func PublicKey(teamPrivateKey []byte) ([]byte, error) {
	private, err := ecdh.X25519().NewPrivateKey(teamPrivateKey)
	if err != nil {
		return nil, ErrInvalid
	}
	return private.PublicKey().Bytes(), nil
}

// sealValue is HPKE single shot with the data key's suite: the encapsulated key followed by the ciphertext.
func sealValue(kind string, teamPublicKey []byte, recordingID string, generation int64, value []byte) ([]byte, error) {
	if recordingID == "" || generation < 1 {
		return nil, ErrInvalid
	}
	public, err := hpke.DHKEM(ecdh.X25519()).NewPublicKey(teamPublicKey)
	if err != nil {
		return nil, ErrInvalid
	}
	info, aad := sealedContext(kind, recordingID, generation)
	enc, sender, err := hpke.NewSender(public, hpke.HKDFSHA256(), hpke.AES256GCM(), info)
	if err != nil || len(enc) != encapsulatedKey {
		return nil, ErrInvalid
	}
	ciphertext, err := sender.Seal(aad, value)
	if err != nil {
		return nil, ErrInvalid
	}
	return append(enc, ciphertext...), nil
}

func openValue(kind string, teamPrivateKey []byte, recordingID string, generation int64, sealed []byte) ([]byte, error) {
	if len(sealed) <= encapsulatedKey || len(sealed) > wire.MaxCommandSealedBytes {
		return nil, ErrInvalid
	}
	private, err := hpke.DHKEM(ecdh.X25519()).NewPrivateKey(teamPrivateKey)
	if err != nil {
		return nil, ErrInvalid
	}
	info, aad := sealedContext(kind, recordingID, generation)
	recipient, err := hpke.NewRecipient(sealed[:encapsulatedKey], private, hpke.HKDFSHA256(), hpke.AES256GCM(), info)
	if err != nil {
		return nil, ErrInvalid
	}
	value, err := recipient.Open(aad, sealed[encapsulatedKey:])
	if err != nil {
		return nil, ErrInvalid
	}
	return value, nil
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
