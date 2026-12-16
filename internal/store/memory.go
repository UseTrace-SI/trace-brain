package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/embed"
	"github.com/UseTrace-SI/trace-brain/internal/redact"
)

const (
	maxMemoryContentBytes = 65536
	maxMemoryScopeBytes   = 1024
)

// redactMemoryText enforces the size budget after redaction. Redaction markers
// expand the serialized bytes, so a raw payload that fits can overflow once a
// secret is replaced. Oversized redacted text would be silently truncated by
// Get/History (substr) and rejected downstream by fact evidence, embedding and
// semantic cache checks. This mirrors factText in facts.go.
func redactMemoryText(content, scope string) (string, string, error) {
	if strings.TrimSpace(content) == "" || len(content) > maxMemoryContentBytes || len(scope) > maxMemoryScopeBytes {
		return "", "", fmt.Errorf("memory must contain 1–65536 bytes and scope at most 1024 bytes")
	}
	r := redact.Redactor{}
	content, scope = r.Text(content), r.Text(scope)
	if len(content) > maxMemoryContentBytes || len(scope) > maxMemoryScopeBytes || !utf8.ValidString(content) || !utf8.ValidString(scope) {
		return "", "", fmt.Errorf("redacted memory exceeds the 64 KiB content or 1 KiB scope budget")
	}
	return content, scope, nil
}

// RedactImportedContent applies the same content policy to memories assembled
// outside Remember (session/turn and agent-extraction imports). Those paths
// build their own INSERT and would otherwise bypass the size budget that
// reads (substr), embeddings, fact evidence and semantic caching rely on.
func RedactImportedContent(content string) (string, error) {
	if strings.TrimSpace(content) == "" || len(content) > maxMemoryContentBytes {
		return "", fmt.Errorf("imported memory must contain 1–65536 bytes")
	}
	content = (redact.Redactor{}).Text(content)
	if len(content) > maxMemoryContentBytes || !utf8.ValidString(content) {
		return "", fmt.Errorf("redacted imported memory exceeds the 64 KiB content budget")
	}
	return content, nil
}

// importOmissionReserve bounds the omission notice inserted by
// BoundImportedContent; the notice itself is always shorter.
const importOmissionReserve = 128

// importRawWindow bounds the raw text redacted from each end of an oversized
// import. It is far larger than the parts kept, so any secret overlapping the
// kept text lies wholly inside a window and is redacted before the final cut.
const importRawWindow = 256 << 10

// importBoundaryOverlap is the minimum redacted margin that must survive
// between the final kept head/tail slice and the raw window cut point before
// BoundImportedContent will trust the windowed fast path instead of falling
// back to full-text redaction.
const importBoundaryOverlap = 16 << 10

// pemPrivateKeyPattern mirrors redact's private-key rule so BoundImportedContent
// can detect PEM private keys crossing a raw window cut and fall back to
// full-text redaction.
var pemPrivateKeyPattern = regexp.MustCompile(`(?s)(-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----(?:[^-]|-{1,4}[^-])*(?:-----END (?:[A-Z0-9 ]+ )?PRIVATE KEY-----|-{1,4}$)?|-----BEGIN PGP PRIVATE KEY BLOCK-----(?:[^-]|-{1,4}[^-])*(?:-----END PGP PRIVATE KEY BLOCK-----|-{1,4}$)?)`)

