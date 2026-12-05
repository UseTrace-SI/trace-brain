package documents

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"strings"
	"testing"
)

func buildZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for name, body := range files {
		f, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPPTXExtractsExactTextAndDecodesEntities(t *testing.T) {
	slide := `<?xml version="1.0" encoding="UTF-8"?>
<p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main">
  <p:cSld><p:spTree><p:sp><p:txBody><a:bodyPr/><a:p><a:r><a:t>Hello &amp; Welcome</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld>
</p:sld>`
	pkg := buildZip(t, map[string]string{"ppt/slides/slide1.xml": slide})
	got, err := PPTX(context.Background(), pkg)
	if err != nil {
		t.Fatalf("PPTX failed: %v", err)
	}
	if got != "Hello & Welcome" {
		t.Fatalf("unexpected PPTX text: %q", got)
	}
	if strings.Contains(got, "<a:") {
		t.Fatalf("PPTX leaked XML markup: %q", got)
	}
}

func TestXLSXRejectsSharedStringAmplificationAndOverflow(t *testing.T) {
	if atoiSafe(strings.Repeat("9", 30)) != -1 {
		t.Fatalf("atoiSafe should reject overflowing digits")
	}
	shared := `<?xml version="1.0" encoding="UTF-8"?><sst xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><si><t>` +
		strings.Repeat("A", 4096) + `</t></si></sst>`
	var cells strings.Builder
	cells.WriteString(`<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1">`)
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&cells, `<c r="A%d" t="s"><v>0</v></c>`, i+1)
	}
	cells.WriteString(`</row></sheetData></worksheet>`)
	pkg := buildZip(t, map[string]string{
		"xl/sharedStrings.xml":     shared,
		"xl/worksheets/sheet1.xml": cells.String(),
	})
	if _, err := XLSX(context.Background(), pkg); err == nil {
		t.Fatalf("expected error for oversized expanded XLSX text")
	}
}
