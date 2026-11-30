package container

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// pullTimeout bounds `docker run`, which pulls the image first if it is missing.
const pullTimeout = 30 * time.Minute

// Docker implements Runtime with the docker CLI (Docker Desktop, colima, …).
type Docker struct{}

// docker runs a CLI call that should finish within timeout. Long-running ones
// (logs -f, wait) don't go through here.
func (Docker) docker(ctx context.Context, timeout time.Duration, env []string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(os.Environ(), env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func (d Docker) Available(ctx context.Context) error {
	_, err := d.docker(ctx, time.Minute, nil, "info", "--format", "{{.ServerVersion}}")
	return err
}

func (d Docker) MemTotal(ctx context.Context) (int64, error) {
	out, err := d.docker(ctx, time.Minute, nil, "info", "--format", "{{.MemTotal}}")
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(out, 10, 64)
}

func (d Docker) Stats(ctx context.Context) ([]Stat, error) {
	out, err := d.docker(ctx, time.Minute, nil, "stats", "--no-stream", "--format", "{{.ID}}\t{{.Name}}\t{{.MemUsage}}")
	if err != nil {
		return nil, err
	}
	return parseStats(out), nil
}

func parseStats(out string) []Stat {
	var stats []Stat
	for _, line := range strings.Split(out, "\n") {
		f := strings.Split(strings.TrimSpace(line), "\t")
		if len(f) != 3 {
			continue
		}
		mem, err := parseMem(strings.SplitN(f[2], " / ", 2)[0])
		if err != nil {
			continue
		}
		stats = append(stats, Stat{ID: f[0], Name: f[1], Mem: mem})
	}
	return stats
}

// parseMem reads docker's human sizes: kB/MB/GB are decimal, KiB/MiB/GiB binary.
func parseMem(s string) (int64, error) {
	s = strings.TrimSpace(s)
	i := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	if i <= 0 {
		return 0, fmt.Errorf("bad memory size %q", s)
	}
	n, err := strconv.ParseFloat(s[:i], 64)
	if err != nil {
		return 0, fmt.Errorf("bad memory size %q", s)
	}
	mult, ok := map[string]float64{
		"B": 1, "kB": 1e3, "MB": 1e6, "GB": 1e9, "TB": 1e12,
		"KiB": 1 << 10, "MiB": 1 << 20, "GiB": 1 << 30, "TiB": 1 << 40,
	}[s[i:]]
	if !ok {
		return 0, fmt.Errorf("bad memory size %q", s)
	}
	return int64(n * mult), nil
}

func (d Docker) Start(ctx context.Context, s Spec) (string, error) {
	args, env, err := runArgs(s)
	if err != nil {
		return "", err
	}
	id, err := d.docker(ctx, pullTimeout, env, args...)
	if err != nil && strings.Contains(err.Error(), "Unable to find image") {
		return "", fmt.Errorf("docker has no image %s (deleted, or never built): build it with make reviewer-image or make reviewer-image-ops", s.Image)
	}
	return id, err
}

// Interactive runs s on this terminal (docker run -it --rm) until its command
// exits, returning its exit status as docker reports it.
func (Docker) Interactive(ctx context.Context, s Spec) error {
	args, env, err := runArgs(s)
	if err != nil {
		return err
	}
	args = slices.Replace(args, 1, 2, "--interactive", "--tty", "--rm") // in place of --detach
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// runArgs builds `docker run`. Env values travel in the CLI's own environment
// (`-e NAME` copies it), so they never show up in argv.
func runArgs(s Spec) (args, env []string, err error) {
	if s.Image == "" || len(s.Command) == 0 {
		return nil, nil, fmt.Errorf("container spec needs an image and a command")
	}
	args = []string{"run", "--detach", "--init"}
	if s.Name != "" {
		args = append(args, "--name", s.Name)
	}
	if s.Network != "" {
		args = append(args, "--network", s.Network)
	}
	if s.ShmSize != "" {
		args = append(args, "--shm-size", s.ShmSize)
	}
	for _, k := range slices.Sorted(maps.Keys(s.Labels)) {
		args = append(args, "--label", k+"="+s.Labels[k])
	}
	for _, k := range slices.Sorted(maps.Keys(s.Env)) {
		args = append(args, "--env", k)
		env = append(env, k+"="+s.Env[k])
	}
	for _, f := range s.EnvFiles {
		args = append(args, "--env-file", f)
	}
	for _, m := range s.Mounts {
		if strings.ContainsAny(m.Source+m.Target, ":,") {
			return nil, nil, fmt.Errorf("mount path %q contains ':' or ','", m.Source)
		}
		v := m.Source + ":" + m.Target
		if m.ReadOnly {
			v += ":ro"
		}
		args = append(args, "--volume", v)
	}
	if s.Workdir != "" {
		args = append(args, "--workdir", s.Workdir)
	}
	args = append(args, "--entrypoint", s.Command[0], s.Image)
	return append(args, s.Command[1:]...), env, nil
}

func (Docker) Logs(ctx context.Context, id string, w io.Writer) error {
	cmd := exec.CommandContext(ctx, "docker", "logs", "--follow", id)
	cmd.Stdout, cmd.Stderr = w, w
	return cmd.Run()
}

func (Docker) Wait(ctx context.Context, id string) (int, error) {
	out, err := exec.CommandContext(ctx, "docker", "wait", id).Output()
	if err != nil {
		return 0, fmt.Errorf("docker wait %s: %w", id, err)
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

func (d Docker) Stop(ctx context.Context, id string) error {
	_, err := d.docker(ctx, time.Minute, nil, "stop", "--time", "10", id)
	return err
}

func (d Docker) Remove(ctx context.Context, id string) error {
	_, err := d.docker(ctx, time.Minute, nil, "rm", "--force", id)
	return err
}

func (d Docker) List(ctx context.Context, labels map[string]string) ([]Info, error) {
	args := []string{"ps", "--all", "--quiet", "--no-trunc"}
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		args = append(args, "--filter", "label="+k+"="+labels[k])
	}
	ids, err := d.docker(ctx, time.Minute, nil, args...)
	if err != nil || ids == "" {
		return nil, err
	}
	out, err := d.docker(ctx, time.Minute, nil, append([]string{"inspect"}, strings.Fields(ids)...)...)
	if err != nil {
		return nil, err
	}
	return parseInspect([]byte(out))
}

func parseInspect(b []byte) ([]Info, error) {
	var rows []struct {
		ID     string `json:"Id"`
		Config struct {
			Labels map[string]string `json:"Labels"`
		} `json:"Config"`
		State struct {
			Running  bool `json:"Running"`
			ExitCode int  `json:"ExitCode"`
		} `json:"State"`
	}
	if err := json.Unmarshal(b, &rows); err != nil {
		return nil, fmt.Errorf("parse docker inspect: %w", err)
	}
	infos := make([]Info, len(rows))
	for i, r := range rows {
		infos[i] = Info{ID: r.ID, Labels: r.Config.Labels, Running: r.State.Running, ExitCode: r.State.ExitCode}
	}
	return infos, nil
}
