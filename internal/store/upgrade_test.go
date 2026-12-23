package store

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyWindowsSettingsAndDirs(t *testing.T) {
	local, portable := t.TempDir(), t.TempDir()
	t.Setenv("LOCALAPPDATA", local)
	exe := filepath.Join(portable, "yogod.exe")
	if defaultDir(exe) != filepath.Join(local, "yogod") {
		t.Fatal("normal dir")
	}
	path := filepath.Join(portable, SettingsFile)
	raw := []byte(`{"version":1,"theme":"aurora","mode":"focus","dynamic":false,"brightness":{"dot":17,"keys":63},"typing_guard":true,"outputs":{"dot":false,"keys":true}}`)
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if defaultDir(exe) != portable {
		t.Fatal("legacy portable dir")
	}
	s, err := Open(portable)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Save(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(portable)
	if err != nil {
		t.Fatal(err)
	}
	c := s.Snapshot()
	if c.KBEffect != nil || len(c.CompanionFaces) != 0 || c.Mode != "focus" || c.Theme != "aurora" || c.Dynamic || c.Bright.Dot != 17 || c.Bright.Keys != 63 || !c.TypingGuard || c.Outputs.Dot || !c.Outputs.Keys {
		t.Fatalf("preferences lost: %+v", c)
	}
	marker := t.TempDir()
	if err = os.WriteFile(filepath.Join(marker, PortableMarker), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if defaultDir(filepath.Join(marker, "yogod.exe")) != marker {
		t.Fatal("marker dir")
	}
}
