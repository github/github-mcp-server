package buffer

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// maxLineSize is the maximum size for a single log line (10MB).
// GitHub Actions logs can contain extremely long lines (base64 content, minified JS, etc.)
const maxLineSize = 10 * 1024 * 1024

// ProcessResponseAsRingBufferToEnd reads the body of an HTTP response line by line,
// storing only the last maxJobLogLines lines using a ring buffer (sliding window).
// This efficiently retains the most recent lines, overwriting older ones as needed.
//
// Parameters:
//
//	httpResp:        The HTTP response whose body will be read.
//	maxJobLogLines:  The maximum number of log lines to retain.
//
// Returns:
//
//	string:          The concatenated log lines (up to maxJobLogLines), separated by newlines.
//	int:             The total number of lines read from the response.
//	*http.Response:  The original HTTP response.
//	error:           Any error encountered during reading.
//
// The function uses a ring buffer to efficiently store only the last maxJobLogLines lines.
// If the response contains more lines than maxJobLogLines, only the most recent lines are kept.
// Lines exceeding maxLineSize are truncated with a marker.
func ProcessResponseAsRingBufferToEnd(httpResp *http.Response, maxJobLogLines int) (string, int, *http.Response, error) {
	if maxJobLogLines <= 0 {
		maxJobLogLines = 500
	}
	if maxJobLogLines > 100000 {
		maxJobLogLines = 100000
	}

	lines := make([][]byte, maxJobLogLines)
	totalLines := 0
	writeIndex := 0

	const readBufferSize = 64 * 1024 // 64KB read buffer
	const maxReusableSize = 1024     // Limit spare capacity retained per ring slot.
	const maxDisplayLength = 1000    // Keep first 1000 chars of truncated lines

	readBuf := make([]byte, readBufferSize)
	var currentLine []byte
	lineTruncated := false

	// storeLine saves the current line to the ring buffer and resets state
	storeLine := func() {
		if lineTruncated {
			// Copy the prefix so the ring doesn't retain the full oversized line.
			const marker = "... [TRUNCATED]"
			prefix := make([]byte, maxDisplayLength+len(marker))
			copy(prefix, currentLine)
			copy(prefix[maxDisplayLength:], marker)
			currentLine = prefix
		}
		// Reuse only evicted storage: EOF may follow the last newline.
		evicted := lines[writeIndex]
		lines[writeIndex] = currentLine
		currentLine = evicted[:0]
		if cap(currentLine) > maxReusableSize {
			currentLine = nil
		}
		totalLines++
		writeIndex = (writeIndex + 1) % maxJobLogLines
		lineTruncated = false
	}

	// accumulate adds bytes to currentLine up to maxLineSize, sets lineTruncated if exceeded
	accumulate := func(data []byte) {
		if lineTruncated {
			return
		}
		n := min(len(data), maxLineSize-len(currentLine))
		currentLine = append(currentLine, data[:n]...)
		lineTruncated = len(currentLine) == maxLineSize
	}

	for {
		n, err := httpResp.Body.Read(readBuf)
		if n > 0 {
			chunk := readBuf[:n]
			for len(chunk) > 0 {
				newlineIdx := bytes.IndexByte(chunk, '\n')
				if newlineIdx < 0 {
					accumulate(chunk)
					break
				}
				accumulate(chunk[:newlineIdx])
				storeLine()
				chunk = chunk[newlineIdx+1:]
			}
		}

		if err == io.EOF {
			if len(currentLine) > 0 {
				storeLine()
			}
			break
		}
		if err != nil {
			return "", 0, httpResp, fmt.Errorf("failed to read log content: %w", err)
		}
	}

	linesInBuffer := min(totalLines, maxJobLogLines)

	startIndex := 0
	if totalLines > maxJobLogLines {
		startIndex = writeIndex
	}

	var result strings.Builder
	size := max(0, linesInBuffer-1)
	for _, line := range lines[:linesInBuffer] {
		size += len(line)
	}
	result.Grow(size)
	for i := range linesInBuffer {
		if i > 0 {
			result.WriteByte('\n')
		}
		result.Write(lines[(startIndex+i)%maxJobLogLines])
	}

	return result.String(), totalLines, httpResp, nil
}
