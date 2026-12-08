package engine

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

func (s record) metadataSteps() []string {
	var steps []string
	if s.Fetch {
		steps = append(steps, "fetch")
	}
	if s.Commit {
		steps = append(steps, "commit")
	}
	if s.Push {
		steps = append(steps, "push")
	}
	return steps
}

func (s record) metadataJobs() []Job {
	var jobs []Job
	steps := s.metadataSteps()
	if s.MetadataFailures >= metadataAttemptLimit {
		jobs = append(jobs, Job{Metadata: "sync", State: "cancelled", Error: s.displayError(s.LastError)})
	}
	if len(steps) > 0 || s.Conflict != "" {
		job := Job{Metadata: strings.Join(steps, " → "), State: "queued"}
		if s.Conflict != "" {
			job.Metadata = "resolve conflict with " + s.peerByID(s.Conflict).Label()
			job.State, job.Error = "waiting", s.displayError(s.LastError)
		} else if !s.MetadataRetryAt.IsZero() || (s.LastError != "" && s.MetadataFailures < metadataAttemptLimit) {
			job.State, job.Error, job.RetryAt = "waiting", s.displayError(s.LastError), s.MetadataRetryAt
		}
		jobs = append(jobs, job)
	}
	for _, req := range s.Requests {
		switch req.Action {
		case "fetch", "push", "sync", "commit", "commit and receive":
			jobs = append(jobs, Job{Metadata: req.Action, State: "queued"})
		}
	}
	return jobs
}

func (j Job) Name() string {
	if j.Metadata != "" {
		return "Metadata · " + j.Metadata
	}
	return j.Path
}

// Detail includes the saved deadline so a later lookup never restarts the countdown.
func (j Job) Detail() string {
	if j.RetryAt.IsZero() {
		return j.Error
	}
	return strings.TrimSpace("Next retry due " + j.RetryAt.Local().Format(time.RFC3339) + ". " + j.Error)
}

// Tags describes the latest transfer attempt. A failed attempt can still be waiting for retry.
func (j Job) Tags() []string {
	if j.State == "received" {
		ack := "ack-unknown"
		if j.Acknowledged {
			ack = "acked"
		} else if j.ACKKnown {
			ack = "no-ack"
		}
		return []string{"completed", ack}
	}
	tags := []string{j.State}
	if j.Metadata != "" {
		tags = append([]string{"metadata"}, tags...)
	}
	if (j.State == "waiting" && j.Error != "") || (j.Metadata != "" && j.State == "cancelled") {
		tags = append(tags, "failed")
	}
	return tags
}

var jobTags = []string{"queued", "transferring", "waiting", "failed", "paused", "cancelled", "completed", "acked", "no-ack", "ack-unknown"}

func JobFilters() []string { return append([]string{"unfinished", "all", "metadata"}, jobTags...) }

func (j Job) MatchesTag(tag string) bool {
	switch tag {
	case "all":
		return true
	case "unfinished":
		return j.State != "received"
	}
	return slices.Contains(j.Tags(), tag)
}

func JobCounts(jobs []Job) map[string]int {
	counts := make(map[string]int)
	for _, j := range jobs {
		for _, tag := range j.Tags() {
			counts[tag]++
		}
	}
	return counts
}

func JobSummary(jobs []Job) string {
	if len(jobs) == 0 {
		return "No jobs"
	}
	counts := JobCounts(jobs)
	var parts []string
	if n := counts["metadata"]; n > 0 {
		parts = append(parts, fmt.Sprintf("Metadata jobs: %d", n))
	}
	if n := len(jobs) - counts["metadata"]; n > 0 {
		parts = append(parts, fmt.Sprintf("%d transfers", n))
	}
	for _, tag := range jobTags {
		if n := counts[tag]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", tag, n))
		}
	}
	return strings.Join(parts, " · ")
}

func formatJobs(jobs []Job, args []string, verbose bool) (string, error) {
	var tags []string
	rows := verbose
	order := "path"
	for i := 0; i < len(args); i++ {
		key, value, inline := strings.Cut(args[i], "=")
		switch key {
		case "--all":
			if inline {
				return "", fmt.Errorf("--all takes no value")
			}
			rows = true
		case "--tag", "--sort":
			if !inline {
				i++
				if i == len(args) {
					return "", fmt.Errorf("%s requires a value", key)
				}
				value = args[i]
			}
			rows = true
			if key == "--sort" {
				if value != "tag" && value != "path" {
					return "", fmt.Errorf("sort by tag or path")
				}
				order = value
				continue
			}
			if !slices.Contains(JobFilters(), value) {
				return "", fmt.Errorf("unknown job tag %q; choose %s", value, strings.Join(JobFilters(), ", "))
			}
			tags = append(tags, value)
		default:
			return "", fmt.Errorf("unknown job list option %q", args[i])
		}
	}
	if len(jobs) == 0 {
		return JobSummary(jobs), nil
	}
	var lines []string
	if !rows {
		lines = append(lines, JobSummary(jobs))
	} else {
		slices.SortStableFunc(jobs, func(a, b Job) int {
			if order == "tag" {
				if c := strings.Compare(strings.Join(a.Tags(), ","), strings.Join(b.Tags(), ",")); c != 0 {
					return c
				}
			}
			return strings.Compare(a.Name(), b.Name())
		})
	}
	for _, j := range jobs {
		if !rows && j.Metadata == "" {
			continue
		}
		if slices.ContainsFunc(tags, func(tag string) bool { return !j.MatchesTag(tag) }) {
			continue
		}
		columns := []string{strings.Join(j.Tags(), ","), j.Name()}
		if verbose && j.Metadata == "" {
			columns = append(columns, j.CID, fmt.Sprintf("%d bytes", j.Size))
			if j.TransferPhase != "" {
				columns = append(columns, fmt.Sprintf("%s %d/%d", j.TransferPhase, j.ReceivedBytes, j.Size))
			}
		}
		if detail := j.Detail(); detail != "" {
			columns = append(columns, detail)
		}
		lines = append(lines, strings.Join(columns, "\t"))
	}
	if len(lines) == 0 {
		return "No matching jobs", nil
	}
	return strings.Join(lines, "\n"), nil
}
