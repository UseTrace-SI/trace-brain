package documents

import (
	"context"
	"fmt"
	"os"
	"os/exec"
)

const (
	MaxPDFBytes = 16 << 20
	PDFVersion  = "trace-pdf-pdftotext-v1"
)

// PDF shells out to pdftotext when it is available. It returns an error
// (rather than text) when the tool is missing so callers can skip the file.
func PDF(ctx context.Context, data []byte) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(data) > MaxPDFBytes {
		return "", fmt.Errorf("PDF exceeds 16 MiB")
	}
	tool, err := exec.LookPath("pdftotext")
	if err != nil {
		return "", fmt.Errorf("pdftotext is unavailable")
	}
	tmp, err := os.CreateTemp("", "trace-brain-*.pdf")
	if err != nil {
		return "", fmt.Errorf("creating temporary PDF failed")
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", fmt.Errorf("writing temporary PDF failed")
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("closing temporary PDF failed")
	}
	cmd := exec.CommandContext(ctx, tool, "-layout", tmpName, "-")
	output, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("pdftotext failed: %w", err)
	}
	text := string(output)
	if len(text) > MaxTextBytes {
		return "", fmt.Errorf("PDF extracted text exceeds 128 KiB")
	}
	return text, nil
}

// HasPDFTool reports whether pdftotext is available on PATH.
func HasPDFTool() bool {
	_, err := exec.LookPath("pdftotext")
	return err == nil
}

