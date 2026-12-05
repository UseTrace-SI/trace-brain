package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/store"
)

func TestPatternsRedactsSecretsAndTruncatesUTF8(t *testing.T) {
	dir := t.TempDir()
	traceDB := filepath.Join(dir, "trace.db")
	src, err := sql.Open("sqlite", traceDB)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Exec(`CREATE TABLE turns (id TEXT PRIMARY KEY, prompt TEXT, tool_calls TEXT)`); err != nil {
		t.Fatal(err)
	}
	secretPrompt := strings.Repeat("é", 195) + " <private>top-secret</private> ghp_1234567890abcdefghij1234567890"
	for i, id := range []string{"t1", "t2"} {
		_ = i
		if _, err := src.Exec(`INSERT INTO turns(id, prompt, tool_calls) VALUES(?,?,?)`, id, secretPrompt, `[{"name":"read"}]`); err != nil {
			t.Fatal(err)
		}
	}
	src.Close()

	memDB := filepath.Join(dir, "memory.db")
	cmd := newRoot()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--db", memDB, "patterns", "--trace-db", traceDB, "--min", "2", "--json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("patterns failed: %v", err)
	}
	raw := out.String()
	if strings.Contains(raw, "top-secret") || strings.Contains(raw, "ghp_1234567890abcdefghij1234567890") {
		t.Fatalf("secret leaked in patterns output: %s", raw)
	}
	var got []store.Pattern
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, p := range got {
		if !utf8.ValidString(p.Example) || !utf8.ValidString(p.Pattern) {
			t.Fatalf("invalid UTF-8 in pattern: %+v", p)
		}
	}
	db, err := store.Open(memDB)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	listed, err := store.ListPatterns(context.Background(), db)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range listed {
		if strings.Contains(p.Pattern, "top-secret") || strings.Contains(p.Example, "top-secret") {
			t.Fatalf("secret persisted in patterns table: %+v", p)
		}
	}
}
