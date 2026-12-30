package source

import (
	"fmt"
	"os"
)

// ReadFile loads a local export file (single page; NextCursor is empty).
// Used when a stage hands over static export files instead of a live source.
func ReadFile(location string) ([]byte, error) {
	info, err := os.Stat(location)
	if err != nil {
		return nil, fmt.Errorf("stat export file: %w", err)
	}
	if info.IsDir() {
		return nil, fmt.Errorf("export location is a directory")
	}
	if info.Size() > MaxBodyBytes {
		return nil, fmt.Errorf("export file exceeds %d bytes", MaxBodyBytes)
	}
	b, err := os.ReadFile(location)
	if err != nil {
		return nil, fmt.Errorf("read export file: %w", err)
	}
	return b, nil
}
