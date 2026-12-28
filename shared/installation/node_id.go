package installation

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const (
	// RegionNameMax is the maximum rune length of a region's display name.
	RegionNameMax = 48
	// NodeIDMax is the maximum length of a full node ID (e.g. "mumbai-1"), matching the DNS label cap.
	NodeIDMax = 40
	// RegionPrefixMax leaves room for "-" and the node suffix inside NodeIDMax.
	RegionPrefixMax = 24
)

var (
	nodeIDPattern     = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,38}[a-z0-9])?$`)
	nodeSuffixPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?$`)
)

// ValidRegionName trims name and checks it is 1 to RegionNameMax printable characters.
func ValidRegionName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if !utf8.ValidString(name) || name == "" || utf8.RuneCountInString(name) > RegionNameMax {
		return "", fmt.Errorf("name the region with 1 to %d characters", RegionNameMax)
	}
	for _, r := range name {
		if !unicode.IsGraphic(r) || unicode.In(r, unicode.Cf) {
			return "", errors.New("use letters, digits, spaces and punctuation in the region name")
		}
	}
	return name, nil
}

// ValidNodeID reports whether id is a valid DNS label ID (lowercase letters, digits and dashes, starting with a letter, 1-40 chars).
func ValidNodeID(id string) bool { return nodeIDPattern.MatchString(id) }

// FullNodeID validates suffix behind prefix+"-" and returns the full node ID, matching validNodeId in the panel.
func FullNodeID(prefix, suffix string) (string, error) {
	id := prefix + "-" + suffix
	switch {
	case !nodeSuffixPattern.MatchString(suffix):
		return "", errors.New("the node ID takes lowercase letters, digits and dashes, and does not begin or end with a dash")
	case suffix == prefix || strings.HasPrefix(suffix, prefix+"-"):
		return "", fmt.Errorf("the address begins with %q already; type only the node ID, without the region", prefix+"-")
	case len(id) > NodeIDMax:
		return "", fmt.Errorf("%q is longer than %d characters; choose a shorter node ID", id, NodeIDMax)
	}
	return id, nil
}

// ValidateFullNodeID checks that id starts with prefix+"-" and has a valid node suffix within NodeIDMax.
func ValidateFullNodeID(prefix, id string) error {
	suffix, ok := strings.CutPrefix(id, prefix+"-")
	if !ok {
		return fmt.Errorf("start with the region prefix %q (for example %s-1)", prefix+"-", prefix)
	}
	_, err := FullNodeID(prefix, suffix)
	return err
}

// SlugBase turns a name (such as a hostname or region name) into a lowercase DNS label base capped at maxLen.
func SlugBase(name string, maxLen int) string {
	var b strings.Builder
	dash := false
	for _, r := range norm.NFKD.String(name) {
		switch {
		case r >= 'A' && r <= 'Z':
			r += 'a' - 'A'
			fallthrough
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case unicode.Is(unicode.Mn, r):
			// Combining marks are dropped, not separators: "Ünïcode" is "unicode"; "Lab—West" is "lab-west".
		default:
			if !dash && b.Len() > 0 {
				b.WriteByte('-')
				dash = true
			}
		}
	}
	slug := strings.Trim(b.String(), "-")
	if slug == "" || slug[0] < 'a' || slug[0] > 'z' {
		slug = "r-" + slug
	}
	if maxLen > 0 && len(slug) > maxLen {
		slug = slug[:maxLen]
	}
	return strings.TrimRight(slug, "-")
}
