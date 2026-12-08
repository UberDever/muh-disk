package engine

import (
	"context"
	"errors"
	"fmt"
	"github.com/UberDever/muh-disk/native/catalog"
	"github.com/UberDever/muh-disk/native/content"
	"github.com/UberDever/muh-disk/native/gitstore"
	"slices"
	"strconv"
	"strings"
	"time"
)

// IDs remain authoritative when different devices choose the same name.
func (s record) selectPeer(value string) (content.Peer, error) {
	for _, p := range s.Peers {
		if p.ID == value {
			return p, nil
		}
	}
	var selected content.Peer
	for _, p := range s.Peers {
		if p.Label() == value {
			if selected.ID != "" {
				return content.Peer{}, errors.New("multiple peers use this name; choose a device ID from repo peer list --details")
			}
			selected = p
		}
	}
	if selected.ID == "" {
		return content.Peer{}, errors.New("unknown peer; see repo peer list --details")
	}
	return selected, nil
}

func (e *Engine) Do(ctx context.Context, args ...string) (string, error) {
	if err := e.commandReady(ctx); err != nil {
		return "", err
	}
	if e.view().Detached {
		return "", ErrDetached
	}
	ctx, finish := e.untilClose(ctx)
	defer finish()
	if len(args) > 0 && args[0] == "whoami" {
		s := e.view()
		id := fmt.Sprintf("%s\nDevice ID: %s", s.Name, e.node.ID())
		if len(args) == 1 {
			return id, nil
		}
		if slices.Equal(args[1:], []string{"--details"}) {
			return id + "\nPairing addresses:\n" + strings.Join(e.invitations(s.Port), "\n"), nil
		}
		return "", errors.New("expected no arguments or --details")
	}
	if len(args) < 2 {
		return "", errors.New("expected a resource and command")
	}
	action, params := strings.Join(args[:2], " "), args[2:]
	if action == "job pause" || action == "job cancel" || action == "job resume" || action == "job retry" {
		if len(params) != 1 {
			return "", errors.New("expected a transfer path")
		}
		out, err := e.QueueJob(ctx, args[1], params[0])
		if err == nil && (args[1] == "retry" || args[1] == "resume") {
			return e.transferResult(ctx, params[0], "", nil)
		}
		return out, err
	}
	if args[0] == "schedule" {
		return e.scheduleCommand(args[1], params)
	}
	if action == "blob pull" {
		return e.pull(ctx, params)
	}
	if action == "repo status" && slices.Equal(params, []string{"--summary"}) {
		return e.describe(ctx)
	}
	if action == "job list" {
		return formatJobs(e.RepositoryJobs(), params, TraceSink(ctx) != nil)
	}
	if action == "stage list" {
		return e.stageList(params)
	}
	if action == "blob list" {
		return e.blobList(ctx, params)
	}
	if action == "peer list" {
		details := slices.Equal(params, []string{"--details"})
		if len(params) != 0 && !details {
			return "", errors.New("expected no arguments or --details")
		}
		e.RefreshPeerNames(ctx)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		var rows []string
		for _, peer := range e.view().Peers {
			if details {
				rows = append(rows, peer.ListEntry())
			} else {
				rows = append(rows, peer.Label())
			}
		}
		if len(rows) == 0 {
			return "No peers paired", nil
		}
		return strings.Join(rows, "\n"), nil
	}
	if err := e.lock(ctx); err != nil {
		return "", err
	}
	defer e.unlock()
	if e.view().Detached {
		return "", ErrDetached
	}
	switch action {
	case "stage remove":
		return e.removeStagesByPath(ctx, params)
	case "repo delete":
		if len(params) != 0 {
			break
		}
		err := e.update(func(s *record) { s.Detached = true })
		if err == nil {
			e.stop()
		}
		return "Detached " + e.root, err
	case "repo update":
		return e.repoSettings(params)
	case "repo rules":
		return e.rules(params)
	case "mime list", "mime create", "mime update", "mime delete", "mime defaults":
		return e.mime(args[1], params)
	case "repo review", "repo status":
		if len(params) != 0 {
			break
		}
		lines, err := e.reviewChanges(ctx)
		if err != nil {
			return "", err
		}
		if len(lines) == 0 {
			lines = []string{"No local file changes"}
		}
		if action == "repo status" {
			summary, err := e.describe(ctx)
			if err != nil {
				return "", err
			}
			if len(lines) > 12 && TraceSink(ctx) == nil {
				total := len(lines)
				all := lines
				lines = append(slices.Clone(lines[:12]), fmt.Sprintf("%d more changes. Use repo review for the full list.", total-12))
				for _, label := range []string{"missing", "restored"} {
					if slices.ContainsFunc(all, func(line string) bool { return strings.HasPrefix(line, label+"\t") }) && !slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, label+"\t") }) {
						lines = append(lines, label+" paths need review · see repo review")
					}
				}
			}
			lines = append([]string{summary, "Local changes:"}, lines...)
			for _, hint := range []struct{ prefix, cmd string }{
				{"missing\t", "To record an intentional deletion: muh-disk repo commit --delete RELPATH"},
				{"restored\t", "To accept a re-added file: muh-disk repo commit --restore RELPATH"},
			} {
				if slices.ContainsFunc(lines, func(line string) bool { return strings.HasPrefix(line, hint.prefix) }) {
					lines = append(lines, hint.cmd)
				}
			}
		}
		return strings.Join(lines, "\n"), nil
	case "repo commit":
		var deletes, restores []string
		for i := 0; i < len(params); i++ {
			switch params[i] {
			case "--delete", "--restore":
				flag := params[i]
				i++
				if i == len(params) {
					return "", fmt.Errorf("%s requires a path", flag)
				}
				if flag == "--delete" {
					deletes = append(deletes, params[i])
				} else {
					restores = append(restores, params[i])
				}
			default:
				deletes = append(deletes, params[i])
			}
		}
		phase := TraceSink(ctx)
		var file func(int, int, string)
		if phase != nil {
			file = func(i, n int, p string) { phase(fmt.Sprintf("Inspecting %d/%d · %s", i, n, p)) }
		}
		return e.commitReviewed(ctx, deletes, restores, file, phase)
	case "repo sync", "repo fetch", "repo push":
		if len(params) != 0 {
			break
		}

		return e.schedule(ctx, action != "repo push", false, action != "repo fetch", TraceSink(ctx))
	case "repo reset", "repo rebase":
		if len(params) != 1 {
			break
		}
		s := e.view()
		peer, err := s.selectPeer(params[0])
		if err != nil {
			return "", err
		}
		id := peer.ID
		if s.Conflict != "" && s.Conflict != id {
			return "", errors.New("resolve the conflict with the other peer first")
		}
		if s.Commit || ((s.Fetch || s.Push) && s.Conflict == "") {
			return "", errors.New("finish the pending metadata tasks before changing history")
		}
		if action == "repo reset" {
			err = gitstore.ResetToPeer(e.root, id)
		} else {
			err = gitstore.RebaseOntoPeer(e.root, id)
		}
		if err != nil {
			return "", err
		}
		err = e.update(func(s *record) { s.Conflict = ""; s.Fetch = false; s.LastError = "" })
		return "Updated local history. Use repo push to publish.", err
	case "repo resolve":
		if len(params) != 2 {
			break
		}
		s := e.view()
		peer, err := s.selectPeer(params[0])
		if err != nil {
			return "", err
		}
		if s.Conflict == "" || s.Conflict != peer.ID {
			return "", errors.New("select the peer listed under pending conflicts")
		}
		if err := gitstore.Resolve(e.root, peer.ID, params[1]); err != nil {
			return "", err
		}
		if err := e.update(func(s *record) { s.Conflict = ""; s.LastError = "" }); err != nil {
			return "", err
		}
		exchange, err := e.schedule(ctx, true, false, true, TraceSink(ctx))
		return strings.TrimSpace("Resolved the local merge conflict. " + exchange), err
	case "peer pair":
		if len(params) != 1 {
			break
		}
		p, err := content.ParseInvitation(params[0])
		if err != nil {
			return "", err
		}
		if p.ID == e.node.ID() {
			return "", errors.New("this invitation belongs to this repo on this device")
		}
		if err := e.update(func(s *record) {
			i := slices.IndexFunc(s.Peers, func(q content.Peer) bool { return q.ID == p.ID })
			if i < 0 {
				s.Peers = append(s.Peers, p)
			} else {
				if p.Name == "" {
					p.Name = s.Peers[i].Name
				}
				s.Peers[i] = p
			}
			s.Fetch = true
			s.Push = true
			s.resetMetadataRetry()
		}); err != nil {
			return "", err
		}
		return "Paired " + p.Label() + ". Add this device on the other peer. Metadata sync queued.", nil
	case "peer remove":
		if len(params) != 1 {
			break
		}
		s := e.view()
		peer, err := s.selectPeer(params[0])
		if err != nil {
			return "", err
		}
		id := peer.ID
		return "Removed " + peer.Label(), e.update(func(s *record) {
			s.Peers = slices.DeleteFunc(s.Peers, func(p content.Peer) bool { return p.ID == id })
			delete(s.Sent, id)
			delete(s.Incoming, id)
			delete(s.ReviewIncoming, id)
			delete(s.Applied, id)
		})
	}
	return "", fmt.Errorf("unknown command or incorrect arguments for %q", action)
}

