package store

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
)

// OpenReadOnly opens an existing index and verifies that this build can read
// its schema. A caller's deadline applies to the schema check as well as reads.
func OpenReadOnly(ctx context.Context, databasePath string) (*sql.DB, error) {
	path, err := filepath.Abs(databasePath)
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err != nil {
		return nil, fmt.Errorf("memory index is missing; run refresh or remember first: %w", err)
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=ro&_pragma=busy_timeout(2000)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if err := CheckReadableSchema(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}
