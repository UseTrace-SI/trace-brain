package store

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/UseTrace-SI/trace-brain/internal/redact"
)

func TestRegressionMemoryIDsAreRandomAndUnique(t *testing.T) {
	db, err := Open(t.TempDir() + "/m.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	pattern := regexp.MustCompile(`^mem-[a-f0-9]{32}$`)
	seen := map[string]bool{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 64; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, err := NewMemoryID(context.Background(), db)
			if err != nil {
				errs <- err
				return
			}
			mu.Lock()
			defer mu.Unlock()
			if !pattern.MatchString(id) {
				errs <- fmt.Errorf("unexpected memory ID shape: %q", id)
			}
			if seen[id] {
				errs <- fmt.Errorf("duplicate memory ID: %q", id)
			}
			seen[id] = true
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestLiteralSearchAndAtomicRemember(t *testing.T) {
	db, err := Open(t.TempDir() + "/m.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = Remember(context.Background(), db, "m", "project", "fix auth-token refresh 中文", "manual", 1); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"auth-token", `auth "token"`, "中文", "", "!!!"} {
		if _, err := Search(context.Background(), db, SearchOpts{Query: text}); err != nil {
			t.Fatalf("query %q: %v", text, err)
		}
	}
	if _, err = db.Exec("CREATE TRIGGER reject_vector BEFORE INSERT ON embeddings BEGIN SELECT RAISE(ABORT,'injected'); END"); err != nil {
		t.Fatal(err)
	}
	if err = Remember(context.Background(), db, "bad", "project", "must roll back", "mcp", 2); err == nil {
		t.Fatal("embedding failure accepted")
	}
	var n int
	if err = db.QueryRow("SELECT count(*) FROM memories WHERE id='bad'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("partial memory persisted: %d %v", n, err)
	}
}

// Redaction markers expand the serialized bytes. A raw payload that fits the
// budget must still be rejected once redaction pushes it past the limit, or
// readers (substr), fact evidence and semantic caches see truncated text.
func TestRegressionRememberRejectsOversizeAfterRedaction(t *testing.T) {
	db, err := Open(t.TempDir() + "/m.db")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	r := redact.Redactor{}
	secret := "ghp_abcdefghijklmnopqrst" // 24 bytes, expands to a 36-byte marker
	content := strings.Repeat("a", 65536-len(secret)-1) + " " + secret
	scope := strings.Repeat("s", 1024-len(secret)-1) + " " + secret
	if len(content) != 65536 || len(scope) != 1024 || len(r.Text(content)) <= 65536 || len(r.Text(scope)) <= 1024 {
		t.Fatalf("invalid fixture: content=%d/%d scope=%d/%d", len(content), len(r.Text(content)), len(scope), len(r.Text(scope)))
	}
	if err := Remember(context.Background(), db, "oversize-content", "project", content, "manual", 1); err == nil {
		t.Fatal("accepted content that exceeds the budget after redaction")
	}
	if err := Remember(context.Background(), db, "oversize-scope", scope, "content", "manual", 2); err == nil {
		t.Fatal("accepted scope that exceeds the budget after redaction")
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM memories").Scan(&n); err != nil || n != 0 {
		t.Fatalf("oversized memory persisted: %d %v", n, err)
	}
}

// Oversized or malformed Trace history used to be rejected, which failed the
// whole import and every later refresh of that history. It must instead be
// bounded explicitly: redaction runs before any cut, the prompt (head) and the
// latest outcome (tail) survive, and no cut splits UTF-8 or a redaction marker.
func TestRegressionBoundImportedContentKeepsHeadTailAndRedactsBeforeCutting(t *testing.T) {
	r := redact.Redactor{}
	token := "ghp_" + strings.Repeat("Zx9", 12)
	nearCut := strings.Repeat("é", 24000) + " " + token + " " + strings.Repeat("ü", 30000) + " FINAL-OUTCOME"
	markers := strings.Repeat(token+" ", 3000) + "END"
	for _, tc := range []struct {
		name, input    string
		wantBounded    bool
		mustContain    []string
		mustNotContain []string
	}{
		{"small text is only redacted", "Turn t: deploy with " + token, false, []string{"Turn t: deploy with ⟨redacted:github-token:"}, []string{token}},
		{"invalid UTF-8 is normalized", "bad \xff\xfe bytes", false, []string{"bad \uFFFD bytes"}, nil},
		{"secret near the cut is redacted before cutting", "PROMPT-HEAD " + nearCut, true, []string{"PROMPT-HEAD", "FINAL-OUTCOME", "bytes omitted to fit the 64 KiB memory budget"}, []string{token, "ghp_Zx9"}},
		{"markers are never split", markers, true, []string{"END"}, []string{"ghp_"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := BoundImportedContent(tc.input)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) > maxMemoryContentBytes || !utf8.ValidString(got) {
				t.Fatalf("unbounded or invalid result: %d bytes, valid=%v", len(got), utf8.ValidString(got))
			}
			if bounded := strings.Contains(got, "bytes omitted"); bounded != tc.wantBounded {
				t.Fatalf("omission notice present=%v, want %v", bounded, tc.wantBounded)
			}
			for _, want := range tc.mustContain {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q", want)
				}
			}
			for _, unwanted := range tc.mustNotContain {
				if strings.Contains(got, unwanted) {
					t.Fatalf("leaked %q", unwanted)
				}
			}
			if r.Text(got) != got {
				t.Fatal("bounded text is not a redaction fixed point")
			}
			for _, fragment := range regexp.MustCompile(`⟨[^⟩]*$|^[^⟨]*⟩`).FindAllString(strings.ReplaceAll(got, "\n[trace-brain:", "⟦"), -1) {
				t.Fatalf("split redaction marker: %q", fragment)
			}
		})
	}
	if _, err := BoundImportedContent(" \n\t"); err == nil {
		t.Fatal("accepted empty imported text")
	}
}

// Bounding redacted the whole raw turn on every refresh, so one huge turn with
// many secrets made each refresh exceed Trace's one-minute limit. Only bounded
// windows of each end are redacted now, far larger than the kept text.
func TestBoundImportedContentRedactsOnlyBoundedWindowsOfHugeTurns(t *testing.T) {
	secret := "api value 7dF2aQ9mR4xT8vL1pN6cY3zB5kH0sW2u\n"
	huge := "PROMPT-HEAD\n" + strings.Repeat(secret, (20<<20)/len(secret)) + "FINAL-OUTCOME"
	start := time.Now()
	got, err := BoundImportedContent(huge)
	if err != nil {
		t.Fatal(err)
	}
	// The race detector slows this pure-Go work unpredictably, so the
	// absolute budget is enforced only by the ordinary (non-race) build.
	if elapsed := time.Since(start); !raceEnabled && elapsed > 10*time.Second {
		t.Fatalf("bounding a 20 MiB turn took %s", elapsed)
	}
	if len(got) > maxMemoryContentBytes || !strings.HasPrefix(got, "PROMPT-HEAD") || !strings.HasSuffix(got, "FINAL-OUTCOME") || strings.Contains(got, "7dF2aQ9mR4xT8vL1pN6cY3zB5kH0sW2u") {
		t.Fatalf("bounded huge turn: %d bytes, head/tail kept=%v/%v", len(got), strings.HasPrefix(got, "PROMPT-HEAD"), strings.HasSuffix(got, "FINAL-OUTCOME"))
	}
	var omitted int
	if _, err := fmt.Sscanf(got[strings.Index(got, "[trace-brain: "):], "[trace-brain: %d bytes omitted", &omitted); err != nil || omitted < len(huge)-2*maxMemoryContentBytes {
		t.Fatalf("omission notice understates the dropped bytes: %d of %d (%v)", omitted, len(huge), err)
	}
	if (redact.Redactor{}).Text(got) != got {
		t.Fatal("bounded text is not a redaction fixed point")
	}
}

func TestBoundImportedContentRedactsPrivateSpansAcrossWindowBoundaries(t *testing.T) {
	pad := strings.Repeat("ordinary filler line.\n", 15000) // ~330 KiB
	r := redact.Redactor{}
	cases := []struct {
		name           string
		input          string
		mustContain    []string
		mustNotContain []string
	}{
		{
			name:           "opens in head and closes in omitted middle",
			input:          "HEAD-KEEP\n<private>head-secret-alpha\n" + pad + "middle-secret</private>\n" + pad + "TAIL-KEEP",
			mustContain:    []string{"HEAD-KEEP", "TAIL-KEEP", "⟨redacted:private:"},
			mustNotContain: []string{"head-secret-alpha", "middle-secret", "<private>"},
		},
		{
			name:           "opens in omitted middle and closes in tail",
			input:          "HEAD-KEEP\n" + pad + "<private>middle-secret\n" + pad + "tail-secret-beta</private>\nTAIL-KEEP",
			mustContain:    []string{"HEAD-KEEP", "TAIL-KEEP", "⟨redacted:private:"},
			mustNotContain: []string{"middle-secret", "tail-secret-beta", "</private>"},
		},
		{
			name:           "spans head through middle to tail",
			input:          "HEAD-KEEP\n<PrIvAtE>head-secret-gamma\n" + pad + pad + "tail-secret-delta</PrIvAtE>\nTAIL-KEEP",
			mustContain:    []string{"HEAD-KEEP", "TAIL-KEEP", "⟨redacted:private:"},
			mustNotContain: []string{"head-secret-gamma", "tail-secret-delta", "<PrIvAtE>", "</PrIvAtE>"},
		},
		{
			name: "opening tag split across head cut boundary",
			// Place `<private>` straddling the exact importRawWindow byte without newlines nearby.
			input:          "HEAD-KEEP " + strings.Repeat("a", importRawWindow-10-4) + "<private>split-open-secret" + strings.Repeat("b", 400000) + "</private>\nTAIL-KEEP",
			mustContain:    []string{"HEAD-KEEP", "TAIL-KEEP"},
			mustNotContain: []string{"split-open-secret", "<pri"},
		},
		{
			name:           "closing tag split across tail cut boundary",
			input:          "HEAD-KEEP\n" + strings.Repeat("c", 400000) + "<private>split-close-secret</private>" + strings.Repeat("d", importRawWindow-15) + " TAIL-KEEP",
			mustContain:    []string{"HEAD-KEEP", "TAIL-KEEP"},
			mustNotContain: []string{"split-close-secret", "ivate>"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.input) <= 2*importRawWindow {
				t.Fatalf("test input too small (%d <= %d)", len(tc.input), 2*importRawWindow)
			}
			got, err := BoundImportedContent(tc.input)
			if err != nil {
				t.Fatalf("BoundImportedContent: %v", err)
			}
			if len(got) > maxMemoryContentBytes || !utf8.ValidString(got) {
				t.Fatalf("invalid bounded output: len=%d valid=%v", len(got), utf8.ValidString(got))
			}
			for _, want := range tc.mustContain {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q in bounded output", want)
				}
			}
			for _, leaked := range tc.mustNotContain {
				if strings.Contains(got, leaked) {
					t.Fatalf("leaked %q in bounded output", leaked)
				}
			}
			if r.Text(got) != got {
				t.Fatal("bounded output is not a redaction fixed point")
			}
		})
	}
}

