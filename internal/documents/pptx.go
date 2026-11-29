package documents

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	MaxPPTXBytes = 16 << 20
	PPTXVersion  = "trace-pptx-text-v1"
)

var pptTextRe = regexp.MustCompile(`(?s)<a:t[^>]*>(.*?)</a:t>`)

// PPTX extracts text from slide XML parts.
func PPTX(ctx context.Context, data []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(data) > MaxPPTXBytes {
		return "", fmt.Errorf("PPTX package exceeds 16 MiB")
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return "", fmt.Errorf("PPTX package is invalid")
	}
	slideNames := []string{}
	for _, file := range reader.File {
		name := strings.TrimSuffix(file.Name, "/")
		if strings.HasPrefix(name, "ppt/slides/slide") && strings.HasSuffix(name, ".xml") {
			slideNames = append(slideNames, name)
		}
	}
	sort.Strings(slideNames)
	var builder strings.Builder
	for _, name := range slideNames {
		file := findZipFile(reader, name)
		if file == nil {
			continue
		}
		content, err := readPart(file, 4<<20)
		if err != nil {
			continue
		}
		matches := pptTextRe.FindAllStringSubmatch(string(content), -1)
		slideText := []string{}
		for _, match := range matches {
			text := strings.TrimSpace(match[1])
			if text != "" {
				slideText = append(slideText, text)
			}
		}
		if len(slideText) == 0 {
			continue
		}
		text := strings.Join(slideText, "\n")
		if builder.Len()+len(text) > MaxTextBytes {
			return "", fmt.Errorf("PPTX extracted text exceeds 128 KiB")
		}
		builder.WriteString(text)
		builder.WriteString("\n")
	}
	result := strings.TrimSpace(builder.String())
	if len(result) > MaxTextBytes {
		return "", fmt.Errorf("PPTX extracted text exceeds 128 KiB")
	}
	return result, nil
}

func findZipFile(reader *zip.Reader, name string) *zip.File {
	for _, file := range reader.File {
		if strings.TrimSuffix(file.Name, "/") == name {
			return file
		}
	}
	return nil
}
