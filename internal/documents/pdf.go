package documents

import (
	"context"
	"fmt"
	"io"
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
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", fmt.Errorf("pdftotext pipe failed: %w", err)
	}
	if err := cmd.Start(); err != nil {
		return "", fmt.Errorf("pdftotext start failed: %w", err)
	}
	output, readErr := io.ReadAll(io.LimitReader(pipe, MaxTextBytes+1))
	if len(output) > MaxTextBytes {
		_ = pipe.Close()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_ = cmd.Wait()
		return "", fmt.Errorf("PDF extracted text exceeds 128 KiB")
	}
	waitErr := cmd.Wait()
	if readErr != nil {
		return "", fmt.Errorf("pdftotext read failed: %w", readErr)
	}
	if waitErr != nil {
		return "", fmt.Errorf("pdftotext failed: %w", waitErr)
	}
	return string(output), nil
}

// HasPDFTool reports whether pdftotext is available on PATH.
func HasPDFTool() bool {
	_, err := exec.LookPath("pdftotext")
	return err == nil
}
