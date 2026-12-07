package catalog

import (
	"fmt"
	"strings"
)

// MIMETypeRule returns the canonical identity used by both the CLI and UI.
// A rule names an RFC 6838 type/subtype, a whole type, or all media types.
func MIMETypeRule(value string) (string, error) {
	value = strings.TrimSpace(value)
	if value == "*/*" {
		return value, nil
	}
	typ, sub, ok := strings.Cut(value, "/")
	if !ok || !mediaName(typ) || (sub != "*" && !mediaName(sub)) {
		return "", fmt.Errorf("invalid MIME rule %q; use type/subtype, type/* or */*", value)
	}
	return strings.ToLower(value), nil
}

func mediaName(s string) bool {
	if len(s) == 0 || len(s) > 127 {
		return false
	}
	for i, c := range []byte(s) {
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' {
			continue
		}
		if i == 0 || !strings.ContainsRune("!#$&-^_.+", rune(c)) {
			return false
		}
	}
	return true
}

// MIMERules parses a full replacement list. An empty list disables MIME
// matching; the separately configured minimum byte size still applies.
func MIMERules(csv string) ([]string, error) {
	if strings.TrimSpace(csv) == "" {
		return nil, nil
	}
	var rules []string
	seen := map[string]bool{}
	for _, field := range strings.Split(csv, ",") {
		rule, err := MIMETypeRule(field)
		if err != nil {
			return nil, err
		}
		if seen[rule] {
			return nil, fmt.Errorf("duplicate MIME rule %q", rule)
		}
		seen[rule] = true
		rules = append(rules, rule)
	}
	return rules, nil
}

func matchesMIME(csv, mediaType string) bool {
	typ, _, _ := strings.Cut(strings.ToLower(mediaType), "/")
	for _, rule := range strings.Split(csv, ",") {
		rule = strings.TrimSpace(rule)
		if rule == "*/*" || strings.EqualFold(rule, mediaType) || strings.EqualFold(rule, typ+"/*") {
			return true
		}
	}
	return false
}