// BoundImportedContent prepares Trace history text for a derived memory. Trace
// appends every assistant response, thought and output to a turn without a
// size limit, so rejecting an oversized turn (or one with invalid UTF-8) would
// fail every later import of the same history. Instead the complete text is
// redacted first, so a cut can never split a secret into an unrecognised
// fragment, and an oversized result keeps its beginning (the prompt) and its
// end (the latest outcome) around an explicit omission notice. Cuts never fall
// inside a redaction marker or a UTF-8 sequence, and the stored text remains a
// redaction fixed point.
func BoundImportedContent(content string) (string, error) {
	content = strings.ToValidUTF8(content, "�")
	if strings.TrimSpace(content) == "" {
		return "", fmt.Errorf("imported memory must not be empty")
	}
	r := redact.Redactor{}
	// Redaction is linear but still runs on every refresh to fingerprint each
	// turn, so only bounded windows of a very large turn are redacted when it
	// is provably safe: no PEM private key crosses either cut, <private> spans
	// are closed/re-opened across cuts, and redacting each window leaves a wide
	// margin containing a complete discarded line between the cut boundary and
	// the kept head/tail cap. Otherwise fall back to redacting the full text.
	if len(content) > 2*importRawWindow {
		head := cutAtLine(content, importRawWindow, false)
		tail := cutAtLine(content, len(content)-importRawWindow, true)
		if !pemCrossesCut(content, head, tail) {
			headPart, tailPart, omitted := windowImportedContentParts(content, head, tail)
			redactedHead := r.Text(headPart)
			redactedTail := r.Text(tailPart)
			available := maxMemoryContentBytes - importOmissionReserve
			headKeepCap := available * 3 / 4
			tailKeepCap := available - headKeepCap
			if len(redactedHead) >= headKeepCap+importBoundaryOverlap &&
				len(redactedTail) >= tailKeepCap+importBoundaryOverlap &&
				hasCompleteDiscardedLine(redactedHead[headKeepCap:]) &&
				hasCompleteDiscardedLine(redactedTail[:len(redactedTail)-tailKeepCap-64]) {
				budget := maxMemoryContentBytes
				for attempt := 0; attempt < 4 && budget > importOmissionReserve; attempt++ {
					bounded := r.Text(omitMiddleParts(redactedHead, redactedTail, budget, omitted))
					if len(bounded) <= maxMemoryContentBytes {
						return bounded, nil
					}
					budget -= len(bounded) - maxMemoryContentBytes + importOmissionReserve
				}
				return "", fmt.Errorf("imported memory could not be bounded to the 64 KiB content budget")
			}
		}
	}
	redacted := r.Text(content)
	if len(redacted) <= maxMemoryContentBytes {
		return redacted, nil
	}
	budget := maxMemoryContentBytes
	for attempt := 0; attempt < 4 && budget > importOmissionReserve; attempt++ {
		bounded := r.Text(omitMiddle(redacted, budget, 0))
		if len(bounded) <= maxMemoryContentBytes {
			return bounded, nil
		}
		budget -= len(bounded) - maxMemoryContentBytes + importOmissionReserve
	}
	return "", fmt.Errorf("imported memory could not be bounded to the 64 KiB content budget")
}

// omitMiddleParts keeps about three quarters of budget from headText and the
// rest from tailText, joined by a notice naming the total omitted byte count
// (including alreadyOmitted raw bytes dropped before redaction).
func omitMiddleParts(headText, tailText string, budget, alreadyOmitted int) string {
	available := budget - importOmissionReserve
	headKeep := available * 3 / 4
	tailKeep := available - headKeep
	headEnd := cutBefore(headText, headKeep)
	tailStart := cutAfter(tailText, len(tailText)-tailKeep)
	dropped := (len(headText) - headEnd) + tailStart + alreadyOmitted
	return headText[:headEnd] + fmt.Sprintf("\n[trace-brain: %d bytes omitted to fit the 64 KiB memory budget]\n", dropped) + tailText[tailStart:]
}

// omitMiddle keeps about three quarters of budget from the start of text and
// the rest from its end, joined by a notice naming the omitted byte count
// (including alreadyOmitted bytes dropped before redaction).
func omitMiddle(text string, budget, alreadyOmitted int) string {
	available := budget - importOmissionReserve
	head := cutBefore(text, available*3/4)
	tail := cutAfter(text, len(text)-(available-available*3/4))
	if tail < head {
		tail = head
	}
	return text[:head] + fmt.Sprintf("\n[trace-brain: %d bytes omitted to fit the 64 KiB memory budget]\n", tail-head+alreadyOmitted) + text[tail:]
}

// pemCrossesCut reports whether any PEM private key block in content straddles
// either the head or tail window cut boundary.
func pemCrossesCut(content string, head, tail int) bool {
	if !strings.Contains(content, "PRIVATE KEY-----") && !strings.Contains(content, "PGP PRIVATE KEY BLOCK-----") {
		return false
	}
	for _, loc := range pemPrivateKeyPattern.FindAllStringIndex(content, -1) {
		if (loc[0] < head && loc[1] > head) || (loc[0] < tail && loc[1] > tail) {
			return true
		}
	}
	return false
}

