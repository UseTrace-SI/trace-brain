package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/UseTrace-SI/trace-brain/internal/redact"
)

type Pattern struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"`
	Pattern   string `json:"pattern"`
	Count     int    `json:"count"`
	Example   string `json:"example,omitempty"`
	CreatedAt int64  `json:"created_at"`
}

func ReplacePatterns(ctx context.Context, db *sql.DB, patterns []Pattern) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM patterns"); err != nil {
		return err
	}
	now := time.Now().UnixMilli()
	red := redact.Redactor{}
	for i := range patterns {
		if patterns[i].ID == "" {
			patterns[i].ID = fmt.Sprintf("pat-%d-%d", now, i)
		}
		if patterns[i].CreatedAt == 0 {
			patterns[i].CreatedAt = now
		}
		patterns[i].Pattern = red.Text(patterns[i].Pattern)
		patterns[i].Example = red.Text(patterns[i].Example)
		if _, err := tx.ExecContext(ctx, "INSERT INTO patterns(id,kind,pattern,count,example,created_at) VALUES(?,?,?,?,?,?)",
			patterns[i].ID, patterns[i].Kind, patterns[i].Pattern, patterns[i].Count, patterns[i].Example, patterns[i].CreatedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func ListPatterns(ctx context.Context, db *sql.DB) ([]Pattern, error) {
	rows, err := db.QueryContext(ctx, "SELECT id,kind,pattern,count,COALESCE(example,''),created_at FROM patterns ORDER BY count DESC,kind ASC,pattern ASC,id ASC")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Pattern{}
	red := redact.Redactor{}
	for rows.Next() {
		var p Pattern
		if err := rows.Scan(&p.ID, &p.Kind, &p.Pattern, &p.Count, &p.Example, &p.CreatedAt); err != nil {
			return nil, err
		}
		p.Pattern = red.Text(p.Pattern)
		p.Example = red.Text(p.Example)
		out = append(out, p)
	}
	return out, rows.Err()
}
