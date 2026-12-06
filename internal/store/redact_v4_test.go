package store

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-brain/internal/redact"
)

// A database written before redact-v4 can hold the password of a URL with an
// empty user name. Opening it re-redacts the row, its revisions and its
// keyword index, and records fingerprints for the new algorithm.
func TestSchema8ReRedactsEmptyUserNameURLs(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "memory.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	const leaked = "redis://:pw4redis9@cache.example.invalid:6379"
	for _, statement := range []string{
		"INSERT INTO memories(id,scope,content,source,created_at,updated_at,content_hash) VALUES('m1','project','cache at " + leaked + "','manual',1,1,'stale')",
		"INSERT INTO memories(id,scope,content,source,created_at,updated_at,content_hash) VALUES('m2','project','ordinary note','manual',1,1,'stale')",
		"INSERT INTO memory_revisions(memory_id,revision,scope,content,recorded_at) VALUES('m1',1,'project','cache at " + leaked + "',1)",
		"INSERT INTO embeddings(memory_id,dim,vector) VALUES('m1',1,x'00')",
		"PRAGMA user_version=7",
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	var log bytes.Buffer
	original := MigrationLog
	MigrationLog = &log
	defer func() { MigrationLog = original }()
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var content, revision, hash, other string
	if err := db.QueryRow("SELECT content,content_hash FROM memories WHERE id='m1'").Scan(&content, &hash); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT content FROM memory_revisions WHERE memory_id='m1'").Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(content, "pw4redis9") || strings.Contains(revision, "pw4redis9") || !strings.Contains(content, "⟨redacted:url-password:") {
		t.Fatalf("password kept at rest: %q / %q", content, revision)
	}
	if hash != redact.Fingerprint(content) {
		t.Fatalf("fingerprint not recomputed: %q", hash)
	}
	if err := db.QueryRow("SELECT content_hash FROM memories WHERE id='m2'").Scan(&other); err != nil || other != redact.Fingerprint("ordinary note") {
		t.Fatalf("unchanged memory fingerprint %q %v", other, err)
	}
	var indexed int
	if err := db.QueryRow("SELECT count(*) FROM memory_fts WHERE memory_fts MATCH 'pw4redis9'").Scan(&indexed); err != nil || indexed != 0 {
		t.Fatalf("keyword index still holds the password: %d %v", indexed, err)
	}
	var dim int
	if err := db.QueryRow("SELECT dim FROM embeddings WHERE memory_id='m1'").Scan(&dim); err != nil || dim == 1 {
		t.Fatalf("embedding not refreshed: %d %v", dim, err)
	}
	if !strings.Contains(log.String(), "re-redacted 1 stored memories") {
		t.Fatalf("migration log %q", log.String())
	}
	results, err := Search(ctx, db, SearchOpts{Query: "pw4redis9", Limit: 5})
	if err != nil || len(results) != 0 {
		t.Fatalf("search still finds the password: %v %v", results, err)
	}
}
