package disk

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

type integration struct {
	messages, reachable []string
	revision            string
}

// Fetch while holding only the local metadata lock. Release it before asking a
// peer to lock its own worktree so simultaneous syncs cannot deadlock.
func (r *Repo) Sync() (string, error) {
	done, err := lock(r.State, "metadata.lock", true)
	if err != nil {
		return "", err
	}
	plan, err := r.integrate()
	done()
	return r.finishSync(plan, err)
}

func (r *Repo) finishSync(plan integration, err error) (string, error) {
	message := strings.Join(plan.messages, "\n")
	if err == nil {
		message, err = r.publish(plan)
	}
	status := message
	if err != nil {
		status = strings.TrimSpace(status + "\n" + err.Error())
	}
	writeErr := atomicFile(filepath.Join(r.State, "last-sync"), encode(status))
	return message, errors.Join(err, writeErr)
}
func (r *Repo) checkMerge() error {
	path, err := r.value("rev-parse", "--git-path", "MERGE_HEAD")
	if err != nil {
		return err
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.Root, path)
	}
	if _, err = os.Stat(path); err == nil {
		files, _ := r.value("diff", "--name-only", "--diff-filter=U")
		return fmt.Errorf("merge in progress in %s; resolve paths using git status, git add and git commit, then run sync again\n%s", r.Root, files)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
func (r *Repo) integrate() (integration, error) {
	var plan integration
	if err := r.checkMerge(); err != nil {
		return plan, err
	}
	ref := "refs/heads/" + r.Branch
	for _, p := range r.peerNames() {
		target := r.Peers[p]
		out, err := r.git("ls-remote", "--symref", "--", target, "HEAD", ref)
		if err != nil {
			plan.messages = append(plan.messages, p+" waiting: "+err.Error())
			continue
		}
		plan.reachable = append(plan.reachable, p)
		hasBranch := false
		for _, line := range strings.Split(string(out), "\n") {
			if strings.HasPrefix(line, "ref: ") && strings.HasSuffix(line, "\tHEAD") && line != "ref: "+ref+"\tHEAD" {
				return plan, fmt.Errorf("%s uses %s; peers must check out the same branch", p, line)
			}
			if strings.HasSuffix(line, "\t"+ref) {
				hasBranch = true
			}
		}
		if !hasBranch {
			continue
		}
		track := "refs/muh-disk/peers/" + p
		args := []string{"fetch", "--no-tags", "--update-shallow"}
		shallow, _ := r.value("rev-parse", "--is-shallow-repository")
		if !r.hasHead() {
			switch r.History {
			case "none":
				args = append(args, "--depth=1")
			case "full":
			default:
				args = append(args, "--shallow-since="+strings.TrimSuffix(r.History, "d")+" days ago")
			}
		} else if r.History == "full" && shallow == "true" {
			args = append(args, "--unshallow")
		}
		args = append(args, "--", target, "+"+ref+":"+track)
		if _, err = r.git(args...); err != nil {
			// A quiet repository may have no commits inside the requested window.
			// Its tip still represents the data the new device needs.
			if !r.hasHead() && strings.HasSuffix(r.History, "d") {
				_, err = r.git("fetch", "--no-tags", "--depth=1", "--", target, "+"+ref+":"+track)
			}
			if err != nil {
				return plan, fmt.Errorf("fetch from %s: %w", p, err)
			}
		}
		if !r.hasHead() {
			_, err = r.git("merge", "--ff-only", track)
		} else {
			_, err = r.git("merge", "--ff", "--no-edit", "--allow-unrelated-histories", track)
		}
		if err != nil {
			return plan, fmt.Errorf("integrate %s in %s: %w; inspect git status, resolve and run sync again", p, r.Root, err)
		}
		plan.messages = append(plan.messages, "Integrated "+p)
	}
	if r.hasHead() {
		var err error
		plan.revision, err = r.value("rev-parse", "HEAD")
		if err != nil {
			return plan, err
		}
	}
	return plan, nil
}
func (r *Repo) publish(plan integration) (string, error) {
	if plan.revision != "" {
		for _, p := range plan.reachable {
			if err := r.push(p, plan.revision); err != nil {
				return strings.Join(plan.messages, "\n"), fmt.Errorf("publish to %s: %w", p, err)
			}
			plan.messages = append(plan.messages, "Published to "+p)
		}
	}
	return strings.Join(plan.messages, "\n"), nil
}
func (r *Repo) push(peer, revision string) error {
	target := r.Peers[peer]
	host, path, err := Endpoint(target)
	if err != nil {
		return err
	}
	args := []string{"push", "--porcelain"}
	if host != "" {
		args = append(args, "--receive-pack=muh-disk receive-pack")
	} else {
		dest, err := Open(path)
		if err != nil {
			return err
		}
		release, err := lock(dest.State, "metadata.lock", true)
		if err != nil {
			return err
		}
		defer release()
		if dest.Branch != r.Branch {
			return fmt.Errorf("peer branch %s differs from %s", dest.Branch, r.Branch)
		}
	}
	args = append(args, "--", target, revision+":refs/heads/"+r.Branch)
	_, err = r.git(args...)
	return err
}

// ReceivePack serializes an incoming Git push with commits and blob publication.
func ReceivePack(path string) error {
	r, err := Open(path)
	if err != nil {
		return err
	}
	release, err := lock(r.State, "metadata.lock", true)
	if err != nil {
		return err
	}
	defer release()
	cmd := exec.Command("git", "receive-pack", r.Root)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}
