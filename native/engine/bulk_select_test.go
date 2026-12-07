package engine

import (
	"slices"
	"testing"

	"github.com/UberDever/muh-disk/native/catalog"
)

func TestBulkSelectors(t *testing.T) {
	blobs := []catalog.Blob{
		{Path: "[pic].jpg", Size: 1},
		{Path: "album/first.jpg", Size: 2},
		{Path: "album/nested/last.jpg", Size: 3},
		{Path: "album/track.ogg", Size: 4},
		{Path: "i.jpg", Size: 5},
	}
	tests := []struct {
		name      string
		blobs     []catalog.Blob
		selectors []string
		want      []catalog.Blob
		wantErr   bool
	}{
		{name: "all", blobs: blobs, want: blobs},
		{name: "empty repository"},
		{name: "no match in empty repository", selectors: []string{"*.jpg"}, wantErr: true},
		{name: "exact nested path", blobs: blobs, selectors: []string{"album/first.jpg"}, want: blobs[1:2]},
		{name: "exact filename takes precedence over bracket expression", blobs: blobs, selectors: []string{"[pic].jpg"}, want: blobs[:1]},
		{name: "slashless wildcard reaches nested basenames", blobs: blobs, selectors: []string{"*.jpg"}, want: []catalog.Blob{blobs[0], blobs[1], blobs[2], blobs[4]}},
		{name: "slash wildcard spans one component", blobs: blobs, selectors: []string{"album/*.jpg"}, want: blobs[1:2]},
		{name: "nested wildcard is relative to root", blobs: blobs, selectors: []string{"album/*/last.jp?"}, want: blobs[2:3]},
		{name: "union removes duplicates in repository order", blobs: blobs, selectors: []string{"album/track.ogg", "*.jpg", "album/first.jpg", "*.jpg"}, want: blobs},
		{name: "unmatched literal rejects entire batch", blobs: blobs, selectors: []string{"i.jpg", "absent.jpg"}, wantErr: true},
		{name: "unmatched glob rejects entire batch", blobs: blobs, selectors: []string{"i.jpg", "*.mp4"}, wantErr: true},
		{name: "bad pattern rejects entire batch", blobs: blobs, selectors: []string{"i.jpg", "["}, wantErr: true},
		{name: "parent traversal rejects entire batch", blobs: blobs, selectors: []string{"i.jpg", "album/../i.jpg"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := selectBlobs(tt.blobs, tt.selectors)
			if (err != nil) != tt.wantErr || !slices.Equal(got, tt.want) {
				t.Fatalf("selectBlobs(%v) = %v, %v; want %v, error %v", tt.selectors, got, err, tt.want, tt.wantErr)
			}
		})
	}
}
