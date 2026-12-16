package documents

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"runtime"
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

func TestXLSXAndPPTXSortPartsNumerically(t *testing.T) {
	sheetXML := func(label string) string {
		return `<?xml version="1.0" encoding="UTF-8"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><sheetData><row r="1"><c r="A1" t="inlineStr"><is><t>` + label + `</t></is></c></row></sheetData></worksheet>`
	}
	sheets := map[string]string{
		"xl/worksheets/sheet10.xml": sheetXML("S10"),
		"xl/worksheets/sheet2.xml":  sheetXML("S2"),
		"xl/worksheets/sheet1.xml":  sheetXML("S1"),
	}
	gotXLSX, err := XLSX(context.Background(), buildZip(t, sheets))
	if err != nil {
		t.Fatalf("XLSX failed: %v", err)
	}
	if gotXLSX != "S1\nS2\nS10" {
		t.Fatalf("XLSX sheets not sorted numerically: %q", gotXLSX)
	}

	slideXML := func(label string) string {
		return `<?xml version="1.0" encoding="UTF-8"?><p:sld xmlns:p="http://schemas.openxmlformats.org/presentationml/2006/main" xmlns:a="http://schemas.openxmlformats.org/drawingml/2006/main"><p:cSld><p:spTree><p:sp><p:txBody><a:p><a:r><a:t>` + label + `</a:t></a:r></a:p></p:txBody></p:sp></p:spTree></p:cSld></p:sld>`
	}
	slides := map[string]string{
		"ppt/slides/slide10.xml": slideXML("P10"),
		"ppt/slides/slide2.xml":  slideXML("P2"),
		"ppt/slides/slide1.xml":  slideXML("P1"),
	}
	gotPPTX, err := PPTX(context.Background(), buildZip(t, slides))
	if err != nil {
		t.Fatalf("PPTX failed: %v", err)
	}
	if gotPPTX != "P1\nP2\nP10" {
		t.Fatalf("PPTX slides not sorted numerically: %q", gotPPTX)
	}
}

