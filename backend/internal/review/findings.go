package review

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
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
	path := filepath.Join(outDir, "findings.json")
	if err := readJSON(path, &f); err != nil {
		return nil, err
	}
	if f == nil {
		return nil, fmt.Errorf("%s: null", path)
	}
	return f, nil
}

func ReadSynthesis(outDir string) ([]SynthesisEntry, error) {
	var s []SynthesisEntry
	if err := readJSON(filepath.Join(outDir, "synthesis.json"), &s); err != nil {
		return nil, err
	}
	return s, nil
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(b, v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}
