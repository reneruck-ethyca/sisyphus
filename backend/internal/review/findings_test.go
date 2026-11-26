package review

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadFindings(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadFindings(dir); err == nil {
		t.Error("missing file should fail")
	}
	os.WriteFile(filepath.Join(dir, "findings.json"), []byte("{"), 0o644)
	if _, err := ReadFindings(dir); err == nil {
		t.Error("bad JSON should fail")
	}
	os.WriteFile(filepath.Join(dir, "findings.json"), []byte("null"), 0o644)
	if _, err := ReadFindings(dir); err == nil {
		t.Error("null should fail")
	}
	os.WriteFile(filepath.Join(dir, "findings.json"), []byte(`{"findings": []}`), 0o644)
	if f, err := ReadFindings(dir); err != nil || len(f.Findings) != 0 {
		t.Errorf("empty findings = %+v, %v", f, err)
	}
	os.WriteFile(filepath.Join(dir, "findings.json"), []byte(`{"summary": "s", "findings": [{"id": "f1", "severity": "high", "confidence": "medium",
		"path": "a.go", "line": 42, "start_line": 40, "title": "t", "detail": "d", "evidence": "reasoned", "suggestion": "x"}]}`), 0o644)
	f, err := ReadFindings(dir)
	want := Finding{ID: "f1", Severity: "high", Confidence: "medium", Path: "a.go", Line: 42, StartLine: 40, Title: "t", Detail: "d", Evidence: "reasoned", Suggestion: "x"}
	if err != nil || f.Summary != "s" || len(f.Findings) != 1 || f.Findings[0] != want {
		t.Errorf("ReadFindings = %+v, %v", f, err)
	}
}

func TestReadSynthesis(t *testing.T) {
	dir := t.TempDir()
	if _, err := ReadSynthesis(dir); err == nil {
		t.Error("missing file should fail")
	}
	os.WriteFile(filepath.Join(dir, "synthesis.json"), []byte(`[{"merged_id": "m1", "sources": [{"node": "normal", "finding_id": "f1"}], "kept": true, "why": "reproduced"}]`), 0o644)
	s, err := ReadSynthesis(dir)
	if err != nil || len(s) != 1 || s[0].MergedID != "m1" || !s[0].Kept || s[0].Why != "reproduced" || len(s[0].Sources) != 1 || s[0].Sources[0] != (SourceRef{Node: "normal", FindingID: "f1"}) {
		t.Errorf("ReadSynthesis = %+v, %v", s, err)
	}
}