func TestXLSXAndPPTXRejectDTDMalformedNULAndCorruptParts(t *testing.T) {
	dtd := `<!DOCTYPE foo [<!ENTITY x SYSTEM "file:///etc/passwd">]>`
	// 1. XLSX: DTD in sheet, DTD in sharedStrings, malformed sheet XML, NUL byte, corrupt CRC.
	xlsxCases := map[string]map[string]string{
		"sheet-dtd":     {"xl/worksheets/sheet1.xml": dtd + `<worksheet><sheetData/></worksheet>`},
		"shared-dtd":    {"xl/sharedStrings.xml": dtd + `<sst><si><t>a</t></si></sst>`, "xl/worksheets/sheet1.xml": `<worksheet><sheetData/></worksheet>`},
		"malformed-xml": {"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c><v>1</row>`},
		"nul-byte":      {"xl/worksheets/sheet1.xml": "<worksheet><sheetData><row><c t=\"inlineStr\"><is><t>a\x00b</t></is></c></row></sheetData></worksheet>"},
		"invalid-utf8":  {"xl/worksheets/sheet1.xml": "<worksheet><sheetData><row><c t=\"inlineStr\"><is><t>a\xffb</t></is></c></row></sheetData></worksheet>"},
	}
	for name, files := range xlsxCases {
		t.Run("xlsx/"+name, func(t *testing.T) {
			if _, err := XLSX(context.Background(), buildZip(t, files)); err == nil {
				t.Fatalf("XLSX accepted %s", name)
			}
		})
	}
	// 2. PPTX: DTD, malformed XML, NUL byte, invalid UTF-8.
	pptxCases := map[string]map[string]string{
		"slide-dtd":     {"ppt/slides/slide1.xml": dtd + `<sld><t>hi</t></sld>`},
		"malformed-xml": {"ppt/slides/slide1.xml": `<sld><t>unclosed`},
		"nul-byte":      {"ppt/slides/slide1.xml": "<sld><t>a\x00b</t></sld>"},
		"invalid-utf8":  {"ppt/slides/slide1.xml": "<sld><t>a\xffb</t></sld>"},
	}
	for name, files := range pptxCases {
		t.Run("pptx/"+name, func(t *testing.T) {
			if _, err := PPTX(context.Background(), buildZip(t, files)); err == nil {
				t.Fatalf("PPTX accepted %s", name)
			}
		})
	}
	// 3. Corrupt CRC on sheet/slide must fail loudly instead of being skipped.
	buildCorrupt := func(entryName, body string) []byte {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		h := &zip.FileHeader{
			Name:               entryName,
			Method:             zip.Store,
			CompressedSize64:   uint64(len(body)),
			UncompressedSize64: uint64(len(body)),
			CRC32:              crc32.ChecksumIEEE([]byte(body)) ^ 1,
		}
		f, err := w.CreateRaw(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	if _, err := XLSX(context.Background(), buildCorrupt("xl/worksheets/sheet1.xml", `<worksheet/>`)); err == nil {
		t.Fatal("XLSX silently skipped corrupt sheet")
	}
	if _, err := PPTX(context.Background(), buildCorrupt("ppt/slides/slide1.xml", `<sld/>`)); err == nil {
		t.Fatal("PPTX silently skipped corrupt slide")
	}
}

func TestPDFPipesViaStdinWithUTF8AndRejectsInvalidOrNULOutput(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell stub for pdftotext")
	}
	makeStub := func(t *testing.T, script string) {
		t.Helper()
		binDir := t.TempDir()
		stub := filepath.Join(binDir, "pdftotext")
		if err := os.WriteFile(stub, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	}
	// Verify arguments include -enc UTF-8 and stdin/stdout "-" "-", and stdin payload arrives.
	makeStub(t, `
if [ "$1" != "-layout" ] || [ "$2" != "-enc" ] || [ "$3" != "UTF-8" ] || [ "$4" != "-" ] || [ "$5" != "-" ]; then
  echo "bad args: $@" >&2
  exit 2
fi
cat
`)
	got, err := PDF(context.Background(), []byte("hello pdf utf8 中"))
	if err != nil || got != "hello pdf utf8 中" {
		t.Fatalf("PDF stdin extraction failed: %q %v", got, err)
	}
	// Reject NUL bytes in output.
	makeStub(t, `printf 'bad\000text'`)
	if _, err := PDF(context.Background(), []byte("%PDF-1.4")); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("PDF accepted NUL bytes in output: %v", err)
	}
	// Reject invalid UTF-8 in output.
	makeStub(t, `printf 'bad\377text'`)
	if _, err := PDF(context.Background(), []byte("%PDF-1.4")); err == nil || !strings.Contains(err.Error(), "UTF-8") {
		t.Fatalf("PDF accepted invalid UTF-8 in output: %v", err)
	}
}

func TestXLSXInlinePhoneticSkippedAndSharedStringIndexCapped(t *testing.T) {
	// 1. Inline string <is><t>visible</t><rPh><t>phonetic</t></rPh></is> must skip <rPh><t>.
	inlineZip := buildZip(t, map[string]string{
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="inlineStr"><is><t>Hello</t><rPh sb="0" eb="1"><t>PHONETIC-RUBY</t></rPh></is></c></row></sheetData></worksheet>`,
	})
	got, err := XLSX(context.Background(), inlineZip)
	if err != nil {
		t.Fatalf("XLSX inline string: %v", err)
	}
	if !strings.Contains(got, "Hello") || strings.Contains(got, "PHONETIC-RUBY") {
		t.Fatalf("XLSX inline string included phonetic text or lost visible text: %q", got)
	}

	// 2. Oversized cellType=="s" index value must be rejected.
	hugeIndexZip := buildZip(t, map[string]string{
		"xl/sharedStrings.xml":     `<sst><si><t>ok</t></si></sst>`,
		"xl/worksheets/sheet1.xml": `<worksheet><sheetData><row><c t="s"><v>` + strings.Repeat("0", 128) + `</v></c></row></sheetData></worksheet>`,
	})
	if _, err := XLSX(context.Background(), hugeIndexZip); err == nil {
		t.Fatal("XLSX accepted oversized shared string index value")
	}
}
