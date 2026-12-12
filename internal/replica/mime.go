package replica

import (
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path"
	"sort"
	"strings"
)

// Text formats in this table live in Git. Other files use blob storage.
var noteMIME = map[string]string{".txt": "text/plain", ".md": "text/markdown", ".csv": "text/csv", ".json": "application/json", ".yaml": "application/yaml", ".yml": "application/yaml", ".toml": "application/toml", ".xml": "application/xml"}
var blobMIME = map[string]string{".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".gif": "image/gif", ".webp": "image/webp", ".heic": "image/heic", ".avif": "image/avif", ".mp4": "video/mp4", ".mov": "video/quicktime", ".mkv": "video/x-matroska", ".mp3": "audio/mpeg", ".wav": "audio/wav", ".pdf": "application/pdf", ".zip": "application/zip"}

func FileType(p string) (string, bool) {
	ext := strings.ToLower(path.Ext(p))
	if typ, ok := noteMIME[ext]; ok {
		return typ, false
	}
	if typ, ok := blobMIME[ext]; ok {
		return typ, true
	}
	return "application/octet-stream", true
}

// A missing rules file identifies repositories created before MIME settings.
// A present, empty list means all extensions are inline.
const DefaultMIMERules = "image/*,video/*,audio/*,application/octet-stream," +
	"application/pdf,application/zip,application/gzip,application/x-tar,application/x-gtar-compressed," +
	"application/x-7z-compressed,application/vnd.rar,application/x-xz,application/zstd,application/vnd.bzip3," +
	"application/x-cpio,application/x-lha,application/x-lzh,application/vnd.ms-cab-compressed," +
	"application/java-archive,application/vnd.android.package-archive,application/vnd.comicbook+zip,application/vnd.comicbook-rar"

type mimePolicy struct {
	rules      string
	configured bool
}

func newMIMEPolicy(input string) (mimePolicy, error) {
	if strings.EqualFold(strings.TrimSpace(input), "legacy") {
		return mimePolicy{rules: "legacy"}, nil
	}
	if len(input) > 65536 {
		return mimePolicy{}, errors.New("MIME rules exceed 64 KiB")
	}
	rules, err := MIMERules(input)
	if err != nil {
		return mimePolicy{}, err
	}
	sort.Strings(rules)
	return mimePolicy{strings.Join(rules, ","), true}, nil
}

// Use the same extension table on Android and Linux. Private host MIME
// databases would let paired replicas disagree about the same path.
//
//go:embed mime.types
var mediaTypes string

var additionalTypes = func() map[string]string {
	types := map[string]string{}
	for line := range strings.SplitSeq(mediaTypes, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || fields[0][0] == '#' {
			continue
		}
		for _, ext := range fields[1:] {
			types["."+strings.ToLower(ext)] = strings.ToLower(fields[0])
		}
	}
	return types
}()

func (m mimePolicy) FileType(p string) (string, bool) {
	typ, blob := FileType(p)
	if !m.configured {
		return typ, blob
	}
	if extra := additionalTypes[strings.ToLower(path.Ext(p))]; typ == "application/octet-stream" && extra != "" {
		typ = extra
	}
	family, _, _ := strings.Cut(typ, "/")
	for rule := range strings.SplitSeq(m.rules, ",") {
		if rule == "*/*" || rule == typ || rule == family+"/*" {
			return typ, true
		}
	}
	return typ, false
}

// BlobRules is the creation setting to use when making another replica.
func (m mimePolicy) BlobRules() string {
	if !m.configured {
		return "legacy"
	}
	return m.rules
}

func (m mimePolicy) signature() string {
	if !m.configured {
		return ""
	}
	return digest([]byte("mime-v1:" + m.rules))
}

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
// matching. All supported files are then inline.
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

func (r *Repo) PeerInvitation(p Peer) string {
	invite := p.Address + "#" + p.ID
	if sig := r.signature(); sig != "" {
		invite += "#" + sig
	}
	return invite
}

func (r *Repo) PairInvitation(name, invite string) error {
	addr, rest, ok := strings.Cut(strings.TrimSpace(invite), "#")
	if !ok {
		return fmt.Errorf("paste the peer invitation")
	}
	id, sig, _ := strings.Cut(rest, "#")
	if sig != r.signature() {
		return fmt.Errorf("repository MIME rules differ")
	}
	return r.Peer(Peer{Address: addr, ID: id, Name: strings.TrimSpace(name)}, false)
}

func loadMIMEPolicy(store string) (mimePolicy, error) {
	dir, err := os.OpenRoot(store)
	if err != nil {
		return mimePolicy{}, err
	}
	defer dir.Close()
	file, err := openRegular(dir, "mime-rules")
	if errors.Is(err, os.ErrNotExist) {
		return mimePolicy{}, nil
	}
	if err != nil {
		return mimePolicy{}, err
	}
	defer file.Close()
	raw, err := readLimit(file, 65536)
	if err != nil {
		return mimePolicy{}, err
	}
	return newMIMEPolicy(string(raw))
}
