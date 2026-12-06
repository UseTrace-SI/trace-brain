package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCompanionContract checks every trace-brain invocation the Trace CLI
// makes (testdata/companion-contract.json): the command exists, every flag
// parses, --help works, and the invocations that need no Trace history run.
func TestCompanionContract(t *testing.T) {
	t.Setenv("TRACE_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	data, err := os.ReadFile("testdata/companion-contract.json")
	if err != nil {
		t.Fatal(err)
	}
	var contract struct {
		Invocations []struct {
			Source string   `json:"source"`
			Args   []string `json:"args"`
			Run    bool     `json:"run"`
			JSON   bool     `json:"json"`
		} `json:"invocations"`
	}
	if err := json.Unmarshal(data, &contract); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	replace := map[string]string{
		"DB":       filepath.Join(dir, ".trace", "brain", "memory.db"),
		"TRACE_DB": filepath.Join(dir, ".trace", "trace.db"),
		"GRAPH_DB": filepath.Join(dir, ".trace", "graph", "graph.db"),
		"TIME":     time.Now().UTC().Format(time.RFC3339Nano),
	}
	for _, invocation := range contract.Invocations {
		args := make([]string, len(invocation.Args))
		for i, arg := range invocation.Args {
			if value, ok := replace[arg]; ok {
				arg = value
			}
			args[i] = arg
		}
		name := invocation.Source + ": " + strings.Join(invocation.Args, " ")
		root := newRoot()
		cmd, rest, err := root.Find(args)
		if err != nil || cmd == root {
			t.Errorf("%s: no such command: %v", name, err)
			continue
		}
		if err := cmd.ParseFlags(rest); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if err := cmd.ValidateArgs(cmd.Flags().Args()); err != nil {
			t.Errorf("%s: arguments rejected: %v", name, err)
			continue
		}
		var help bytes.Buffer
		root = newRoot()
		root.SetOut(&help)
		root.SetErr(&help)
		root.SetArgs(append(append([]string{}, args...), "--help"))
		if err := root.Execute(); err != nil || !strings.Contains(help.String(), "Usage:") {
			t.Errorf("%s --help: %v %q", name, err, help.String())
		}
		if !invocation.Run {
			continue
		}
		var out, stderr bytes.Buffer
		root = newRoot()
		root.SetOut(&out)
		root.SetErr(&stderr)
		root.SetArgs(args)
		if err := root.Execute(); err != nil {
			t.Errorf("%s: %v (%s)", name, err, &stderr)
			continue
		}
		if invocation.JSON && !json.Valid(out.Bytes()) {
			t.Errorf("%s: output is not JSON: %q", name, out.String())
		}
	}
}
