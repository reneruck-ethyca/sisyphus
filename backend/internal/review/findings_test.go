package review

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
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

// Container-written files: a symlink out of the dir or a FIFO must fail fast, never be read or block.
func TestReadOutRefusesSymlinksAndFIFOs(t *testing.T) {
	host := filepath.Join(t.TempDir(), "secret.json")
	os.WriteFile(host, []byte(`{"findings": []}`), 0o644)
	readers := map[string]func(dir string) error{
		"findings.json":  func(dir string) error { _, err := ReadFindings(dir); return err },
		"synthesis.json": func(dir string) error { _, err := ReadSynthesis(dir); return err },
		"review.json":    func(dir string) error { _, err := ReadReviewFile(filepath.Dir(dir)); return err },
	}
	for name, read := range readers {
		for _, kind := range []string{"symlink", "fifo"} {
			out := filepath.Join(t.TempDir(), "out")
			os.Mkdir(out, 0o755)
			if kind == "symlink" {
				os.Symlink(host, filepath.Join(out, name))
			} else if err := syscall.Mkfifo(filepath.Join(out, name), 0o644); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- read(out) }()
			select {
			case err := <-done:
				if err == nil {
					t.Errorf("%s as %s: read without error", name, kind)
				}
			case <-time.After(2 * time.Second):
				t.Fatalf("%s as %s: read blocked", name, kind)
			}
		}
	}
	out := filepath.Join(t.TempDir(), "out")
	os.Mkdir(out, 0o755)
	os.WriteFile(filepath.Join(out, "findings.json"), []byte(`{"summary": "`+strings.Repeat("x", maxOutFile)+`"}`), 0o644)
	if _, err := ReadFindings(out); err == nil {
		t.Error("oversized findings.json read")
	}
}
