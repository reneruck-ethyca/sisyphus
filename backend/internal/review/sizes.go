package review

import (
	"fmt"
	"io"
	"math"
	"path/filepath"
	"slices"
	"text/tabwriter"

	"github.com/reneruck/sisyphus/internal/jsonfile"
)

// SizeReport prints the peak memory recorded per agent vendor and per repo's stack,
// with a suggested size (p95 rounded up to 0.5 GiB) to set review.memory from.
func SizeReport(dir string, w io.Writer) error {
	var st store
	if err := jsonfile.Load(filepath.Join(dir, "reviews.json"), &st); err != nil {
		return err
	}
	peaks := map[string][]int64{}
	add := func(group string, b int64) {
		if b > 0 {
			peaks[group] = append(peaks[group], b)
		}
	}
	for _, runs := range st.Runs {
		for _, r := range runs {
			repo := r.Job.PR.Repo
			one := func(vendor string, m *MemPeak) {
				if m == nil {
					return
				}
				if vendor == "" {
					vendor = "claude"
				}
				add("agent "+vendor, m.Agent)
				if repo != "" {
					add("stack "+repo, m.Stack)
				}
			}
			if len(r.Nodes) == 0 {
				one(r.Job.Agent.Vendor, r.Mem)
			}
			for _, n := range r.Nodes {
				one(n.Agent.Vendor, n.Mem)
			}
		}
	}
	if len(peaks) == 0 {
		_, err := fmt.Fprintln(w, "no memory recorded yet")
		return err
	}
	groups := make([]string, 0, len(peaks))
	for g := range peaks {
		groups = append(groups, g)
	}
	slices.Sort(groups)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "group\truns\tp50\tp95\tmax\tsuggest")
	for _, g := range groups {
		p := peaks[g]
		slices.Sort(p)
		p95 := nearestRank(p, 95)
		fmt.Fprintf(tw, "%s\t%d\t%.1f\t%.1f\t%.1f\t%.1f\n", g, len(p), toGiB(nearestRank(p, 50)), toGiB(p95), toGiB(p[len(p)-1]),
			math.Ceil(toGiB(p95)*2)/2)
	}
	return tw.Flush()
}

func toGiB(b int64) float64 { return float64(b) / (1 << 30) }

// nearestRank is the nearest-rank percentile of sorted p.
func nearestRank(p []int64, pct int) int64 {
	return p[int(math.Ceil(float64(pct)/100*float64(len(p))))-1]
}
