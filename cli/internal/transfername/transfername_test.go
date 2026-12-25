package transfername

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWindowsReceiverRefusesWhatWindowsCannotStore(t *testing.T) {
	for _, name := range []string{"a:b.txt", `q"u*?.txt`, "trail.", "sp ", "CON.txt", "con", "Aux.log", "NUL", "com1.txt", "LPT9", "a|b", "a<b", `a\b`, "a\x01b"} {
		if Refusal("windows", name) == "" {
			t.Errorf("windows accepted %q", name)
		}
	}
	for _, name := range []string{"A.txt", "a.txt", "-lead.txt", "café.txt", "sp ace.txt", "console.txt", "COM10.txt", "com.txt", strings.Repeat("x", 250) + ".txt"} {
		if reason := Refusal("windows", name); reason != "" {
			t.Errorf("windows refused %q: %s", name, reason)
		}
	}
}

func TestUnixReceiversOnlyRefuseWhatNoFileSystemStores(t *testing.T) {
	for _, platform := range []string{"linux", "darwin"} {
		for _, name := range []string{"a:b.txt", "trail.", "CON.txt", `q"u*?.txt`, "-lead", "café", "sp ace"} {
			if reason := Refusal(platform, name); reason != "" {
				t.Errorf("%s refused %q: %s", platform, name, reason)
			}
		}
		for _, name := range []string{"", ".", "..", "a/b", "a\x00b", strings.Repeat("x", 256), "bad\xffutf8", "sp ", " lead", "a\\b", "a\nb"} {
			if Refusal(platform, name) == "" {
				t.Errorf("%s accepted %q", platform, name)
			}
		}
	}
}

func TestPortableNameStaysWithinTheFileSystemLimit(t *testing.T) {
	got := Portable("CON." + strings.Repeat("x", MaxBytes-4))
	if len(got) > MaxBytes || Refusal("windows", got) != "" || Portable("") != "" {
		t.Fatalf("Portable = %d bytes", len(got))
	}
}

func TestPortableNameIsSavedUnchangedOnEveryOS(t *testing.T) {
	for name, want := range map[string]string{
		"a:b.txt": "a_b.txt", `q"u*?.txt`: "q_u__.txt", "trail.": "trail_", "sp ": "sp_", "CON.txt": "_CON.txt", "com1": "_com1",
		"plain.txt": "plain.txt", "café-nfd.txt": "café-nfd.txt", "-lead.txt": "-lead.txt", "A.txt": "A.txt",
	} {
		got := Portable(name)
		if got != want {
			t.Fatalf("Portable(%q) = %q, want %q", name, got, want)
		}
		if reason := Refusal("windows", got); reason != "" {
			t.Fatalf("Portable(%q) = %q is still refused by Windows: %s", name, got, reason)
		}
	}
}

// A name that hides its real extension behind a right-to-left override, or any other invisible format character, is
// saved with the character visible as "_"; a cut keeps the extension.
func TestPortableNeutralisesFormatCharactersAndKeepsTheExtension(t *testing.T) {
	if got := Portable("invoice\u202Efdp.exe"); got != "invoice_fdp.exe" {
		t.Errorf("RLO name = %q", got)
	}
	if got := Portable("a\u200Bb\uFEFF.txt"); got != "a_b_.txt" {
		t.Errorf("zero-width name = %q", got)
	}
	long := Portable(strings.Repeat("é", 200) + ".pdf")
	if len(long) > MaxBytes || !utf8.ValidString(long) || !strings.HasSuffix(long, ".pdf") {
		t.Errorf("a 404 byte name became %d bytes %q", len(long), long[len(long)-8:])
	}
	if got := Portable(strings.Repeat("x", 254) + " y"); len(got) > MaxBytes || Refusal("windows", got) != "" {
		t.Errorf("a cut name = %q is refused by Windows", got)
	}
}

func TestNumberedNameStaysWithinTheFileSystemLimit(t *testing.T) {
	long := strings.Repeat("x", 250) + ".txt"
	multibyte := strings.Repeat("é", 125) + ".txt" // 254 bytes, every character two bytes
	for _, name := range []string{"data.bin", long, multibyte, strings.Repeat("y", 255)} {
		for _, index := range []int{2, 10, 10000} {
			got := Numbered(name, index)
			if len(got) > MaxBytes || !utf8.ValidString(got) || !strings.HasSuffix(got, fmt.Sprintf(" (%d)%s", index, filepath.Ext(name))) {
				t.Errorf("Numbered(%.20q, %d) = %.30q (%d bytes)", name, index, got, len(got))
			}
		}
	}
	if Numbered("data.bin", 1) != "data.bin" || Numbered("data.bin", 2) != "data (2).bin" || Numbered(".env", 2) != ".env (2)" || Numbered(".env.local", 2) != ".env (2).local" {
		t.Error("a short name changed")
	}
}

func TestReceivableRenamesWhatTheReceiverCannotStoreAndKeepsTheRest(t *testing.T) {
	for _, tc := range []struct{ platform, in, want string }{
		{"windows", "CON.txt", "_CON.txt"},
		{"windows", "a:b?.txt", "a_b_.txt"},
		{"windows", "trail.", "trail_"},
		{"windows", "ok.txt", "ok.txt"},
		{"linux", "CON.txt", "CON.txt"},
		{"linux", " lead", "_lead"},
		{"darwin", "tail ", "tail_"},
		{"linux", "back\\slash", "back_slash"},
		{"linux", "bad\xffname", "bad_name"},
		// No rename makes these safe: they stay, so Refusal still names them.
		{"linux", "..", ".."},
		{"linux", "a/b", "a/b"},
		{"linux", "nul\x00", "nul\x00"},
	} {
		got := Receivable(tc.platform, tc.in)
		if got != tc.want {
			t.Errorf("Receivable(%s, %q) = %q, want %q", tc.platform, tc.in, got, tc.want)
		}
		if got != tc.in && Refusal(tc.platform, got) != "" {
			t.Errorf("Receivable(%s, %q) = %q is still refused", tc.platform, tc.in, got)
		}
	}
}
