package replica

import (
	"github.com/UberDever/muh-disk/internal/gitdb"
	"path/filepath"
	"strings"
)

// Select public registration fields explicitly. pairing.json also contains the private key.
func Diagnostics(root string, c Config, r *Repo) map[string]any {
	const unknown = "Unavailable"
	out := map[string]any{"repository": c.Name, "repositoryID": c.RepositoryID, "replica": c.Device, "folder": c.Folder, "port": c.Port, "peers": c.Peers, "schedule": c.SyncTiming(), "lastProcessedSlotUnix": c.LastSyncSlot, "archiveFolder": c.ArchiveFolder, "archiveDays": c.ArchiveDays, "archiveNextRunUnix": c.ArchiveNextRun, "archiveLastRunUnix": c.ArchiveLastRun, "fingerprint": unknown, "head": unknown, "oldHead": unknown, "pendingTransfers": unknown, "listenerAddress": unknown, "listenerStatus": "Offline"}
	out["blobMIMERules"] = unknown
	if r == nil {
		store := root
		if c.Folder != "" {
			store = filepath.Join(c.Folder, ".muh-disk")
		}
		if policy, err := loadMIMEPolicy(store); err == nil {
			out["blobMIMERules"] = policy.BlobRules()
		}
		db := gitdb.DB(filepath.Join(store, "registry.git"))
		if head, err := db.Ref("HEAD"); err == nil {
			out["head"] = head
		}
		if old, err := db.Ref(gitdb.Checkpoint); err == nil {
			out["oldHead"] = old
		}
		if reg, err := readRegistration(root); err == nil && reg.Fingerprint != "" {
			out["fingerprint"] = reg.Fingerprint
		}
		return out
	}
	out["blobMIMERules"] = r.BlobRules()
	out["fingerprint"] = r.ID
	out["head"], out["oldHead"] = r.Heads()
	invite, status := r.Invitation()
	if invite != "" {
		addr, _, _ := strings.Cut(invite, "#")
		out["listenerAddress"] = addr
		status = "Listening"
	}
	out["listenerStatus"] = status
	count := 0
	for _, j := range r.Transfers() {
		if j.State != "Complete" {
			count++
		}
	}
	out["pendingTransfers"] = count
	return out
}
