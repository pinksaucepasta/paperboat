package redact

// An error's text is the one thing that names a failure's cause, and it is also where programs format paths,
// identities, credentials and the names customers gave their things. ErrorText keeps what is needed to debug the
// failure. IP addresses stay, as they do in Tailscale's logs, and so do the opaque IDs the programs give their own
// records (ownID), the programs' error codes and the names of Go packages and functions. No list of patterns finds a name or every token, so
// other text works the other way round: a word leaves the machine only when it is part of the programs' own error
// wording (errorwords.txt, written by tools/error-words.py from the error strings in this repository and the fixed
// wording of the Go libraries). Local diagnostics keep addresses and own IDs; ExportErrorText (export.go) replaces
// them for text sent to an error tracker. Email addresses, the user name in a home directory path, credentials, URLs (all but
// the scheme and an IP host), host names, identifiers, long numbers, quoted values (how programs print values, %q) and
// every other word are replaced, by a placeholder naming what it was where its shape says so.
//
// The one thing this cannot hide is a value that is itself a word of that wording: a tunnel called "backup" reads
// like the word. A longer name made of such words ("billing-api") is not in the list and is replaced.

import (
	_ "embed"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/pinksaucepasta/paperboat/shared/lazyre"
)

// MaxErrorText bounds the text ErrorText returns.
const MaxErrorText = 200

// maxErrorTextInput and maxErrorWord bound the work ErrorText does on one error; no listed word, address or
// placeholder is longer than maxErrorWord.
const (
	maxErrorTextInput = 4096
	maxErrorWord      = 256
)

//go:embed errorwords.txt
var errorWordList string

// goPackageList is the import paths of the programs' own packages and of the standard library packages whose names
// show up in errors, written by tools/error-words.py.
//
//go:embed gopackages.txt
var goPackageList string

// packageNames: paths holds the import paths; names their last elements, as in "context.Canceled"; own the last elements
// of the programs' own packages.
type packageNames struct{ paths, names, own map[string]bool }

// goPackages and errorWords are read at the first error text: most runs of pb report none.
var goPackages = sync.OnceValue(func() packageNames {
	paths, names, own := make(map[string]bool, 512), make(map[string]bool, 512), make(map[string]bool, 512)
	for _, path := range strings.Fields(goPackageList) {
		name := path[strings.LastIndexByte(path, '/')+1:]
		paths[path], names[name] = true, true
		if strings.HasPrefix(path, "github.com/pinksaucepasta/paperboat/") {
			own[name] = true
		}
	}
	return packageNames{paths, names, own}
})

// hostSuffixes are endings host names are written with: those of local networks and common top-level domains. Every
// two-letter ending is one too (countries). A word that ends in one is never read as "package.function".
var hostSuffixes = wordSet("arpa box corp example fritz home internal intranet invalid lan local localdomain localhost" +
	" mshome onion private test wlan app biz blog cloud club com dev edu fun gov host icu info int live mil name net" +
	" online org pro shop site space store tech top vip website work xyz")

// shortSymbol is "package.function", with the numbers of its closures, at the start of a word.
var shortSymbol = lazyre.New(`^([a-z][a-z0-9]*)\.([A-Za-z_][A-Za-z0-9_]*)(?:\.(?:func)?[0-9]+)*`)

func hostSuffix(word string) bool {
	word = strings.ToLower(word)
	return len(word) == 2 || hostSuffixes[word]
}

// ownSymbol reports a function of one of the programs' own packages by its short name, as in "datacarrier.open".
func ownSymbol(word string) bool {
	parts := shortSymbol.FindStringSubmatch(word)
	return parts != nil && len(parts[0]) == len(word) && goPackages().own[parts[1]] && !hostSuffix(parts[2])
}

