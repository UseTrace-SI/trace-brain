package documents

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strings"
)

const (
	MaxXLSXBytes = 16 << 20
	XLSXVersion  = "trace-xlsx-text-v1"
)

// XLSX extracts visible text from workbook sheets and shared strings.
func XLSX(ctx context.Context, data []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(data) > MaxXLSXBytes {
		return "", fmt.Errorf("XLSX package exceeds 16 MiB")
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("XLSX package is invalid")
	}
	parts := map[string]*zip.File{}
	for _, file := range reader.File {
		name := strings.TrimSuffix(file.Name, "/")
		parts[name] = file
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
		text := extractSheetText(content, shared)
		if text == "" {
			continue
		}
		if builder.Len()+len(text) > MaxTextBytes {
			return "", fmt.Errorf("XLSX extracted text exceeds 128 KiB")
		}
		builder.WriteString(text)
		builder.WriteString("\n")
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

func extractSheetText(data []byte, shared []string) string {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var rows []string
	var currentRow strings.Builder
	var currentValue strings.Builder
	inCell := false
	cellType := ""
	inValue := false
	for {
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
				if currentRow.Len() > 0 {
					currentRow.WriteString("\t")
				}
				currentRow.WriteString(value)
				inCell = false
			}
			if node.Name.Local == "row" {
				rows = append(rows, currentRow.String())
				currentRow.Reset()
			}
		}
	}
	if currentRow.Len() > 0 {
		rows = append(rows, currentRow.String())
	}
	return strings.Join(rows, "\n")
}

func atoiSafe(value string) int {
	value = strings.TrimSpace(value)
	n := 0
	for _, r := range value {
		if r < '0' || r > '9' {
			return -1
		}
		n = n*10 + int(r-'0')
	}
	if value == "" {
		return -1
	}
	return n
}
