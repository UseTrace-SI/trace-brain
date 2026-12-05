package documents

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"sort"
	"strings"
)

const (
	MaxPPTXBytes = 16 << 20
	PPTXVersion  = "trace-pptx-text-v1"
)

// PPTX extracts text from slide XML parts.
func PPTX(ctx context.Context, data []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	parts, err := indexOfficeParts("PPTX", data, MaxPPTXBytes)
	if err != nil {
		return "", err
	}
	slideNames := []string{}
	for name := range parts {
		if strings.HasPrefix(name, "ppt/slides/slide") && strings.HasSuffix(name, ".xml") {
			slideNames = append(slideNames, name)
		}
	}
	sort.Strings(slideNames)
	var builder strings.Builder
	for _, name := range slideNames {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		content, err := readPart(parts[name], 4<<20)
		if err != nil {
			continue
		}
		text, err := extractSlideText(ctx, content, MaxTextBytes-builder.Len())
		if err != nil {
			return "", err
		}
		if text == "" {
			continue
		}
		if builder.Len() > 0 {
			if builder.Len()+1 > MaxTextBytes {
				return "", fmt.Errorf("PPTX extracted text exceeds 128 KiB")
			}
			builder.WriteByte('\n')
		}
		if builder.Len()+len(text) > MaxTextBytes {
			return "", fmt.Errorf("PPTX extracted text exceeds 128 KiB")
		}
		builder.WriteString(text)
	}
	result := strings.TrimSpace(builder.String())
	if len(result) > MaxTextBytes {
		return "", fmt.Errorf("PPTX extracted text exceeds 128 KiB")
	}
	return result, nil
}

func extractSlideText(ctx context.Context, data []byte, budget int) (string, error) {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var out strings.Builder
	var current strings.Builder
	depth := 0
	inText := false
	hasLine := false
	flush := func() error {
		trimmed := strings.TrimSpace(current.String())
		current.Reset()
		if trimmed == "" {
			return nil
		}
		extra := len(trimmed)
		if hasLine {
			extra++
		}
		if out.Len()+extra > budget {
			return fmt.Errorf("PPTX extracted text exceeds 128 KiB")
		}
		if hasLine {
			out.WriteByte('\n')
		}
		out.WriteString(trimmed)
		hasLine = true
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
			return "", fmt.Errorf("PPTX XML is malformed")
		}
		switch node := token.(type) {
		case xml.StartElement:
			depth++
			if depth > 128 {
				return "", fmt.Errorf("PPTX XML exceeds depth budget")
			}
			if node.Name.Local == "t" {
				inText = true
				current.Reset()
			}
		case xml.CharData:
			if inText {
				if out.Len()+current.Len()+len(node) > budget {
					return "", fmt.Errorf("PPTX extracted text exceeds 128 KiB")
				}
				current.Write(node)
			}
		case xml.EndElement:
			if node.Name.Local == "t" && inText {
				inText = false
				if err := flush(); err != nil {
					return "", err
				}
			}
			if depth > 0 {
				depth--
			}
		}
	}
	return out.String(), nil
}
