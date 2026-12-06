package redact

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Windows has no permission bits: every writable file reads as mode 0666.
// There a usable key must not be reported as too open, and reading the key
// must not try to change its mode.
func TestMarkerKeyWithoutPermissionBits(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TRACE_HOME", home)
	path := filepath.Join(home, markerKeyFile)
	if _, err := loadMarkerKey(path); err != nil {
		t.Fatal(err)
	}
	if permissionBits {
		if err := os.Chmod(path, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := CheckMarkerKey(); err == nil || !strings.Contains(err.Error(), "mode") {
			t.Fatalf("a key readable by others was reported as %v", err)
		}
	}
	original := permissionBits
	permissionBits = false
	defer func() { permissionBits = original }()
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := CheckMarkerKey(); err != nil || got != path {
		t.Fatalf("usable key reported %q, %v", got, err)
	}
	if key, err := readMarkerKey(path); err != nil || len(key) != 32 {
		t.Fatalf("key unusable: %v", err)
	}
	if after, err := os.Stat(path); err != nil || after.Mode() != before.Mode() {
		t.Fatalf("mode changed from %v to %v: %v", before.Mode(), after.Mode(), err)
	}
}