func TestBoundImportedContentRedactsWindowBoundaryPEMAndTokens(t *testing.T) {
	r := redact.Redactor{}
	pemBodyLine := "MIIEpAIBAAKCAQEAt7x9QwErTyUiOpAsDfGhJkLzXcVbNm1234567890ABCD\n"
	pemSecret := "-----BEGIN RSA PRIVATE KEY-----\n" +
		strings.Repeat(pemBodyLine, 40) +
		"UNIQUE_PEM_TAIL_SECRET_LINE_9876543210ZYXWVUTSRQPONMLKJIHGFEDCBA\n" +
		"-----END RSA PRIVATE KEY-----\n"
	ghpToken := "ghp_BoundarySecretTokenAlphaBetaGamma0123456789"
	skToken := "sk-proj-BoundaryOpenAISecretKeyValue9876543210abcdef"
	bearerSecret := "BearerBoundaryTokenSecretXYZ9876543210"

	// Example A: PEM private key straddles the tail cut (BEGIN before tail,
	// body+END after tail), and a 245 KiB <private> block inside tail collapses
	// so the cut boundary would otherwise be pulled into the kept 16 KiB tail.
	exampleAHead := "HEAD-KEEP\n" + strings.Repeat("ordinary head line for padding.\n", 9000)
	// Place BEGIN before tail and UNIQUE_PEM_TAIL_SECRET_LINE after tail.
	// Tail starts at len(input) - importRawWindow (256 KiB from end).
	priv245K := "<private>" + strings.Repeat("p", 245<<10) + "</private>\n"
	tailAfterPEM := strings.Repeat("tail filler line.\n", 500) + priv245K + "TAIL-KEEP"
	// Compute exact filler so tail cut falls inside pemSecret.
	if len(tailAfterPEM) >= importRawWindow {
		t.Fatalf("invalid Example A fixture: tailAfterPEM=%d >= %d", len(tailAfterPEM), importRawWindow)
	}
	exampleA := exampleAHead + strings.Repeat("middle line.\n", 1000) + pemSecret + tailAfterPEM

	// Example B: 220 KiB <private> block in head collapses redactedHead to
	// ~36 KiB (< 48 KiB kept cap), while a split ghp_ token crosses head with
	// no newline/whitespace nearby so cutAtLine slices right through it.
	priv220K := "<private>" + strings.Repeat("q", 220<<10) + "</private>\n"
	headPrefixB := "HEAD-KEEP\n" + priv220K
	// Pad without newlines or spaces so head lands inside ghpToken (at "ghp_Boundary").
	padLenB := importRawWindow - len(headPrefixB) - 12
	if padLenB <= 0 {
		t.Fatalf("invalid Example B fixture: padLenB=%d", padLenB)
	}
	exampleB := headPrefixB + strings.Repeat("-", padLenB) + ghpToken + strings.Repeat("-", 10000) + "\n" +
		strings.Repeat("middle filler line.\n", 20000) + "TAIL-KEEP"

	// Example C: Collapsed head/tail with split sk- and Authorization: Bearer.
	headPrefixC := "HEAD-KEEP\n" + priv220K
	padLenC := importRawWindow - len(headPrefixC) - 10
	exampleC := headPrefixC + strings.Repeat("-", padLenC) + skToken + "\n" +
		strings.Repeat("middle filler line.\n", 15000) +
		"Authorization: Bearer " + bearerSecret + "\n" + priv245K + "TAIL-KEEP"

	// Example D: Huge PEM key starting in omitted middle and extending all the
	// way into the final 16 KiB of tail (without any <private> block).
	hugePEM := "-----BEGIN RSA PRIVATE KEY-----\n" +
		strings.Repeat(pemBodyLine, 4600) + // ~280 KiB
		"UNIQUE_HUGE_PEM_TAIL_SECRET_112233445566778899\n" +
		"-----END RSA PRIVATE KEY-----\n"
	exampleD := "HEAD-KEEP\n" + strings.Repeat("ordinary head line.\n", 16000) + hugePEM + "TAIL-KEEP"

	// Example E: Huge single-line ghp_ token starting before tail and running
	// straight into the final 16 KiB of tail (without any <private> block).
	exampleE := "HEAD-KEEP\n" + strings.Repeat("ordinary head line.\n", 16000) +
		"ghp_" + strings.Repeat("SecretChunk9", 23000) + "FINAL_TOKEN_TAIL_MARKER\nTAIL-KEEP"

	cases := []struct {
		name           string
		input          string
		mustContain    []string
		mustNotContain []string
	}{
		{
			name:           "Example A: PEM key crossing tail with 245 KiB private collapse",
			input:          exampleA,
			mustContain:    []string{"HEAD-KEEP", "TAIL-KEEP", "⟨redacted:private-key:", "⟨redacted:private:"},
			mustNotContain: []string{"UNIQUE_PEM_TAIL_SECRET_LINE", "MIIEpAIBAAKCAQE", "BEGIN RSA PRIVATE KEY", "END RSA PRIVATE KEY", "pppppppp"},
		},
		{
			name:           "Example B: 220 KiB private block in head with split ghp token crossing head",
			input:          exampleB,
			mustContain:    []string{"HEAD-KEEP", "TAIL-KEEP", "⟨redacted:private:"},
			mustNotContain: []string{"ghp_Boundary", "BoundarySecretToken", "AlphaBetaGamma", "qqqqqqqq"},
		},
		{
			name:           "Example C: collapsed windows with sk- and Authorization Bearer at cuts",
			input:          exampleC,
			mustContain:    []string{"HEAD-KEEP", "TAIL-KEEP"},
			mustNotContain: []string{"sk-proj-", "BoundaryOpenAISecret", bearerSecret},
		},
		{
			name:           "Example D: huge PEM key crossing tail into kept 16 KiB without private block",
			input:          exampleD,
			mustContain:    []string{"HEAD-KEEP", "TAIL-KEEP", "⟨redacted:private-key:"},
			mustNotContain: []string{"UNIQUE_HUGE_PEM_TAIL_SECRET", "MIIEpAIBAAKCAQE", "END RSA PRIVATE KEY"},
		},
		{
			name:           "Example E: huge single-line ghp token crossing tail into kept 16 KiB",
			input:          exampleE,
			mustContain:    []string{"HEAD-KEEP", "TAIL-KEEP"},
			mustNotContain: []string{"SecretChunk9", "FINAL_TOKEN_TAIL_MARKER", "ghp_"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.input) <= 2*importRawWindow {
				t.Fatalf("fixture too small (%d <= %d)", len(tc.input), 2*importRawWindow)
			}
			got, err := BoundImportedContent(tc.input)
			if err != nil {
				t.Fatalf("BoundImportedContent: %v", err)
			}
			if len(got) > maxMemoryContentBytes || !utf8.ValidString(got) {
				t.Fatalf("invalid bounded result: len=%d valid=%v", len(got), utf8.ValidString(got))
			}
			for _, want := range tc.mustContain {
				if !strings.Contains(got, want) {
					t.Fatalf("missing %q in bounded output", want)
				}
			}
			for _, leaked := range tc.mustNotContain {
				if strings.Contains(got, leaked) {
					t.Fatalf("leaked raw secret fragment %q in bounded output", leaked)
				}
			}
			if r.Text(got) != got {
				t.Fatal("bounded output is not a redaction fixed point")
			}
		})
	}
}

