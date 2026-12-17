package tbcli

import (
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"
	"text/tabwriter"
	"text/template"
	"time"
)

// parseDuration accepts Go durations (90m, 4h30m) plus days and weeks (2d,
// 1w) and plain numbers as hours ("4" = 4h).
func parseDuration(s string) (time.Duration, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" {
		return 0, fmt.Errorf("empty duration")
	}
	if n, err := strconv.ParseFloat(s, 64); err == nil {
		if n < 0 {
			return 0, fmt.Errorf("negative duration %q", s)
		}
		return time.Duration(n * float64(time.Hour)), nil
	}
	var total time.Duration
	rest := s
	for rest != "" {
		i := 0
		for i < len(rest) && (rest[i] >= '0' && rest[i] <= '9' || rest[i] == '.') {
			i++
		}
		j := i
		for j < len(rest) && (rest[j] < '0' || rest[j] > '9') && rest[j] != '.' {
			j++
		}
		if i == 0 || j == i {
			return 0, fmt.Errorf("invalid duration %q (examples: 30m, 4h, 2d, 1w)", s)
		}
		n, err := strconv.ParseFloat(rest[:i], 64)
		if err != nil {
			return 0, fmt.Errorf("invalid duration %q", s)
		}
		var unit time.Duration
		switch rest[i:j] {
		case "w":
			unit = 7 * 24 * time.Hour
		case "d":
			unit = 24 * time.Hour
		case "h":
			unit = time.Hour
		case "m":
			unit = time.Minute
		case "s":
			unit = time.Second
		default:
			return 0, fmt.Errorf("invalid duration unit %q in %q (use w, d, h, m, s)", rest[i:j], s)
		}
		total += time.Duration(n * float64(unit))
		rest = rest[j:]
	}
	return total, nil
}

// ttlHours converts a TTL flag to whole hours (rounded up); "0", "never" and
// "none" mean no expiry.
func ttlHours(s string) (int, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "0", "never", "none":
		return 0, nil
	}
	d, err := parseDuration(s)
	if err != nil {
		return 0, err
	}
	if d <= 0 {
		return 0, nil
	}
	return int(math.Ceil(d.Hours())), nil
}

// parseSize parses "4G", "512M", "1T", "4GiB" into units of unitMB MiB
// (1 = MiB, 1024 = GiB), rounding up. A plain number is already in that unit.
func parseSize(s string, unitMB int64) (int, error) {
	t := strings.TrimSpace(strings.ToLower(s))
	t = strings.TrimSuffix(strings.TrimSuffix(t, "ib"), "b")
	if t == "" {
		return 0, fmt.Errorf("invalid size %q", s)
	}
	mult := unitMB // plain number: already in the target unit
	switch t[len(t)-1] {
	case 'm':
		mult, t = 1, t[:len(t)-1]
	case 'g':
		mult, t = 1024, t[:len(t)-1]
	case 't':
		mult, t = 1024*1024, t[:len(t)-1]
	}
	n, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
	if err != nil || n < 0 || math.IsInf(n, 0) || math.IsNaN(n) {
		return 0, fmt.Errorf("invalid size %q (examples: 4G, 512M)", s)
	}
	mb := n * float64(mult)
	return int(math.Ceil(mb / float64(unitMB))), nil
}

// humanDuration formats d compactly: 3d4h, 2h15m, 45m, 30s.
func humanDuration(d time.Duration) string {
	neg := d < 0
	if neg {
		d = -d
	}
	var s string
	switch {
	case d >= 24*time.Hour:
		s = fmt.Sprintf("%dd%dh", int(d.Hours())/24, int(d.Hours())%24)
	case d >= time.Hour:
		s = fmt.Sprintf("%dh%dm", int(d.Hours()), int(d.Minutes())%60)
	case d >= time.Minute:
		s = fmt.Sprintf("%dm", int(d.Minutes()))
	default:
		s = fmt.Sprintf("%ds", int(d.Seconds()))
	}
	if neg {
		return "-" + s
	}
	return s
}

func expiresIn(d *Device, now time.Time) string {
	if d.ExpiresAt == nil {
		return "never"
	}
	left := d.ExpiresAt.Sub(now)
	if left <= 0 {
		return "expired"
	}
	return "in " + humanDuration(left)
}

func ramString(mb int) string {
	if mb >= 1024 && mb%1024 == 0 {
		return fmt.Sprintf("%dG", mb/1024)
	}
	if mb >= 1024 {
		return fmt.Sprintf("%.1fG", float64(mb)/1024)
	}
	return fmt.Sprintf("%dM", mb)
}

func resString(r Resources) string {
	return fmt.Sprintf("%d vCPU, %s RAM, %dG disk", r.VCPUs, ramString(r.RAMMB), r.StorageGB)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// stateString combines state and readiness for tables.
func stateString(d *Device) string {
	switch {
	case d.StartPending != nil:
		return "starting soon"
	case d.Power == "stopped" && d.Preempted != nil:
		return "preempted"
	case d.State == "running" && d.Ready:
		return "ready"
	case d.State == "running":
		return "booting"
	}
	return d.State
}

func newTable(w io.Writer) *tabwriter.Writer {
	return tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// formatDevice renders --format templates, e.g.
// '{{.Host}} {{(.Service "ssh").Port}} {{.User}}'.
func formatDevice(w io.Writer, format string, d *Device) error {
	t, err := template.New("format").Option("missingkey=error").Parse(format)
	if err != nil {
		return usageErrorf("--format: %v", err)
	}
	if err := t.Execute(w, d); err != nil {
		return usageErrorf("--format: %v", err)
	}
	if !strings.HasSuffix(format, "\n") {
		fmt.Fprintln(w)
	}
	return nil
}