// ACKDetail describes this completed attempt. Historical receipts in Git can
// predate a retry or a policy change, so they cannot identify its outcome.
func (j Job) ACKDetail() string {
	if j.State != "received" {
		return ""
	}
	switch {
	case j.Acknowledged:
		return "Delivery ACK recorded"
	case j.ACKKnown:
		return "No ACK issued by this download (expiry enabled)"
	default:
		return "ACK outcome unavailable for this older job"
	}
}

func (e *Engine) transferResult(ctx context.Context, path, expectedCID string, batch *pullBatch) (string, error) {
	created, ack, err := e.deliver(ctx, path, expectedCID, nil, batch)
	if err != nil {
		return "Transfer saved for retry", err
	}
	if ack == nil {
		return "Transfer " + path + " (see repo job list)", nil
	}
	result := Job{State: "received", ACKKnown: true, Acknowledged: *ack}
	if !created {
		return "Already present: " + path + ". " + result.ACKDetail() + ".", nil
	}
	return "Received " + path + ". " + result.ACKDetail() + ".", nil
}

func (e *Engine) reviewChanges(ctx context.Context) ([]string, error) {
	return catalog.Changes(catalog.WithScanCache(ctx, &e.scanCache), e.root, e.view().Rules)
}

// CommitReviewed runs the same ordered operation as repo commit on a caller-owned worker.
func (e *Engine) CommitReviewed(ctx context.Context, deletes, restores []string, file func(int, int, string), phase func(string)) (string, error) {
	ctx, finish := e.untilClose(ctx)
	defer finish()
	if err := e.lock(ctx); err != nil {
		return "", err
	}
	defer e.unlock()
	if e.view().Detached {
		return "", ErrDetached
	}
	return e.commitReviewed(ctx, deletes, restores, file, phase)
}

