package container

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestRunArgs(t *testing.T) {
	args, env, err := runArgs(Spec{
		Name: "wb-1", Network: "net", ShmSize: "1g", Image: "img:1", Command: []string{"sh", "-c", "echo hi"},
		Env:     map[string]string{"SECRET": "s3cr3t", "A": "1"},
		Mounts:  []Mount{{Source: "/w", Target: "/w"}, {Source: "/g", Target: "/g", ReadOnly: true}},
		Workdir: "/w", Labels: map[string]string{"sisyphus": "1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"run", "--detach", "--init", "--name", "wb-1", "--network", "net", "--shm-size", "1g", "--label", "sisyphus=1",
		"--env", "A", "--env", "SECRET", "--volume", "/w:/w", "--volume", "/g:/g:ro",
		"--workdir", "/w", "--entrypoint", "sh", "img:1", "-c", "echo hi"}
	if !slices.Equal(args, want) {
		t.Fatalf("args\n got %q\nwant %q", args, want)
	}
	if strings.Contains(strings.Join(args, " "), "s3cr3t") || !slices.Equal(env, []string{"A=1", "SECRET=s3cr3t"}) {
		t.Fatalf("secret leaked into argv or env wrong: %q", env)
	}
	if _, _, err := runArgs(Spec{Image: "i", Command: []string{"x"}, Mounts: []Mount{{Source: "/a:b", Target: "/a"}}}); err == nil {
		t.Fatal("colon in mount path should be rejected")
	}
}

func TestParseInspect(t *testing.T) {
	got, err := parseInspect([]byte(`[{"Id":"abc","Config":{"Labels":{"sisyphus.run":"r1"}},"State":{"Running":false,"ExitCode":3}}]`))
	if err != nil || len(got) != 1 || got[0].ID != "abc" || got[0].Labels["sisyphus.run"] != "r1" || got[0].Running || got[0].ExitCode != 3 {
		t.Fatalf("%+v %v", got, err)
	}
}

// TestDockerRoundTrip runs a real container; skipped without a Docker daemon.
func TestDockerRoundTrip(t *testing.T) {
	ctx := context.Background()
	d := Docker{}
	if testing.Short() || d.Available(ctx) != nil {
		t.Skip("no docker")
	}
	dir, _ := filepath.EvalSymlinks(t.TempDir()) // /var → /private/var, which Docker Desktop shares
	labels := map[string]string{"sisyphus.test": t.Name()}
	id, err := d.Start(ctx, Spec{
		Image: "alpine/git:v2.49.1", Command: []string{"sh", "-c", `echo "hi $WHO"; echo out > /out/f; exit 3`},
		Env: map[string]string{"WHO": "there"}, Mounts: []Mount{{Source: dir, Target: "/out"}}, Labels: labels,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Remove(ctx, id)
	code, err := d.Wait(ctx, id)
	if err != nil || code != 3 {
		t.Fatalf("wait: %d %v", code, err)
	}
	var logs bytes.Buffer
	if err := d.Logs(ctx, id, &logs); err != nil || logs.String() != "hi there\n" {
		t.Fatalf("logs %q %v", logs.String(), err)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "f")); string(b) != "out\n" {
		t.Fatalf("mount: %q", b)
	}
	infos, err := d.List(ctx, labels)
	if err != nil || len(infos) != 1 || infos[0].ID != id || infos[0].Running || infos[0].ExitCode != 3 {
		t.Fatalf("list: %+v %v", infos, err)
	}
}

func TestStartNamesMissingImage(t *testing.T) {
	bin := t.TempDir()
	script := "#!/bin/sh\necho \"Unable to find image 'img:x' locally\" >&2\nexit 125\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	_, err := Docker{}.Start(context.Background(), Spec{Image: "img:x", Command: []string{"true"}})
	if err == nil || !strings.Contains(err.Error(), "no image img:x") || !strings.Contains(err.Error(), "make reviewer-image") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseMem(t *testing.T) {
	for in, want := range map[string]int64{
		"512B": 512, "1.5KiB": 1536, "200MiB": 200 << 20, "2GiB": 2 << 30,
		"1kB": 1000, "3MB": 3e6, "1.2GB": 1.2e9,
	} {
		if got, err := parseMem(in); err != nil || got != want {
			t.Errorf("parseMem(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	if _, err := parseMem("--"); err == nil {
		t.Error(`parseMem("--") should fail`)
	}
}

func TestParseStatsSkipsBadLines(t *testing.T) {
	got := parseStats("abc123\twb-1\t200MiB / 8GiB\ndef456\twb-2\t-- / --\n")
	if len(got) != 1 || got[0] != (Stat{ID: "abc123", Name: "wb-1", Mem: 200 << 20}) {
		t.Fatalf("got %+v", got)
	}
}
