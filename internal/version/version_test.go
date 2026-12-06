package version

import "testing"

func TestLinkerValuesTakePrecedence(t *testing.T) {
	original, commit := Version, Commit
	defer func() { Version, Commit = original, commit }()
	Version, Commit = "0.0.1", "abc123"
	info := Get("")
	if info.Version != "0.0.1" || info.Commit != "abc123" || info.Name != "trace-brain" || info.CompanionProtocol != CompanionProtocol || info.Go == "" {
		t.Fatalf("info %+v", info)
	}
	if got := Get("1.2.3").Version; got != "1.2.3" {
		t.Fatalf("bundle override ignored: %q", got)
	}
}

func TestDefaultsToDev(t *testing.T) {
	// Test binaries carry no module version, so the default stays "dev".
	if got := Get("").Version; got != "dev" {
		t.Fatalf("version %q, want dev", got)
	}
	if got := Get("dev").Version; got != "dev" {
		t.Fatalf("version %q, want dev", got)
	}
}

func TestModuleVersion(t *testing.T) {
	for _, tc := range []struct {
		main string
		vcs  bool
		want string
	}{
		{"", false, "dev"},
		{"(devel)", true, "dev"},
		{"v0.0.1", false, "v0.0.1"},
		{"v0.0.0-20261206071910-2168ab7ced0c", false, "v0.0.0-20261206071910-2168ab7ced0c"},
		{"v0.0.0-20261206071910-2168ab7ced0c+dirty", true, "dev"},
		{"v0.0.0-20261206071910-2168ab7ced0c", true, "dev"},
		{"v0.0.2-0.20261206071910-2168ab7ced0c", true, "dev"},
		{"v0.0.1", true, "v0.0.1"},
		{"v0.0.1+dirty", true, "dev"},
	} {
		if got := moduleVersion(tc.main, tc.vcs); got != tc.want {
			t.Errorf("moduleVersion(%q, %v) = %q; want %q", tc.main, tc.vcs, got, tc.want)
		}
	}
}
