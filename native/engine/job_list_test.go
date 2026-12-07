package engine

import (
	"strings"
	"testing"
)

func TestJobFiltersAndSummary(t *testing.T) {
	jobs := []Job{{Path: "z", State: "waiting", Error: "peer offline"}, {Path: "b", State: "received", Acknowledged: true, CID: "cid"}, {Path: "a", State: "received", ACKKnown: true}, {Path: "c", State: "received"}, {Path: "d", State: "paused"}}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "5 transfers · waiting 1 · failed 1 · paused 1 · completed 3 · acked 1 · no-ack 1 · ack-unknown 1"},
		{[]string{"--tag", "failed"}, "waiting,failed\tz\tpeer offline"},
		{[]string{"--tag=completed", "--tag", "acked"}, "completed,acked\tb"},
		{[]string{"--tag", "unfinished"}, "paused\td\nwaiting,failed\tz\tpeer offline"},
		{[]string{"--tag", "failed", "--tag", "completed"}, "No matching transfers"},
	} {
		got, err := formatJobs(jobs, tc.args, false)
		if err != nil || got != tc.want {
			t.Fatal(tc.args, got, err)
		}
	}
	if out, err := formatJobs(jobs, []string{"--sort", "tag"}, true); err != nil || !strings.Contains(out, "b\tcid") {
		t.Fatal(out, err)
	}
	if _, err := formatJobs(jobs, []string{"--tag", "typo"}, false); err == nil {
		t.Fatal("unknown tag accepted")
	}
}