// hasCompleteDiscardedLine reports whether s contains at least one line with an
// ASCII alphanumeric byte bounded by '\n' on both sides, ensuring single-line
// credentials, multi-line header assignments, and 30-byte entropy context
// windows cannot bridge from a raw window cut into the kept slice.
func hasCompleteDiscardedLine(s string) bool {
	first := strings.IndexByte(s, '\n')
	if first < 0 {
		return false
	}
	sawWord := false
	for i := first + 1; i < len(s); i++ {
		c := s[i]
		if c == '\n' {
			if sawWord {
				return true
			}
			continue
		}
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
			sawWord = true
		}
	}
	return false
}

const (
	privateOpenTag  = "<private>"
	privateCloseTag = "</private>"
)

// windowImportedContentParts returns up to importRawWindow bytes from each end
// of an oversized import while preserving <private>...</private> redaction for
// spans that start in head, end in tail, or straddle either cut offset
// (including split tag names).
func windowImportedContentParts(content string, head, tail int) (string, string, int) {
	omitted := tail - head
	if !strings.Contains(content, "</") {
		return content[:head], content[tail:], omitted
	}
	type span struct {
		s, e  int
		valid bool
	}
	var headSpan, tailSpan span
	for pos := 0; pos < len(content); {
		s := indexTagFold(content, pos, privateOpenTag)
		if s < 0 || s >= tail {
			break
		}
		c := indexTagFold(content, s+len(privateOpenTag), privateCloseTag)
		if c < 0 {
			break
		}
		e := c + len(privateCloseTag)
		if e <= head {
			pos = e
			continue
		}
		if s < head && e > head {
			headSpan = span{s: s, e: e, valid: true}
			if e > tail {
				tailSpan = headSpan
				break
			}
		} else if s < tail && e > tail {
			tailSpan = span{s: s, e: e, valid: true}
			break
		}
		pos = e
	}
	headPart := content[:head]
	if headSpan.valid {
		payload := ""
		if headSpan.s+len(privateOpenTag) < head {
			payload = content[headSpan.s+len(privateOpenTag) : head]
		}
		headPart = content[:headSpan.s] + privateOpenTag + payload + privateCloseTag
	}
	tailPart := content[tail:]
	if tailSpan.valid {
		payload := ""
		if tailSpan.e-len(privateCloseTag) > tail {
			payload = content[tail : tailSpan.e-len(privateCloseTag)]
		}
		tailPart = privateOpenTag + payload + privateCloseTag + content[tailSpan.e:]
	}
	return headPart, tailPart, omitted
}

