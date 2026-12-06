package main

const peerUsage = `Manage named connections for the current worktree. Select another with --repo DIRECTORY.

  muh-disk peer list [--porcelain]
  muh-disk peer show NAME
  muh-disk peer create NAME TARGET
  muh-disk peer update NAME TARGET
  muh-disk peer delete NAME

Example: muh-disk peer create tablet me@192.168.1.12:/home/me/disk
TARGET is an absolute local path or SSH [user@]host:/absolute/worktree.
Run muh-disk device show on the other device for its address and peer command.
The list contains manually configured destinations. Updating or deleting a
peer affects future syncs and new jobs. Existing jobs keep their destination.
Use muh-disk job list and muh-disk job cancel ID to stop an existing job.
`

const jobUsage = `Manage blob deliveries for the current worktree, or select one with --repo DIRECTORY.

  muh-disk job enqueue               Queue available blobs for configured peers
  muh-disk job list                  List jobs and their IDs
  muh-disk job show ID               Show destination, state and progress
  muh-disk job pause|resume ID       Suspend or continue delivery
  muh-disk job cancel|retry ID       Cancel or start a fresh attempt
`

const workerUsage = `  muh-disk worker once                  Process jobs for this worktree
  muh-disk worker run [--interval 15s]  Process all enrolled worktrees in the foreground
`

const deviceUsage = `  muh-disk device show   Show this device's IPs and peer commands for its worktrees
`

// A resource verb can share an existing handler with a legacy command.
var resources = map[string]struct {
	help  string
	verbs map[string]string
}{
	"repo":   {repoUsage, map[string]string{"create": "repo create", "list": "repo list", "show": "repo show", "update": "repo update", "delete": "repo delete", "changes": "changes", "commit": "commit", "sync": "sync"}},
	"peer":   {peerUsage, map[string]string{"list": "peer list", "show": "peer show", "create": "peer create", "update": "peer update", "delete": "peer delete"}},
	"job":    {jobUsage, map[string]string{"list": "job list", "show": "job show", "enqueue": "transfer", "pause": "pause", "resume": "resume", "retry": "retry", "cancel": "cancel"}},
	"worker": {workerUsage, map[string]string{"once": "work", "run": "daemon"}},
	"device": {deviceUsage, map[string]string{"show": "whoami"}},
}

func helpArg(s string) bool { return s == "--help" || s == "-h" || s == "help" }
