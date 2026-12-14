package documents

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"time"
	"unicode/utf8"
)

const (
	MaxPDFBytes = 16 << 20
	PDFVersion  = "trace-pdf-pdftotext-v1"
)

// PDF shells out to pdftotext when it is available, piping the PDF bytes over
// stdin so no temporary file is written to disk. It returns an error when the
// tool is missing or the extracted text is not valid UTF-8 without NUL bytes.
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
	cmd := exec.CommandContext(ctx, tool, "-layout", "-enc", "UTF-8", "-", "-")
	cmd.WaitDelay = time.Second
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stderr = io.Discard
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
	if !utf8.Valid(output) || bytes.IndexByte(output, 0) >= 0 {
		return "", fmt.Errorf("PDF extracted text must be valid UTF-8 without NUL bytes")
	}
	return string(output), nil
}

// HasPDFTool reports whether pdftotext is available on PATH.
func HasPDFTool() bool {
	_, err := exec.LookPath("pdftotext")
	return err == nil
}