// indexTagFold returns the byte offset of the first ASCII case-insensitive
// occurrence of lowerTag (which must start with '<' and be lowercase ASCII) at
// or after from, or -1 if absent.
func indexTagFold(s string, from int, lowerTag string) int {
	n := len(lowerTag)
	for from <= len(s)-n {
		i := strings.IndexByte(s[from:], '<')
		if i < 0 {
			return -1
		}
		pos := from + i
		if pos+n > len(s) {
			return -1
		}
		match := true
		for j := 1; j < n; j++ {
			c := s[pos+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lowerTag[j] {
				match = false
				break
			}
		}
		if match {
			return pos
		}
		from = pos + 1
	}
	return -1
}

// cutAtLine moves offset n to a nearby line start (forward when after is set,
// backward otherwise), falling back to nearby ASCII whitespace and then a rune
// boundary so tokens are not split unnecessarily at window edges.
func cutAtLine(text string, n int, after bool) int {
	if after {
		if i := strings.IndexByte(text[n:min(len(text), n+4096)], '\n'); i >= 0 {
			return n + i + 1
		}
		if i := strings.IndexAny(text[n:min(len(text), n+4096)], " \t\r"); i >= 0 {
			return n + i + 1
		}
		for n < len(text) && !utf8.RuneStart(text[n]) {
			n++
		}
		return n
	}
	if i := strings.LastIndexByte(text[max(0, n-4096):n], '\n'); i >= 0 {
		return max(0, n-4096) + i + 1
	}
	if i := strings.LastIndexAny(text[max(0, n-4096):n], " \t\r"); i >= 0 {
		return max(0, n-4096) + i + 1
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return n
}

const (
	redactionMarkerLead  = "⟨"
	redactionMarkerOpen  = "⟨redacted:"
	redactionMarkerClose = "⟩"
)

// enclosingMarkerStart returns the start byte offset of a redaction marker that
// strictly spans byte offset n (start < n, not closed before n), or -1.
// Inspecting text[start:] catches cuts inside the 12-byte "⟨redacted:" prefix.
func enclosingMarkerStart(text string, n int) int {
	if n <= 0 || n >= len(text) {
		return -1
	}
	window := max(0, n-64)
	rel := strings.LastIndex(text[window:n], redactionMarkerLead)
	if rel < 0 {
		return -1
	}
	start := window + rel
	if !strings.HasPrefix(text[start:], redactionMarkerOpen) {
		return -1
	}
	if strings.Contains(text[start:n], redactionMarkerClose) {
		return -1
	}
	return start
}

// cutBefore returns an end offset at or before n that is a rune boundary and
// not inside a redaction marker.
func cutBefore(text string, n int) int {
	if n >= len(text) {
		return len(text)
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	if start := enclosingMarkerStart(text, n); start >= 0 {
		n = start
	}
	return n
}

// cutAfter returns a start offset at or after n that is a rune boundary and
// not inside a redaction marker.
func cutAfter(text string, n int) int {
	if n <= 0 {
		return 0
	}
	for n < len(text) && !utf8.RuneStart(text[n]) {
		n++
	}
	if start := enclosingMarkerStart(text, n); start >= 0 {
		if end := strings.Index(text[n:], redactionMarkerClose); end >= 0 {
			n += end + len(redactionMarkerClose)
		}
	}
	return n
}

// NewMemoryID allocates a collision-resistant memory ID from crypto/rand,
// checking the database and retrying so an existing ID is never reused. Time
// stamps alone can collide within one nanosecond across concurrent writers.
func NewMemoryID(ctx context.Context, db *sql.DB) (string, error) {
	return newMemoryID(ctx, db)
}

// newMemoryID is NewMemoryID over any queryer, so a write transaction can
// allocate an ID without opening a second connection.
func newMemoryID(ctx context.Context, q queryer) (string, error) {
	for attempt := 0; attempt < 5; attempt++ {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			continue
		}
		id := "mem-" + hex.EncodeToString(random[:])
		var exists int
		err := q.QueryRowContext(ctx, "SELECT 1 FROM memories WHERE id=?", id).Scan(&exists)
		if err == sql.ErrNoRows {
			return id, nil
		}
		if err != nil {
			return "", err
		}
	}
	return "", fmt.Errorf("could not allocate a unique memory ID")
}

func Remember(ctx context.Context, db *sql.DB, id, scope, content, source string, at int64) error {
	var err error
	if content, scope, err = redactMemoryText(content, scope); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := rememberTx(ctx, tx, id, scope, content, source, "", "", at); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	DispatchEvent(ctx, db, "memory.added", map[string]any{"id": id, "scope": scope, "content": content, "source": source, "created_at": at})
	return nil
}

// rememberTx stores one redacted note with its revision and hashed-word vector.
// It is the single write path for notes, whether they are saved directly or
// created by a reviewed consolidation. sessionID and turnID keep provenance for
// distilled notes; imported memories set them through their own import path.
func rememberTx(ctx context.Context, tx *sql.Tx, id, scope, content, source, sessionID, turnID string, at int64) error {
	var session, turn any
	if sessionID != "" {
		session = sessionID
	}
	if turnID != "" {
		turn = turnID
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO memories(id,scope,content,source,session_id,turn_id,created_at,updated_at,content_hash) VALUES(?,?,?,?,?,?,?,?,?)", id, scope, content, source, session, turn, at, at, redact.Fingerprint(content)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO embeddings(memory_id,dim,vector) VALUES(?,?,?)", id, embed.Dim, embed.Encode(embed.Embed(content))); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO memory_revisions(memory_id,revision,scope,content,recorded_at) VALUES(?,1,?,?,?)", id, scope, content, at); err != nil {
		return err
	}
	return nil
}
