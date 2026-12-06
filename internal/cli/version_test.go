package cli

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestVersionReportsBundleVersion(t *testing.T) {
	original := Version
	defer func() { Version = original }()
	Version = "v1.2.3"
	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"version"})
	if err := cmd.Execute(); err != nil || out.String() != "trace-brain v1.2.3\n" {
		t.Fatalf("version output %q %v", out.String(), err)
	}
	if buildVersion() != "v1.2.3" {
		t.Fatal("MCP would not report the bundle version")
	}
}

func TestVersionFlagAndJSON(t *testing.T) {
	original := Version
	defer func() { Version = original }()
	Version = "0.0.1"
	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"--version"})
	if err := cmd.Execute(); err != nil || out.String() != "trace-brain 0.0.1\n" {
		t.Fatalf("--version output %q %v", out.String(), err)
	}
	out.Reset()
	cmd = newRoot()
	cmd.SetOut(&out)
	cmd.SetArgs([]string{"version", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	var info struct {
		Name              string `json:"name"`
		Version           string `json:"version"`
		Go                string `json:"go"`
		CompanionProtocol int    `json:"companion_protocol"`
	}
	if err := json.Unmarshal(out.Bytes(), &info); err != nil || info.Name != "trace-brain" || info.Version != "0.0.1" || info.Go == "" || info.CompanionProtocol != 1 {
		t.Fatalf("version --json %q: %+v %v", out.String(), info, err)
	}
}