func (e *Engine) commitReviewed(ctx context.Context, deletes, restores []string, file func(int, int, string), phase func(string)) (string, error) {
	if e.view().Conflict != "" {
		return "", errors.New("resolve the pending merge conflict before committing")
	}
	if phase != nil {
		phase("Scanning and staging local files")
	}
	if err := catalog.StageReviewed(catalog.WithScanCache(ctx, &e.scanCache), e.root, e.node, deletes, restores, e.view().Rules, file, phase); err != nil {
		return "", err
	}
	return e.schedule(ctx, true, true, true, phase)
}

func (e *Engine) schedule(ctx context.Context, fetch, commit, push bool, phase func(string)) (string, error) {
	if err := e.update(func(s *record) {
		s.resetMetadataRetry()
		s.Fetch = s.Fetch || fetch
		s.Commit = s.Commit || commit
		s.Push = s.Push || push
		if commit {
			s.Rules.Reclassify = false
		}
	}); err != nil {
		return "", err
	}
	before := e.view()
	oldHead, readBefore := gitstore.Head(e.root)
	if id := before.Conflict; id != "" && fetch && !commit {
		if err := gitstore.Resolve(e.root, id, "retry"); err != nil {
			return "", err
		}
		if err := e.update(func(s *record) { s.Conflict = ""; s.LastError = "" }); err != nil {
			return "", err
		}
	}
	runErr := e.runMetadata(ctx, phase)
	newHead, readAfter := gitstore.Head(e.root)
	after := e.view()
	if readBefore != nil || readAfter != nil {
		return "", errors.Join(runErr, readBefore, readAfter)
	}
	return syncSummary(oldHead, newHead, before, after, runErr), runErr
}

func syncSummary(oldHead, newHead string, before, after record, runErr error) string {
	var published []string
	for _, peer := range after.Peers {
		if after.Sent[peer.ID] != before.Sent[peer.ID] {
			published = append(published, peer.Label())
		}
	}
	var lines []string
	switch {
	case oldHead != newHead:
		lines = append(lines, fmt.Sprintf("Local history changed from %s to %s.", commitLabel(oldHead), commitLabel(newHead)))
	case len(published) != 0 || runErr != nil || after.Published.Commit != before.Published.Commit:
		lines = append(lines, "Local history unchanged ("+commitLabel(newHead)+").")
	default:
		lines = append(lines, "No metadata changes ("+commitLabel(newHead)+").")
	}
	if len(published) > 0 {
		lines = append(lines, "Published to "+strings.Join(published, ", ")+".")
	} else if after.Published.Commit != before.Published.Commit && oldHead == newHead {
		lines = append(lines, "Prepared the local commit for sharing.")
	}
	if len(after.Peers) == 0 {
		lines = append(lines, "No peers paired.")
	}
	if runErr != nil && !errors.Is(runErr, ErrSyncCancelled) {
		lines = append(lines, "Metadata work remains pending. See repo job list.")
	}
	return strings.Join(lines, " ")
}

