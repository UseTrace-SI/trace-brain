package store

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/UseTrace-SI/trace-brain/internal/extract"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
)

const (
	// MaxDistillPerSession bounds lessons one session scan may queue.
	MaxDistillPerSession = 8
	// maxDistillSessions and maxDistillTurns bound one scan's work.
	maxDistillSessions = 100
	maxDistillTurns    = 500
	// maxDistillEvidence bounds the source turns kept per lesson.
	maxDistillEvidence = 16
)

// DistillScan reports what one deterministic session distillation read and
// queued.
type DistillScan struct {
	Sessions      int  `json:"sessions"`
	Turns         int  `json:"turns"`
	Candidates    int  `json:"candidates"`
	Queued        int  `json:"queued"`
	AlreadyQueued int  `json:"already_queued"`
	Truncated     bool `json:"truncated"`
}

// distillablePredicate keeps decision- and constraint-like claims. Code
// references are already covered by facts and are not lessons.
func distillablePredicate(predicate string) bool {
	switch predicate {
	case extract.Uses, extract.StoppedUsing, extract.Replaces, extract.DependsOn,
		extract.DroppedDependency, extract.Policy, extract.Prefers:
		return true
	}
	return false
}

type distillMeta struct {
	memoryID, turnID string
	validFrom        int64
}

// ScanSessionDistillation promotes surviving lessons from imported session
// turns into pending proposals. The deterministic rules run per turn and the
// cross-turn resolver keeps only the final statement of a decision, so a noisy
// session contributes nothing and a session that reverses a decision yields
// only its last decision. No model is called.
func ScanSessionDistillation(ctx context.Context, db *sql.DB, session string, limit int, at int64) (DistillScan, error) {
	report := DistillScan{}
	if at < 0 || limit < 1 || limit > MaxConsolidationScan || len(session) > 256 {
		return report, fmt.Errorf("invalid distillation session, limit or time")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return report, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT session_id FROM memories
WHERE source='trace-import' AND COALESCE(turn_id,'')<>'' AND COALESCE(session_id,'')<>'' AND (?='' OR session_id=?)
ORDER BY session_id LIMIT ?`, session, session, maxDistillSessions+1)
	if err != nil {
		return report, err
	}
	sessions := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return report, err
		}
		if len(sessions) == maxDistillSessions {
			report.Truncated = true
			continue
		}
		sessions = append(sessions, id)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return report, err
	}
	for _, sessionID := range sessions {
		if report.Queued+report.AlreadyQueued >= limit {
			report.Truncated = true
			break
		}
		report.Sessions++
		queued, existing, turns, truncated, err := distillSession(ctx, tx, sessionID, limit-report.Queued-report.AlreadyQueued, at)
		if err != nil {
			return report, err
		}
		report.Queued += queued
		report.AlreadyQueued += existing
		report.Candidates += queued + existing
		report.Turns += turns
		report.Truncated = report.Truncated || truncated
	}
	if err := tx.Commit(); err != nil {
		return report, err
	}
	return report, nil
}

func distillSession(ctx context.Context, tx *sql.Tx, session string, budget int, at int64) (queued, existing, turns int, truncated bool, err error) {
	rows, err := tx.QueryContext(ctx, `SELECT m.id,m.turn_id,substr(m.content,1,65537),
COALESCE((SELECT t.source_at FROM memory_source_times t WHERE t.memory_id=m.id),m.created_at),m.scope
FROM memories m WHERE m.source='trace-import' AND m.session_id=? AND COALESCE(m.turn_id,'')<>''
ORDER BY COALESCE((SELECT t.source_at FROM memory_source_times t WHERE t.memory_id=m.id),m.created_at),m.id LIMIT ?`, session, maxDistillTurns+1)
	if err != nil {
		return 0, 0, 0, false, err
	}
	type turnMemory struct {
		id, turnID, content, scope string
		validFrom                  int64
	}
	memories := []turnMemory{}
	redactor := redact.Redactor{}
	for rows.Next() {
		var m turnMemory
		if err := rows.Scan(&m.id, &m.turnID, &m.content, &m.validFrom, &m.scope); err != nil {
			rows.Close()
			return 0, 0, 0, false, err
		}
		if len(memories) == maxDistillTurns {
			truncated = true
			continue
		}
		m.content = redactor.Text(m.content)
		memories = append(memories, m)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return 0, 0, 0, false, err
	}
	turns = len(memories)
	claims := []extract.Claim{}
	meta := []distillMeta{}
	for _, memory := range memories {
		for _, claim := range extract.Rules(extract.Input{Text: memory.content, TurnFormat: true}) {
			if !distillablePredicate(claim.Predicate) {
				continue
			}
			claims = append(claims, claim)
			meta = append(meta, distillMeta{memoryID: memory.id, turnID: memory.turnID, validFrom: memory.validFrom})
		}
	}
	for _, lesson := range extract.Lessons(claims) {
		if queued+existing >= budget || queued+existing >= MaxDistillPerSession {
			return queued, existing, turns, true, nil
		}
		occurrences := lesson.Occurrences
		last := meta[occurrences[len(occurrences)-1]]
		memoryIDs, turnIDs := []string{}, []string{}
		for _, index := range occurrences {
			memoryIDs = append(memoryIDs, meta[index].memoryID)
			turnIDs = append(turnIDs, meta[index].turnID)
		}
		memoryIDs, turnIDs = uniqueStrings(memoryIDs), uniqueStrings(turnIDs)
		if len(memoryIDs) > maxDistillEvidence {
			memoryIDs = memoryIDs[:maxDistillEvidence]
		}
		if len(turnIDs) > maxDistillEvidence {
			turnIDs = turnIDs[:maxDistillEvidence]
		}
		claim := lesson.Claim
		summary := fmt.Sprintf("lesson from session %s: %s (\"%s\")", consolidationSnippet(session),
			consolidationSnippet(claim.Subject+" "+claim.Predicate+" "+claim.Object), consolidationSnippet(claim.Quote))
		key := "distill\x00" + factHash(session+"\x00"+claim.Subject+"\x00"+claim.Predicate+"\x00"+claim.Object)
		added, err := queueConsolidation(ctx, tx, ConsolidationDistill, key, summary, ConsolidationPayload{
			Scope: "project", Note: claim.Quote, Claim: &claim, SessionID: session,
			TurnIDs: turnIDs, MemoryIDs: memoryIDs, ValidFrom: last.validFrom,
		}, at)
		if err != nil {
			return queued, existing, turns, false, err
		}
		if added {
			queued++
		} else {
			existing++
		}
	}
	return queued, existing, turns, truncated, nil
}
