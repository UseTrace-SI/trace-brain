package store

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"

	"github.com/UseTrace-SI/trace-brain/internal/platform"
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
	db, err := sql.Open("sqlite", platform.FileURI(path, "mode=ro&_pragma=busy_timeout(2000)"))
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