func commitLabel(oid string) string {
	if oid == "" {
		return "empty repo"
	}
	return oid[:min(12, len(oid))]
}
func (e *Engine) rules(args []string) (string, error) {
	r := e.view().Rules
	for i := 0; i < len(args); i += 2 {
		if i+1 == len(args) {
			return "", errors.New("missing rule value")
		}
		if err := setRule(&r, args[i], args[i+1]); err != nil {
			return "", err
		}
	}
	if len(args) > 0 {
		if err := e.update(func(s *record) { s.Rules = r }); err != nil {
			return "", err
		}
	}
	return formatRules(r), nil
}
func setRule(r *catalog.Rules, option, value string) error {
	switch option {
	case "--mime":
		rules, err := catalog.MIMERules(value)
		if err != nil {
			return err
		}
		mime := strings.Join(rules, ",")
		r.Reclassify = r.Reclassify || r.MIME != mime
		r.MIME = mime
	case "--original-ttl":
		ttl, err := parseTTL(value)
		if err != nil {
			return err
		}
		r.OriginalTTL = ttl
	case "--min-bytes":
		v, err := strconv.ParseInt(value, 10, 64)
		if err != nil || v < 0 {
			return errors.New("minimum size must be a nonnegative byte count")
		}
		r.Reclassify = r.Reclassify || r.MinBytes != v
		r.MinBytes = v
	default:
		return errors.New("expected --mime, --min-bytes or --original-ttl")
	}
	return nil
}
func formatRules(r catalog.Rules) string {
	return fmt.Sprintf("MIME rules: %s\nMinimum bytes: %d\nOriginal TTL: %s", r.MIME, r.MinBytes, formatTTL(r.OriginalTTL))
}

func (e *Engine) repoSettings(args []string) (string, error) {
	if len(args) == 1 && !strings.HasPrefix(args[0], "-") {
		args = []string{"--device", args[0]}
	}
	current := e.view()
	name, rules := current.Name, current.Rules
	var at *string
	for i := 0; i < len(args); i += 2 {
		if i+1 == len(args) {
			return "", fmt.Errorf("%s requires a value", args[i])
		}
		value := args[i+1]
		switch args[i] {
		case "--device":
			if strings.TrimSpace(value) == "" {
				return "", errors.New("device label is empty")
			}
			name = value
		case "--schedule":
			if value == "off" {
				value = ""
			} else if err := validateScheduleTime(value); err != nil {
				return "", err
			}
			at = &value
		default:
			if err := setRule(&rules, args[i], value); err != nil {
				return "", err
			}
		}
	}
	if len(args) > 0 {
		_, err := e.saveSettings(at, func(s *record) { s.Name = name; s.Rules = rules })
		if err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("Device: %s\nListen port: %d\n%s\n%s", name, current.Port, formatRules(rules), e.ScheduleStatus().String()), nil
}
func (e *Engine) describe(ctx context.Context) (string, error) {
	var out []string
	v, err := e.snapshot(false)
	if err != nil {
		return "", err
	}
	pending := strings.Join(v.Pending, ", ")
	if pending == "" {
		pending = "none"
	}
	out = append(out, fmt.Sprintf("%s\n%s\nPeers: %d   Blobs: %d   Transfers: %d\nPending: %s", v.Name, v.Root, len(v.Peers), len(v.Blobs), len(v.Jobs), pending))
	out = append(out, "Metadata format: "+v.MetadataFormat, "Original TTL: "+formatTTL(v.Rules.OriginalTTL))
	if v.Schedule.At != "" {
		out = append(out, v.Schedule.String())
	}
	if v.LastError != "" {
		out = append(out, "Last error: "+v.LastError)
	}
	var expired int
	compact := len(v.LocalFiles) > 12 && TraceSink(ctx) == nil
	for _, f := range v.LocalFiles {
		if f.ExpiredAt.IsZero() {
			continue
		}
		expired++
		if !compact {
			out = append(out, fmt.Sprintf("Deleted from %s by TTL: %s\t%s\t%s", v.Name, f.Path, f.CID, f.ExpiredAt.Format(time.RFC3339)))
		}
	}
	if compact && expired > 0 {
		out = append(out, fmt.Sprintf("Expired locally: %d (use -v for paths)", expired))
	}
	return strings.Join(out, "\n"), nil
}
