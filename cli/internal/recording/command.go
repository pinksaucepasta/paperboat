package recording

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

const (
	// MaxCommand bounds a recorded command line; wire.MaxCommandSealedBytes its sealed form (encapsulated key, line,
	// tag). MaxName bounds a name the same way (a terminal's is at most 64 characters).
	MaxCommand = 1024
	MaxName    = 256
)

// What a sealed value is; one can never be opened as another.
const (
	commandInfo = "paperboat recording command v2"
	nameInfo    = "paperboat recording name v2"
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
	public, err := hybridkem.PublicKey(teamPrivateKey)
	if err != nil {
		return nil, ErrInvalid
	}
	return public, nil
}

func sealValue(kind string, teamPublicKey []byte, recordingID string, generation int64, value []byte) ([]byte, error) {
	if recordingID == "" || generation < 1 {
		return nil, ErrInvalid
	}
	info, aad := sealedContext(kind, recordingID, generation)
	sealed, err := hybridkem.Seal(teamPublicKey, info, aad, value)
	if err != nil {
		return nil, ErrInvalid
	}
	return sealed, nil
}

func openValue(kind string, teamPrivateKey []byte, recordingID string, generation int64, sealed []byte) ([]byte, error) {
	if len(sealed) > wire.MaxCommandSealedBytes {
		return nil, ErrInvalid
	}
	info, aad := sealedContext(kind, recordingID, generation)
	value, err := hybridkem.Open(teamPrivateKey, info, aad, sealed)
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
