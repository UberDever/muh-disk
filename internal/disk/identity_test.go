package disk

import (
	"bytes"
	"net/netip"
	"strings"
	"testing"
)

func TestPeerExample(t *testing.T) {
	r := &Repo{Root: "/tmp/Lee's files", Options: Options{Device: "phone"}}
	for _, tc := range []struct {
		ip      string
		android bool
		want    []string
	}{
		{"10.1.2.3", false, []string{"peer create phone 'lee@10.1.2.3:/tmp/Lee'\\''s files'"}},
		{"10.1.2.3", true, []string{"Host muh-disk-phone\n", "HostName 10.1.2.3", "User lee", "Port 8022", "peer create phone 'muh-disk-phone:"}},
		{"2001:db8::1", false, []string{"HostName 2001:db8::1", "Port 22", "peer create phone 'muh-disk-phone:"}},
	} {
		var out bytes.Buffer
		writePeerExample(&out, r, "lee", netip.MustParseAddr(tc.ip), tc.android)
		for _, want := range tc.want {
			if !strings.Contains(out.String(), want) {
				t.Errorf("missing %q in %s", want, out.String())
			}
		}
	}
}
