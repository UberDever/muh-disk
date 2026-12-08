package replica

import (
	"path"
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