// symbolField reads a field that is "package.function" where only Go writes one, whatever the package: before the
// arguments of a stack frame ("pkg.work(0xc000)"), after a trace's "created by", or as an error's prefix
// ("pkg.work: ...", first in the text or after another prefix). It gives what to keep of the field.
func symbolField(field string, before []string) (string, bool) {
	name := strings.TrimLeft(field, openingPunct)
	lead := field[:len(field)-len(name)]
	parts := shortSymbol.FindStringSubmatch(name)
	if parts == nil || len(name) > maxErrorWord || hostSuffix(parts[2]) {
		return "", false
	}
	symbol, rest := parts[0], name[len(parts[0]):]
	created := len(before) > 1 && before[len(before)-2] == "created" && before[len(before)-1] == "by"
	switch {
	// "(<" is a first argument already replaced.
	case strings.HasPrefix(rest, "()") || strings.HasPrefix(rest, "(...") || strings.HasPrefix(rest, "(0x") || strings.HasPrefix(rest, "(<"):
		// The arguments are redacted like any other words.
		tail := rest[1:]
		if strings.Trim(tail, closingPunct) != "" {
			tail = redactField(tail)
		}
		return asciiPunct(lead) + symbol + "(" + tail, true
	case created && strings.Trim(rest, closingPunct) == "":
	case rest == ":" && (len(before) == 0 || strings.HasSuffix(before[len(before)-1], ":")):
	default:
		return "", false
	}
	return asciiPunct(lead) + symbol + asciiPunct(rest), true
}

const uuidPattern = `[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`

var (
	// ownID is an identifier a program makes for one of its own records: a listed kind and a random UUID. Such an ID
	// finds the record and opens nothing. Kinds whose value is or may act as a credential (token, session, grant,
	// nonce, invitation and the like) and user IDs are not listed.
	ownIDPattern = `(?:(?:attachment|carrier|correlation|domain|endpoint|event|installation|lease|machine|node|operation|tunnel|request|route|stream|support|terminal|transaction|transfer|tunnel)_` +
		uuidPattern + `|operation_[0-9a-f]{32}|rte_tunnel_` + uuidPattern + `_default)`
	ownID        = lazyre.New(`^` + ownIDPattern + `$`)
	goIdentifier = lazyre.New(`^(?:[A-Za-z_][A-Za-z0-9_]*|\(\*?[A-Za-z_][A-Za-z0-9_]*\))$`)
	goClosure    = lazyre.New(`^(?:func)?[0-9]+$`)
)

// goName reports a Go import path of a listed package, alone or before a symbol, or a symbol after a listed package's
// name. A host name can look like the short form ("server.example.com"), so there every part must be something host
// names are not written as: a name with a capital, a method after its "(*Type)", or a closure's number.
func goName(word string) bool {
	if !isASCII(word) {
		return false
	}
	if strings.Contains(word, "/") && goPackages().paths[word] {
		return true
	}
	slash := strings.LastIndexByte(word, '/')
	dot := strings.IndexByte(word[slash+1:], '.')
	if dot < 0 {
		return false
	}
	pkg, symbol := word[:slash+1+dot], word[slash+2+dot:]
	full := slash >= 0
	if full && !goPackages().paths[pkg] || !full && !goPackages().names[pkg] {
		return false
	}
	if pkg == "main" && (symbol == "main" || symbol == "run" || symbol == "init") || ownSymbol(word) {
		return true
	}
	method := false
	for _, part := range strings.Split(symbol, ".") {
		if goClosure.MatchString(part) && (full || method) {
			continue
		}
		if !goIdentifier.MatchString(part) {
			return false
		}
		if strings.HasPrefix(part, "(*") {
			method = true
		} else if !full && !method && part == strings.ToLower(part) {
			return false
		}
	}
	return true
}

var errorWords = sync.OnceValue(func() map[string]bool {
	words := make(map[string]bool, 4096)
	for _, word := range strings.Fields(errorWordList) {
		words[word] = true
	}
	return words
})

const (
	redactedWord = "<redacted>"
	quotedValue  = "<value>"
)

var placeholders = map[string]bool{
	redactedWord: true, quotedValue: true, "<url>": true, "<email>": true, "<user>": true, "<host>": true,
	"<id>": true, "<n>": true, "<ip>": true,
}

func wordSet(words string) map[string]bool {
	set := make(map[string]bool)
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}

