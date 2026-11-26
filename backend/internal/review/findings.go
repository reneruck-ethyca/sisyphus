package review

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// Findings is what a reviewer node writes to /out/findings.json.
type Findings struct {
	Summary  string    `json:"summary"`
	Findings []Finding `json:"findings"`
}

type Finding struct {
	ID         string `json:"id"`
	Severity   string `json:"severity"`   // critical | high | medium | low | nit
	Confidence string `json:"confidence"` // high | medium | low
	Path       string `json:"path"`
	Line       int    `json:"line"`
	StartLine  int    `json:"start_line,omitempty"`
	Title      string `json:"title"`
	Detail     string `json:"detail"`
	Evidence   string `json:"evidence"`
	Suggestion string `json:"suggestion,omitempty"`
}

// SynthesisEntry is one merged finding in the synthesizer's /out/synthesis.json.
type SynthesisEntry struct {
	MergedID string      `json:"merged_id"`
	Sources  []SourceRef `json:"sources"`
	Kept     bool        `json:"kept"`
	Why      string      `json:"why"`
}

type SourceRef struct {
	Node      string `json:"node"`
	FindingID string `json:"finding_id"`
}

func ReadFindings(outDir string) (*Findings, error) {
	var f *Findings
	if err := readJSON(outDir, "findings.json", &f); err != nil {
		return nil, err
	}
	if f == nil {
		return nil, fmt.Errorf("%s: null", filepath.Join(outDir, "findings.json"))
	}
	return f, nil
}

func ReadSynthesis(outDir string) ([]SynthesisEntry, error) {
	var s []SynthesisEntry
	if err := readJSON(outDir, "synthesis.json", &s); err != nil {
		return nil, err
	}
	return s, nil
}

func readJSON(dir, name string, v any) error {
	b, err := readOut(dir, name)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(dir, name), err)
	}
	return nil
}

const maxOutFile = 4 << 20 // bytes read from a file an agent wrote to /out

// readOut reads file name a container wrote into dir. os.Root refuses a path
// that is or passes through a symlink leading outside dir; anything but a
// regular file (a FIFO would block forever) and files over maxOutFile are refused.
func readOut(dir, name string) ([]byte, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil {
		return nil, err
	} else if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", filepath.Join(dir, name))
	}
	b, err := io.ReadAll(io.LimitReader(f, maxOutFile+1))
	if err != nil {
		return nil, err
	}
	if len(b) > maxOutFile {
		return nil, fmt.Errorf("%s: over %d bytes", filepath.Join(dir, name), maxOutFile)
	}
	return b, nil
}
