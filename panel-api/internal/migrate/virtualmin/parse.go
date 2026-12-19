package virtualmin

import (
	"bufio"
	"fmt"
	"io"
	"strings"
)

// block is one top-level name followed by its indented key/value fields.
type block struct {
	Name   string
	Fields map[string]string
}

// parseBlocks reads Virtualmin's simple-multiline output. Values split at the
// first colon-space only; colons and empty values are preserved.
func parseBlocks(r io.Reader) ([]block, error) {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), 1024*1024)
	var blocks []block
	var current *block
	lineNo := 0
	for s.Scan() {
		lineNo++
		line := strings.TrimSuffix(s.Text(), "\r")
		if strings.TrimSpace(line) == "" {
			continue
		}
		if strings.HasPrefix(line, "    ") {
			if current == nil {
				return nil, fmt.Errorf("parse field before block at line %d", lineNo)
			}
			key, value, ok := strings.Cut(strings.TrimLeft(line, " "), ": ")
			if !ok || key == "" {
				return nil, fmt.Errorf("parse field at line %d", lineNo)
			}
			current.Fields[key] = value
			continue
		}
		current = &block{Name: line, Fields: make(map[string]string)}
		blocks = append(blocks, *current)
		// Keep the pointer attached to the appended element as later fields land.
		current = &blocks[len(blocks)-1]
	}
	if err := s.Err(); err != nil {
		return nil, fmt.Errorf("read blocks: %w", err)
	}
	return blocks, nil
}

func parseText(s string) ([]block, error) { return parseBlocks(strings.NewReader(s)) }