var (
	// urlSchemes are the schemes kept before a URL's IP host.
	urlSchemes = wordSet("http https ws wss tcp udp ssh quic grpc postgres postgresql")
	// pathWords and pathExtensions are the parts of a file path that are the system's or the programs' own.
	pathWords = wordSet("appdata application applications bin cache config dev etc home lib library local opt paperboat" +
		" private proc programdata roaming root run sbin share srv support sys system system32 systemd tmp user users" +
		" usr var volumes windows")
	pathExtensions = wordSet("bak cfg conf crt dat db dll exe go json key lock log pem pid pipe plist service sh sock" +
		" socket tmp toml txt yaml yml")
	// secretKeys name the keys of "key=value" whose value is replaced whatever it reads like.
	secretKeys = []string{"authorization", "cookie", "credential", "key", "passw", "secret", "signature", "token"}
)

var (
	// A quoted value, or an opening quote with nothing to close it: the rest of the text is then the value. A single
	// quote only opens after a space or bracket, so an apostrophe ("can't") is not one.
	quoted     = lazyre.New("\"(?:[^\"\\\\]|\\\\.)*(?:\"|\\\\?$)|`[^`]*(?:`|$)")
	singleQuot = lazyre.New(`(^|[\s(\[{=:])'[^']*(?:'|$)`)
	hostName   = lazyre.New(`^(?:[A-Za-z0-9_](?:[A-Za-z0-9_-]*[A-Za-z0-9_])?\.)+[A-Za-z][A-Za-z0-9-]*\.?$`)
	hostPort   = lazyre.New(`^[A-Za-z0-9_.-]*:[0-9]{1,5}$`)
)

// ErrorText is the form of an error's text that may be reported: the programs' own wording and IP addresses, with
// every other value replaced (see the top of this file). It is printable ASCII of at most MaxErrorText bytes, and
// ErrorText of it is itself.
func ErrorText(text string) string {
	// A replacement can leave punctuation that reads differently the next time, so the text is reduced until it stays.
	// Every pass only keeps what the one before kept or replaces more of it.
	reduced := reduceText(text)
	for range 3 {
		again := reduceText(reduced)
		if again == reduced {
			return reduced
		}
		reduced = again
	}
	return redactedWord
}

// jsonQuoting turns a JSON body's own quotes into plain text. A quote inside a string ("\"") stays a quote, so the
// value it surrounds is still replaced as one.
var jsonQuoting = strings.NewReplacer(`\"`, `"`, `":`, `: `, `,"`, `, `, `"`, "")

// ResponseText is ErrorText for the start of an HTTP answer's body. JSON writes its field names and codes in quotes,
// which in an error's text mark a value; they are read as words here, each kept or replaced like any other.
func ResponseText(body string) string {
	if trimmed := strings.TrimSpace(body); strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
		body = jsonQuoting.Replace(trimmed)
	}
	return ErrorText(body)
}

// reduceText is one pass of ErrorText.
func reduceText(text string) string {
	if len(text) > maxErrorTextInput {
		// The cut may split a word; a part of a word is not in the list.
		text = text[:maxErrorTextInput]
	}
	text = strings.ToValidUTF8(text, " ")
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, text)
	text = quoted.ReplaceAllStringFunc(text, redactQuoted)
	text = singleQuot.ReplaceAllString(text, "${1}"+quotedValue)
	var out strings.Builder
	previous, credential := "", false
	fields := strings.Fields(text)
	for i, field := range fields {
		word, symbol := symbolField(field, fields[:i])
		if !symbol {
			word = redactField(field)
		}
		// What follows the "Bearer" of an authorization header is the credential.
		if credential {
			word = redactedWord
		}
		credential = strings.TrimLeft(field, openingPunct) == "Bearer"
		// A run of unknown words says no more than one, and would show how many words a name has.
		if word == "" || word == redactedWord && strings.HasSuffix(previous, redactedWord) {
			continue
		}
		extra := len(word)
		if out.Len() > 0 {
			extra++
		}
		if out.Len()+extra > MaxErrorText {
			break
		}
		if out.Len() > 0 {
			out.WriteByte(' ')
		}
		out.WriteString(word)
		previous = word
	}
	return out.String()
}

