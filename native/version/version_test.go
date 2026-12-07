package version

import (
	"encoding/xml"
	"os"
	"testing"
)

func TestAndroidReleaseVersion(t *testing.T) {
	manifest, err := os.ReadFile("../cmd/muh-disk-android/AndroidManifest.xml")
	if err != nil {
		t.Fatal(err)
	}
	var app struct {
		Version string `xml:"http://schemas.android.com/apk/res/android versionName,attr"`
	}
	if err := xml.Unmarshal(manifest, &app); err != nil {
		t.Fatal(err)
	}
	if app.Version != Name {
		t.Fatalf("Android manifest version %q, app version %q", app.Version, Name)
	}
}