func TestCutBeforeAndCutAfterNeverSplitRedactionMarkerPrefix(t *testing.T) {
	marker := "⟨redacted:aws-key:12345678⟩"
	prefix := "prefix "
	suffix := " suffix"
	text := prefix + marker + suffix
	markerStart := len(prefix)
	markerEnd := markerStart + len(marker)

	for n := 0; n <= len(text); n++ {
		before := cutBefore(text, n)
		if !utf8.ValidString(text[:before]) {
			t.Fatalf("cutBefore(%d) produced invalid UTF-8: %q", n, text[:before])
		}
		if n > markerStart && n < markerEnd {
			if before != markerStart {
				t.Fatalf("cutBefore(%d) = %d (%q), want %d (%q) to avoid partial marker", n, before, text[:before], markerStart, prefix)
			}
		} else if n >= markerEnd && before < markerEnd {
			t.Fatalf("cutBefore(%d) = %d prematurely dropped complete marker", n, before)
		}

		after := cutAfter(text, n)
		if !utf8.ValidString(text[after:]) {
			t.Fatalf("cutAfter(%d) produced invalid UTF-8: %q", n, text[after:])
		}
		if n == markerStart && after != markerStart {
			t.Fatalf("cutAfter(%d) = %d, want %d (start of complete marker)", n, after, markerStart)
		}
		if n > markerStart && n < markerEnd {
			if after != markerEnd {
				t.Fatalf("cutAfter(%d) = %d (%q), want %d (%q) to avoid partial marker", n, after, text[after:], markerEnd, suffix)
			}
		}
	}

	// Marker starting at byte 0 must also snap cleanly to 0 for cutBefore and len(marker) for cutAfter.
	atZero := marker + suffix
	for n := 1; n < len(marker); n++ {
		if got := cutBefore(atZero, n); got != 0 {
			t.Fatalf("cutBefore(atZero, %d) = %d, want 0", n, got)
		}
		if got := cutAfter(atZero, n); got != len(marker) {
			t.Fatalf("cutAfter(atZero, %d) = %d, want %d", n, got, len(marker))
		}
	}

	// An ordinary "⟨" that does not start a redaction marker must not be snapped back.
	plain := "abc ⟨not-a-marker⟩ xyz"
	cut := len("abc ⟨not")
	if got := cutBefore(plain, cut); got != cut {
		t.Fatalf("cutBefore snapped non-marker angle bracket: got %d, want %d", got, cut)
	}
}