const (
	openingPunct = "([{"
	closingPunct = ".,:;!?)]}"
)

// redactQuoted replaces a quoted value, unless it is only an address, or a URL whose host is one.
func redactQuoted(match string) string {
	if len(match) < 2 || match[len(match)-1] != match[0] {
		return quotedValue
	}
	inner := match[1 : len(match)-1]
	if kept, ok := address(inner); ok {
		return kept
	}
	if strings.Contains(inner, "://") && !strings.Contains(inner, " ") {
		if kept := redactURL(inner); kept != "<url>" {
			return kept
		}
	}
	return quotedValue
}

// redactURL keeps a URL's scheme and an IP host with its port; user, path, query and any host name go.
func redactURL(value string) string {
	// "<ip>" is what ExportErrorText left of the host; url.Parse refuses it.
	if scheme, host, found := strings.Cut(value, "://"); found && host == ipPlaceholder && urlSchemes[scheme] {
		return value
	}
	if len(value) <= maxErrorTextInput {
		if parsed, err := url.Parse(value); err == nil && urlSchemes[parsed.Scheme] {
			if host, ok := address(parsed.Host); ok {
				return parsed.Scheme + "://" + host
			}
		}
	}
	return "<url>"
}

// addressField recognises a field that is an address with punctuation around it, before the address's own brackets
// and colons can be taken for punctuation.
func addressField(field string) (string, bool) {
	rest := strings.TrimLeft(field, "({")
	if len(rest) > maxErrorWord {
		return "", false
	}
	for end := len(rest); end > 0; end-- {
		if kept, ok := address(rest[:end]); ok {
			return asciiPunct(field[:len(field)-len(rest)]) + kept + asciiPunct(rest[end:]), true
		}
		if !strings.ContainsRune(".,:;!?)}", rune(rest[end-1])) {
			break
		}
	}
	return "", false
}

// redactField redacts one space-free field, keeping the punctuation around it.
func redactField(field string) string {
	// A URL or email address is read whole, before a "=" in its query could split it into words. "]" can end a URL's
	// IP host, so it is not trimmed from one.
	if isURL := strings.Contains(field, "://"); isURL || strings.Contains(field, "@") {
		start := len(field) - len(strings.TrimLeft(field, openingPunct))
		end := max(len(strings.TrimRight(field, ".,:;!?)}")), start)
		replaced := "<email>"
		if isURL {
			replaced = redactURL(field[start:end])
		}
		return asciiPunct(field[:start]) + replaced + asciiPunct(field[end:])
	}
	if kept, ok := addressField(field); ok {
		return kept
	}
	// "10.0.0.1:5->10.0.0.2:443" (net.OpError) and "key=value" are two fields each.
	if left, right, found := strings.Cut(field, "->"); found {
		return redactField(left) + "->" + redactField(right)
	}
	if key, value, found := strings.Cut(field, "="); found {
		if value != "" && secretKey(key) {
			return redactField(key) + "=" + redactedWord
		}
		return redactField(key) + "=" + redactField(value)
	}
	start := len(field) - len(strings.TrimLeft(field, openingPunct))
	end := len(strings.TrimRight(field, closingPunct))
	if end <= start {
		return asciiPunct(field)
	}
	return asciiPunct(field[:start]) + redactCore(field[start:end]) + asciiPunct(field[end:])
}

