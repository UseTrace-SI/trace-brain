package documents

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"io/fs"
	"math"
	"sort"
	"strings"
)

const (
	MaxXLSXBytes = 16 << 20
	XLSXVersion  = "trace-xlsx-text-v1"
)

func indexOfficeParts(kind string, data []byte, maxBytes int) (map[string]*zip.File, error) {
	if len(data) > maxBytes {
		return nil, fmt.Errorf("%s package exceeds %d MiB", kind, maxBytes>>20)
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(reader.File) > 256 {
		return nil, fmt.Errorf("%s package is invalid or exceeds 256 entries", kind)
	}
	parts := map[string]*zip.File{}
	seen := map[string]bool{}
	var expanded uint64
	for _, file := range reader.File {
		name := strings.TrimSuffix(file.Name, "/")
		if !validPart(name) || seen[strings.ToLower(name)] || file.Flags&1 != 0 || file.CompressedSize64 > uint64(len(data)) || (file.Method != zip.Store && file.Method != zip.Deflate) || (file.Mode().Type() != 0 && file.Mode().Type() != fs.ModeDir) {
			return nil, fmt.Errorf("%s contains an invalid, duplicate, encrypted or non-regular entry", kind)
		}
		if file.UncompressedSize64 > 32<<20 || expanded > 32<<20-file.UncompressedSize64 {
			return nil, fmt.Errorf("%s expanded package exceeds 32 MiB", kind)
		}
		expanded += file.UncompressedSize64
		parts[name] = file
		seen[strings.ToLower(name)] = true
	}
	return parts, nil
}

// XLSX extracts visible text from workbook sheets and shared strings.
func XLSX(ctx context.Context, data []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	parts, err := indexOfficeParts("XLSX", data, MaxXLSXBytes)
	if err != nil {
		return "", err
	}
	shared := []string{}
	if file, ok := parts["xl/sharedStrings.xml"]; ok {
		if content, err := readPart(file, 4<<20); err == nil {
			shared = parseSharedStrings(content)
		}
	}
	sheetNames := []string{}
	for name := range parts {
		if strings.HasPrefix(name, "xl/worksheets/sheet") && strings.HasSuffix(name, ".xml") {
			sheetNames = append(sheetNames, name)
		}
	}
	sort.Strings(sheetNames)
	var builder strings.Builder
	for _, name := range sheetNames {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		content, err := readPart(parts[name], 4<<20)
		if err != nil {
			continue
		}
		remaining := MaxTextBytes - builder.Len()
		text, err := extractSheetText(ctx, content, shared, remaining)
		if err != nil {
			return "", err
		}
		if text == "" {
			continue
		}
		if builder.Len() > 0 {
			if builder.Len()+1 > MaxTextBytes {
				return "", fmt.Errorf("XLSX extracted text exceeds 128 KiB")
			}
			builder.WriteByte('\n')
		}
		if builder.Len()+len(text) > MaxTextBytes {
			return "", fmt.Errorf("XLSX extracted text exceeds 128 KiB")
		}
		builder.WriteString(text)
	}
	result := strings.TrimSpace(builder.String())
	if len(result) > MaxTextBytes {
		return "", fmt.Errorf("XLSX extracted text exceeds 128 KiB")
	}
	return result, nil
}

func parseSharedStrings(data []byte) []string {
	type si struct {
		T string `xml:"t"`
		R []struct {
			T string `xml:"t"`
		} `xml:"r"`
	}
	type sst struct {
		SI []si `xml:"si"`
	}
	var parsed sst
	if err := xml.Unmarshal(data, &parsed); err != nil {
		return nil
	}
	out := make([]string, 0, len(parsed.SI))
	for _, item := range parsed.SI {
		if item.T != "" {
			out = append(out, item.T)
			continue
		}
		var b strings.Builder
		for _, r := range item.R {
			b.WriteString(r.T)
		}
		out = append(out, b.String())
	}
	return out
}

func extractSheetText(ctx context.Context, data []byte, shared []string, budget int) (string, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var out strings.Builder
	var currentRow strings.Builder
	var currentValue strings.Builder
	inCell := false
	cellType := ""
	inValue := false
	hasRow := false
	flushRow := func() error {
		if currentRow.Len() == 0 {
			return nil
		}
		extra := currentRow.Len()
		if hasRow {
			extra++
		}
		if out.Len()+extra > budget {
			return fmt.Errorf("XLSX extracted text exceeds 128 KiB")
		}
		if hasRow {
			out.WriteByte('\n')
		}
		out.WriteString(currentRow.String())
		hasRow = true
		currentRow.Reset()
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		token, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			break
		}
		switch node := token.(type) {
		case xml.StartElement:
			if node.Name.Local == "c" {
				inCell = true
				cellType = ""
				for _, attr := range node.Attr {
					if attr.Name.Local == "t" {
						cellType = attr.Value
					}
				}
				currentValue.Reset()
			}
			if node.Name.Local == "v" || node.Name.Local == "t" {
				inValue = true
			}
		case xml.CharData:
			if inValue {
				if cellType != "s" && currentValue.Len()+len(node) > budget {
					return "", fmt.Errorf("XLSX extracted text exceeds 128 KiB")
				}
				currentValue.WriteString(string(node))
			}
		case xml.EndElement:
			if node.Name.Local == "v" || node.Name.Local == "t" {
				inValue = false
			}
			if node.Name.Local == "c" && inCell {
				value := currentValue.String()
				if cellType == "s" {
					if idx := atoiSafe(value); idx >= 0 && idx < len(shared) {
						value = shared[idx]
					}
				}
				extra := len(value)
				if currentRow.Len() > 0 {
					extra++
				}
				if out.Len()+currentRow.Len()+extra > budget {
					return "", fmt.Errorf("XLSX extracted text exceeds 128 KiB")
				}
				if currentRow.Len() > 0 {
					currentRow.WriteString("\t")
				}
				currentRow.WriteString(value)
				inCell = false
			}
			if node.Name.Local == "row" {
				if err := flushRow(); err != nil {
					return "", err
				}
			}
		}
	}
	if err := flushRow(); err != nil {
		return "", err
	}
	return out.String(), nil
}

func atoiSafe(value string) int {
	value = strings.TrimSpace(value)
	if value == "" {
		return -1
	}
	n := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return -1
		}
		digit := int(r - '0')
		if n > (math.MaxInt-digit)/10 {
			return -1
		}
		n = n*10 + digit
	}
	return n
}