func redactCore(core string) string {
	if placeholders[core] {
		return core
	}
	if kept, ok := address(core); ok {
		return kept
	}
	if !strings.ContainsFunc(core, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return asciiPunct(core)
	}
	lower := strings.ToLower(core)
	switch {
	case len(core) > maxErrorWord:
		return redactedWord
	case isASCII(core) && errorWords()[strings.TrimSuffix(lower, "'s")] && !shouted(core), ownID.MatchString(core), goName(core):
		return core
	case isNumber(core):
		// Status codes, small counts and exit codes; anything longer may identify something.
		if len(core) <= 3 {
			return core
		}
		return "<n>"
	case strings.ContainsAny(core, `/\`):
		return redactPath(core)
	case hostName.MatchString(core) || hostPort.MatchString(core):
		return "<host>"
	}
	// A field punctuation holds together, such as "dial(tcp" or "sync:durable", is its parts.
	if left, right, separator, found := cutAny(core, "():,;[]{}"); found {
		return redactField(left) + separator + redactField(right)
	}
	if strings.ContainsFunc(core, unicode.IsDigit) {
		return "<id>"
	}
	return redactedWord
}

// shouted reports a long word in capitals that is neither an acronym nor an environment variable's name: error
// wording does not write those, while keys, codes and markers do.
func shouted(word string) bool {
	return len(word) > 5 && word != "SQLSTATE" && !strings.Contains(word, "_") && word == strings.ToUpper(word) && word != strings.ToLower(word)
}

func cutAny(value, separators string) (left, right, separator string, found bool) {
	i := strings.IndexAny(value, separators)
	if i <= 0 || i == len(value)-1 {
		return "", "", "", false
	}
	return value[:i], value[i+1:], value[i : i+1], true
}

func secretKey(key string) bool {
	key = strings.ToLower(key)
	for _, name := range secretKeys {
		if strings.Contains(key, name) {
			return true
		}
	}
	return false
}

// redactPath keeps the parts of a file path that are the system's or the programs' own. The part after "home" or
// "Users" is a user's name whatever it reads like.
func redactPath(path string) string {
	var out strings.Builder
	user, start := false, 0
	for i := 0; i <= len(path); i++ {
		if i < len(path) && path[i] != '/' && path[i] != '\\' {
			continue
		}
		if part := path[start:i]; part != "" {
			if user {
				out.WriteString("<user>")
			} else {
				out.WriteString(redactPathPart(part))
			}
			user = strings.EqualFold(part, "home") || strings.EqualFold(part, "users")
		}
		if i < len(path) {
			out.WriteByte(path[i])
		}
		start = i + 1
	}
	return out.String()
}

func redactPathPart(part string) string {
	// "." and "..", the user's own "~" and a Windows drive.
	if placeholders[part] || part == "." || part == ".." || part == "~" || len(part) == 2 && part[1] == ':' && isASCII(part) {
		return part
	}
	name := strings.TrimPrefix(part, ".")
	if base := strings.TrimSuffix(name, ".json"); ownPathWord(name) || ownID.MatchString(base) || base == "<id>" {
		return part
	}
	if dot := strings.LastIndexByte(name, '.'); dot > 0 && pathExtensions[strings.ToLower(name[dot+1:])] && ownPathWord(name[:dot]) {
		return part
	}
	return redactedWord
}

func ownPathWord(name string) bool {
	lower := strings.ToLower(name)
	return isASCII(name) && !shouted(name) && (errorWords()[lower] || pathWords[lower])
}

// address reports an IP address, with or without a port, brackets or prefix length, and gives the form to keep: the
// text itself, but without an IPv6 zone, which may be any text.
func address(value string) (string, bool) {
	if endpoint, err := netip.ParseAddrPort(value); err == nil {
		if endpoint.Addr().Zone() != "" {
			return netip.AddrPortFrom(endpoint.Addr().WithZone(""), endpoint.Port()).String(), true
		}
		return value, true
	}
	if _, err := netip.ParsePrefix(value); err == nil {
		return value, true
	}
	bare, bracketed := value, false
	if len(value) > 2 && value[0] == '[' && value[len(value)-1] == ']' {
		bare, bracketed = value[1:len(value)-1], true
	}
	ip, err := netip.ParseAddr(bare)
	// "::" alone is punctuation in an error text.
	if err != nil || bare == "::" {
		return "", false
	}
	if ip.Zone() == "" {
		return value, true
	}
	if bracketed {
		return "[" + ip.WithZone("").String() + "]", true
	}
	return ip.WithZone("").String(), true
}

func isNumber(value string) bool {
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return value != ""
}

func isASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// asciiPunct keeps the punctuation of value and drops anything else.
func asciiPunct(value string) string {
	return strings.Map(func(r rune) rune {
		if r < utf8.RuneSelf && strings.ContainsRune(`.,:;!?()[]{}<>-+*/|%#&^~_`, r) {
			return r
		}
		return -1
	}, value)
}
