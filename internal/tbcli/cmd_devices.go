package tbcli

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"time"
)

const defaultWaitTimeout = 20 * time.Minute

// stringList is a repeatable (and comma-separated) string flag.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			*s = append(*s, p)
		}
	}
	return nil
}

// optBool is a flag that remembers whether it was set (tri-state).
type optBool struct {
	set, val bool
}

func (b *optBool) String() string   { return fmt.Sprint(b.val) }
func (b *optBool) IsBoolFlag() bool { return true }
func (b *optBool) Set(v string) error {
	switch strings.ToLower(v) {
	case "true", "1", "yes", "on":
		b.val = true
	case "false", "0", "no", "off":
		b.val = false
	default:
		return fmt.Errorf("invalid boolean %q", v)
	}
	b.set = true
	return nil
}

func cmdTemplates(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	family := fs.String("family", "", "only templates of this family (linux, windows, android, browser, ...)")
	if err := mustNoArgs(fs, args); err != nil {
		return err
	}
	cl, err := cx.client()
	if err != nil {
		return err
	}
	list, raw, err := cl.Templates(cx.ctx)
	if err != nil {
		return err
	}
	if cx.json && *family == "" {
		return cx.printJSON(raw)
	}
	var out []Template
	for _, t := range list {
		if *family == "" || strings.EqualFold(t.Family, *family) {
			out = append(out, t)
		}
	}
	if cx.json {
		return cx.printJSONValue(out)
	}
	tw := newTable(cx.Stdout)
	fmt.Fprintln(tw, "ID\tNAME\tFAMILY\tDEFAULT RESOURCES\tDRIVERS")
	for _, t := range out {
		drivers := strings.Join(t.AvailableDrivers, ",")
		if drivers == "" {
			drivers = "(no node available)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n", t.ID, t.Name, t.Family, resString(t.DefaultResources), drivers)
	}
	return tw.Flush()
}

// randomName returns "<template>-<6 random chars>" for unnamed devices.
func randomName(templateID string) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, 6)
	rand.Read(b)
	for i := range b {
		b[i] = alphabet[int(b[i])%len(alphabet)]
	}
	prefix := strings.Trim(strings.ToLower(templateID), "-")
	if len(prefix) > 40 {
		prefix = prefix[:40]
	}
	return prefix + "-" + string(b)
}

// findTemplate resolves a template by ID or (case-insensitive) name.
func findTemplate(list []Template, arg string) (*Template, error) {
	for i := range list {
		if list[i].ID == arg {
			return &list[i], nil
		}
	}
	for i := range list {
		if strings.EqualFold(list[i].ID, arg) || strings.EqualFold(list[i].Name, arg) {
			return &list[i], nil
		}
	}
	var similar []string
	key := strings.ToLower(arg)
	if f := strings.FieldsFunc(key, func(r rune) bool { return r == '-' || r == ' ' || r == '_' }); len(f) > 0 {
		key = f[0]
	}
	for _, t := range list {
		if strings.Contains(strings.ToLower(t.ID), key) || strings.Contains(strings.ToLower(t.Name), key) {
			similar = append(similar, t.ID)
		}
	}
	msg := fmt.Sprintf("no template %q", arg)
	if len(similar) > 0 {
		msg += " (did you mean: " + strings.Join(similar, ", ") + "?)"
	}
	return nil, notFoundf("%s; see 'tb templates'", msg)
}

func cmdCreate(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	name := fs.String("name", "", "device name; the hostname is derived from it (default: <template>-<random>)")
	ttl := fs.String("ttl", "", "lifetime, e.g. 4h, 90m, 2d (rounded up to hours; 0 = never)")
	vcpus := fs.Int("vcpus", 0, "virtual CPUs (default: template default)")
	cpuCap := fs.Int("cpu-cap", 0, "CPU cap in percent of the node")
	ram := fs.String("ram", "", "RAM, e.g. 4G or 512M (plain number = MiB)")
	disk := fs.String("disk", "", "disk size, e.g. 40G (plain number = GiB)")
	node := fs.String("node", "", "node name or ID (default: chosen by the scheduler)")
	driver := fs.String("driver", "", "driver (default: chosen by the scheduler)")
	network := fs.String("network", "", "network policy: internet (default) or offline")
	exposure := fs.String("exposure", "", "exposure: public (default), tailscale or none")
	var services, allow, params stringList
	fs.Var(&services, "service", "service to expose (repeatable or comma-separated: ssh,rdp,vnc,adb,http,https)")
	fs.Var(&allow, "allow", "allowed source IP/CIDR (repeatable)")
	fs.Var(&params, "param", "template parameter key=value (repeatable)")
	var gpu optBool
	fs.Var(&gpu, "gpu", "share the node's GPU (--gpu=false to disable; default: template default)")
	licensePool := fs.String("license-pool", "", "Windows license pool")
	stopped := fs.Bool("stopped", false, "create powered off")
	folder := fs.String("folder", "", "put the device into this folder (name or ID)")
	var tags stringList
	fs.Var(&tags, "tag", "tag for the device (repeatable or comma-separated)")
	priority := fs.String("priority", "", "priority: low, normal, high or critical (admins); default: the folder's, else normal")
	preempt := fs.Bool("preempt", false, "stop running devices with a lower priority if no node has room (asks on a terminal)")
	wait := fs.Bool("wait", false, "wait until the device is ready")
	timeout := fs.Duration("timeout", defaultWaitTimeout, "maximum time to wait with --wait")
	format := fs.String("format", "", "print the device with a Go template, e.g. '{{.ID}}'")
	quiet := fs.Bool("quiet", false, "print only the device ID")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErrorf("usage: tb create <template> [flags] (see 'tb templates')")
	}
	cl, err := cx.client()
	if err != nil {
		return err
	}
	templates, _, err := cl.Templates(cx.ctx)
	if err != nil {
		return err
	}
	tpl, err := findTemplate(templates, pos[0])
	if err != nil {
		return err
	}
	if *name == "" {
		*name = randomName(tpl.ID)
	}
	req := &CreateDeviceRequest{Name: *name, TemplateID: tpl.ID, Driver: *driver, NetworkPolicy: *network, Exposure: *exposure, Allowlist: allow}
	if *ttl != "" {
		if req.TTLHours, err = ttlHours(*ttl); err != nil {
			return usageErrorf("--ttl: %v", err)
		}
	}
	if *vcpus != 0 || *cpuCap != 0 || *ram != "" || *disk != "" {
		r := &Resources{VCPUs: *vcpus, CPUCapPercent: *cpuCap}
		if *ram != "" {
			if r.RAMMB, err = parseSize(*ram, 1); err != nil {
				return usageErrorf("--ram: %v", err)
			}
		}
		if *disk != "" {
			if r.StorageGB, err = parseSize(*disk, 1024); err != nil {
				return usageErrorf("--disk: %v", err)
			}
		}
		req.Resources = r
	}
	if *node != "" {
		opts, err := cl.CreateOptions(cx.ctx)
		if err != nil {
			return err
		}
		for _, n := range opts.Nodes {
			if n.ID == *node || strings.EqualFold(n.Name, *node) {
				req.NodeID = n.ID
			}
		}
		if req.NodeID == "" {
			var names []string
			for _, n := range opts.Nodes {
				names = append(names, n.Name)
			}
			return notFoundf("no node %q (nodes: %s)", *node, strings.Join(names, ", "))
		}
	}
	if len(services) > 0 {
		s := []string(services)
		req.Services = &s
	}
	if len(params) > 0 {
		req.Params = map[string]string{}
		for _, p := range params {
			k, v, ok := strings.Cut(p, "=")
			if !ok || k == "" {
				return usageErrorf("--param %q: want key=value", p)
			}
			req.Params[k] = v
		}
	}
	if gpu.set {
		req.GPU = &gpu.val
	}
	if *licensePool != "" {
		req.License = &LicenseRequest{Mode: "pool", Pool: *licensePool}
	}
	if *stopped {
		req.Power = "stopped"
		if *wait {
			return usageErrorf("--wait and --stopped don't go together")
		}
	}
	if *folder != "" {
		f, err := cx.folderByRef(*folder)
		if err != nil {
			return err
		}
		req.FolderID = f.ID
	}
	req.Tags = tags
	if *priority != "" {
		if !validPriority(*priority) {
			return usageErrorf("--priority must be %s", strings.Join(priorityNames, ", "))
		}
		req.Priority = strings.ToLower(*priority)
	}
	req.Preempt = *preempt
	d, err := cl.CreateDevice(cx.ctx, req)
	if err != nil && !req.Preempt && cx.retryPreempt(err) {
		req.Preempt = true
		d, err = cl.CreateDevice(cx.ctx, req)
	}
	if err != nil {
		var ae *APIError
		if errors.As(err, &ae) && ae.Code == "validation" && strings.Contains(ae.Message, "ttl_hours") {
			ae.Message += " (use --ttl, e.g. --ttl 4h)"
		}
		return err
	}
	cx.setLastDevice(d.ID)
	if !*quiet && !cx.json && *format == "" {
		fmt.Fprintf(cx.Stderr, "Created device %s (%s) from %s, expires %s.\n", d.Name, d.ID, tpl.Name, expiresIn(d, time.Now()))
	}
	if *wait {
		if d, err = cx.waitReady(d, *timeout, *quiet); err != nil {
			return err
		}
	}
	switch {
	case *quiet:
		fmt.Fprintln(cx.Stdout, d.ID)
		return nil
	case cx.json:
		return cx.printJSON(d.Raw)
	case *format != "":
		return formatDevice(cx.Stdout, *format, d)
	}
	if !*wait {
		fmt.Fprintf(cx.Stdout, "%s\n", d.ID)
		fmt.Fprintln(cx.Stderr, "Run 'tb wait' to wait until it is ready, 'tb ssh' to log in.")
		return nil
	}
	return cx.printDevice(d, false)
}

func cmdList(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	mine := fs.Bool("mine", false, "admins: only own devices")
	quiet := fs.Bool("q", false, "print only IDs")
	format := fs.String("format", "", "print each device with a Go template")
	folder := fs.String("folder", "", "only devices in this folder (name or ID; none = unfiled)")
	var tags stringList
	fs.Var(&tags, "tag", "only devices with this tag (repeatable: all must match)")
	if err := mustNoArgs(fs, args); err != nil {
		return err
	}
	cl, err := cx.client()
	if err != nil {
		return err
	}
	list, raw, err := cl.DevicesFiltered(cx.ctx, *mine, DeviceFilter{Folder: *folder, Tags: tags})
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	sort.SliceStable(list, func(i, j int) bool { return list[i].CreatedAt.Before(list[j].CreatedAt) })
	if *quiet || *format != "" {
		for i := range list {
			if *quiet {
				fmt.Fprintln(cx.Stdout, list[i].ID)
			} else if err := formatDevice(cx.Stdout, *format, &list[i]); err != nil {
				return err
			}
		}
		return nil
	}
	owners := map[string]bool{}
	for _, d := range list {
		owners[d.Owner.Username] = true
	}
	showOwner := len(owners) > 1
	showFolder, showTags, showPrio := false, false, false
	for _, d := range list {
		showFolder = showFolder || d.Folder != nil
		showTags = showTags || len(d.Tags) > 0
		showPrio = showPrio || (d.EffectivePriority != "" && d.EffectivePriority != "normal")
	}
	tw := newTable(cx.Stdout)
	hdr := "ID\tNAME\tTEMPLATE\tSTATE\tNODE\tRESOURCES\tEXPIRES"
	for _, opt := range []struct {
		show bool
		name string
	}{{showFolder, "FOLDER"}, {showPrio, "PRIORITY"}, {showTags, "TAGS"}, {showOwner, "OWNER"}} {
		if opt.show {
			hdr += "\t" + opt.name
		}
	}
	fmt.Fprintln(tw, hdr)
	now := time.Now()
	for i := range list {
		d := &list[i]
		node := "-"
		if d.Node != nil {
			node = d.Node.Name
		}
		line := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s\t%s", shortID(d.ID), d.Name, d.Template.ID, stateString(d), node, resString(d.Resources), expiresIn(d, now))
		if showFolder {
			line += "\t" + orDash(folderName(d))
		}
		if showPrio {
			line += "\t" + orDash(d.EffectivePriority)
		}
		if showTags {
			line += "\t" + orDash(strings.Join(d.Tags, ","))
		}
		if showOwner {
			line += "\t" + d.Owner.Username
		}
		fmt.Fprintln(tw, line)
	}
	if len(list) == 0 {
		fmt.Fprintln(cx.Stderr, "No devices. Create one with 'tb create <template>'.")
		return nil
	}
	return tw.Flush()
}

func cmdShow(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	showPassword := fs.Bool("show-password", false, "print passwords instead of hiding them")
	format := fs.String("format", "", "print the device with a Go template, e.g. '{{.Host}} {{(.Service \"ssh\").Port}}'")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, err := oneDeviceArg(pos)
	if err != nil {
		return err
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	switch {
	case cx.json:
		return cx.printJSON(d.Raw)
	case *format != "":
		return formatDevice(cx.Stdout, *format, d)
	}
	return cx.printDevice(d, *showPassword)
}

// printDevice prints the human-readable device view.
func (cx *cmdCtx) printDevice(d *Device, showPassword bool) error {
	tw := newTable(cx.Stdout)
	row := func(k, v string) { fmt.Fprintf(tw, "%s:\t%s\n", k, v) }
	row("Name", d.Name)
	row("ID", d.ID)
	row("Template", fmt.Sprintf("%s (%s)", d.Template.Name, d.Template.ID))
	row("Owner", d.Owner.Username)
	state := stateString(d)
	if d.StatusMessage != "" {
		state += " - " + d.StatusMessage
	}
	row("State", state)
	row("Power", d.Power)
	if d.Node != nil {
		row("Node", fmt.Sprintf("%s (%s)", d.Node.Name, d.Driver))
	}
	row("Resources", resString(d.Resources))
	if d.Folder != nil {
		row("Folder", d.Folder.Name)
	}
	if len(d.Tags) > 0 {
		row("Tags", strings.Join(d.Tags, ", "))
	}
	if d.EffectivePriority != "" {
		prio := d.EffectivePriority
		if d.Priority == "" && prio != "normal" {
			prio += " (from its folder)"
		}
		row("Priority", prio)
	}
	if d.Preempted != nil {
		row("Preempted", fmt.Sprintf("stopped %s: %s", d.Preempted.At.Local().Format("2006-01-02 15:04"), d.Preempted.Reason))
	}
	if d.StartPending != nil {
		row("Start", "waiting for stopped devices to shut down (until "+d.StartPending.Deadline.Local().Format("15:04")+")")
	}
	row("Host", d.Host())
	if d.NetworkPolicy != "" {
		row("Network", d.NetworkPolicy+", exposure "+d.Exposure)
	}
	exp := expiresIn(d, time.Now())
	if d.ExpiresAt != nil {
		exp += " (" + d.ExpiresAt.Local().Format("2006-01-02 15:04") + ")"
	}
	row("Expires", exp)
	if d.PasswordReset.Pending {
		msg := "new password not active yet"
		if d.PasswordReset.Error != "" {
			msg += ": " + d.PasswordReset.Error
		}
		row("Password", msg)
	}
	if n := len(d.Backups.Items); n > 0 {
		row("Backups", fmt.Sprintf("%d (tb backup list)", n))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if len(d.Services) == 0 {
		return nil
	}
	fmt.Fprintln(cx.Stdout)
	tw = newTable(cx.Stdout)
	fmt.Fprintln(tw, "SERVICE\tCONNECT\tUSER\tPASSWORD")
	for _, s := range d.Services {
		pw := s.Password
		if pw != "" && !showPassword {
			pw = "(hidden, --show-password)"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Name, s.Connect, orDash(s.Username), orDash(pw))
	}
	return tw.Flush()
}

func cmdWait(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	timeout := fs.Duration("timeout", defaultWaitTimeout, "maximum time to wait")
	quiet := fs.Bool("quiet", false, "don't print progress")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, err := oneDeviceArg(pos)
	if err != nil {
		return err
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	if d, err = cx.waitReady(d, *timeout, *quiet); err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	if !*quiet {
		fmt.Fprintf(cx.Stdout, "%s is ready.\n", d.Name)
	}
	return nil
}

func readyCheck(d *Device) (bool, error) {
	if d.Failed() {
		return false, &exitError{code: ExitDeviceFailed, err: fmt.Errorf("device %s is %s: %s", d.Name, d.State, orDash(d.StatusMessage))}
	}
	if d.Power == "stopped" {
		return false, &exitError{code: ExitConflict, err: fmt.Errorf("device %s is powered off (tb start %s)", d.Name, d.Name)}
	}
	return d.State == "running" && d.Ready, nil
}

func stoppedCheck(d *Device) (bool, error) {
	if d.Failed() {
		return false, &exitError{code: ExitDeviceFailed, err: fmt.Errorf("device %s is %s: %s", d.Name, d.State, orDash(d.StatusMessage))}
	}
	return d.State == "stopped", nil
}

func (cx *cmdCtx) waitReady(d *Device, timeout time.Duration, quiet bool) (*Device, error) {
	return cx.waitFor(d, timeout, "ready", quiet, readyCheck)
}

// waitFor polls the device until done reports true, done fails, the device
// disappears or timeout passes. Network errors are retried.
func (cx *cmdCtx) waitFor(d *Device, timeout time.Duration, what string, quiet bool, done func(*Device) (bool, error)) (*Device, error) {
	cl, err := cx.client()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(cx.ctx, timeout)
	defer cancel()
	lastStatus := ""
	for {
		ok, err := done(d)
		if err != nil || ok {
			return d, err
		}
		if status := d.State + ": " + d.StatusMessage; status != lastStatus && !quiet {
			fmt.Fprintf(cx.Stderr, "  %s %s\n", d.Name, strings.TrimSuffix(status, ": "))
			lastStatus = status
		}
		select {
		case <-ctx.Done():
			if cx.ctx.Err() != nil {
				return d, cx.ctx.Err()
			}
			return d, &exitError{code: ExitTimeout, err: fmt.Errorf("timed out after %s waiting for %s to be %s (state %s)", timeout, d.Name, what, stateString(d))}
		case <-time.After(cx.PollInterval):
		}
		nd, err := cl.Device(ctx, d.ID)
		switch {
		case IsNotFound(err):
			return d, &exitError{code: ExitDeviceFailed, err: fmt.Errorf("device %s was deleted", d.Name)}
		case err != nil:
			var ae *APIError
			if errors.As(err, &ae) && ae.Status < 500 {
				return d, err
			}
			if ctx.Err() == nil && !quiet {
				fmt.Fprintln(cx.Stderr, "tb: retrying:", err)
			}
		default:
			d = nd
		}
	}
}

func folderName(d *Device) string {
	if d.Folder == nil {
		return ""
	}
	return d.Folder.Name
}

func setPower(cx *cmdCtx, args []string, power string) error {
	fs := cx.flags(true)
	preempt := fs.Bool("preempt", false, "start: stop running devices with a lower priority if the node has no room (asks on a terminal)")
	wait := fs.Bool("wait", false, "wait until the device is ready (start) or stopped (stop)")
	timeout := fs.Duration("timeout", defaultWaitTimeout, "maximum time to wait")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, err := oneDeviceArg(pos)
	if err != nil {
		return err
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	if d, err = cx.setDevicePower(d, power, *preempt); err != nil {
		return err
	}
	if *wait {
		check := readyCheck
		if power == "stopped" {
			check = stoppedCheck
		}
		if d, err = cx.waitFor(d, *timeout, map[string]string{"running": "ready", "stopped": "stopped"}[power], false, check); err != nil {
			return err
		}
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	verb := map[string]string{"running": "Starting", "stopped": "Stopping"}[power]
	if d.StartPending != nil {
		verb = "Starting (after the stopped devices have shut down)"
	}
	if *wait {
		verb = map[string]string{"running": "Started", "stopped": "Stopped"}[power]
	}
	fmt.Fprintf(cx.Stdout, "%s %s.\n", verb, d.Name)
	return nil
}

// setDevicePower turns a device on or off. If a start fails for lack of
// capacity, it offers to stop devices with a lower priority.
func (cx *cmdCtx) setDevicePower(d *Device, power string, preempt bool) (*Device, error) {
	body := map[string]any{"power": power}
	if preempt && power == "running" {
		body["preempt"] = true
	}
	nd, err := cx.cl.UpdateDevice(cx.ctx, d.ID, body)
	if err != nil && power == "running" && !preempt && cx.retryPreempt(err) {
		body["preempt"] = true
		nd, err = cx.cl.UpdateDevice(cx.ctx, d.ID, body)
	}
	return nd, err
}

func cmdStart(cx *cmdCtx, args []string) error { return setPower(cx, args, "running") }
func cmdStop(cx *cmdCtx, args []string) error  { return setPower(cx, args, "stopped") }

func cmdRestart(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	wait := fs.Bool("wait", false, "wait until the device is ready again")
	preempt := fs.Bool("preempt", false, "stop running devices with a lower priority if the node has no room")
	timeout := fs.Duration("timeout", defaultWaitTimeout, "maximum time to wait for each step")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, err := oneDeviceArg(pos)
	if err != nil {
		return err
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	if d.Power != "stopped" {
		if d, err = cx.cl.UpdateDevice(cx.ctx, d.ID, map[string]any{"power": "stopped"}); err != nil {
			return err
		}
		if d, err = cx.waitFor(d, *timeout, "stopped", false, stoppedCheck); err != nil {
			return err
		}
	}
	if d, err = cx.setDevicePower(d, "running", *preempt); err != nil {
		return err
	}
	if *wait {
		if d, err = cx.waitReady(d, *timeout, false); err != nil {
			return err
		}
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	fmt.Fprintf(cx.Stdout, "Restarted %s.\n", d.Name)
	return nil
}

// newTTL computes ttl_hours (counted from creation) so the device lives
// extra longer than now or its current expiry, whichever is later.
func newTTL(d *Device, extra time.Duration, now time.Time, fromNow bool) (int, error) {
	base := now
	if !fromNow {
		if d.ExpiresAt == nil {
			return 0, &exitError{code: ExitConflict, err: fmt.Errorf("device %s doesn't expire; use --from-now to give it an expiry", d.Name)}
		}
		if d.ExpiresAt.After(now) {
			base = *d.ExpiresAt
		}
	}
	h := int(math.Ceil(base.Add(extra).Sub(d.CreatedAt).Hours()))
	if h < 1 {
		h = 1
	}
	return h, nil
}

func cmdExtend(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	fromNow := fs.Bool("from-now", false, "set the expiry to now + duration instead of adding to the current expiry")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	var arg, dur string
	switch len(pos) {
	case 1:
		dur = pos[0]
	case 2:
		arg, dur = pos[0], pos[1]
	default:
		return usageErrorf("usage: tb extend [<device>] <duration>")
	}
	extra, err := parseDuration(dur)
	if err != nil {
		return usageErrorf("%v", err)
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	if d.Shared {
		// Recipients (managers) may only postpone, within the owner's limit.
		if *fromNow {
			return usageErrorf("--from-now needs the owner's rights; %s is shared with you", d.Name)
		}
		if d, err = cx.cl.Extend(cx.ctx, d.ID, int(math.Ceil(extra.Hours()))); err != nil {
			return err
		}
	} else {
		ttl, err := newTTL(d, extra, time.Now(), *fromNow)
		if err != nil {
			return err
		}
		if d, err = cx.cl.UpdateDevice(cx.ctx, d.ID, map[string]any{"ttl_hours": ttl}); err != nil {
			return err
		}
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	fmt.Fprintf(cx.Stdout, "%s now expires %s.\n", d.Name, expiresIn(d, time.Now()))
	return nil
}

func cmdRm(cx *cmdCtx, args []string) error {
	fs := cx.flags(false)
	yes := fs.Bool("yes", false, "don't ask for confirmation")
	fs.BoolVar(yes, "y", false, "short for --yes")
	ignoreMissing := fs.Bool("ignore-missing", false, "succeed if a device doesn't exist (idempotent CI cleanup)")
	wait := fs.Bool("wait", false, "wait until the devices are gone")
	timeout := fs.Duration("timeout", 10*time.Minute, "maximum time to wait with --wait")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) == 0 {
		pos = []string{""}
	}
	var devs []*Device
	for _, a := range pos {
		d, err := cx.device(a)
		if err != nil {
			if *ignoreMissing && exitCode(err) == ExitNotFound {
				fmt.Fprintf(cx.Stderr, "tb: %v, skipping\n", err)
				continue
			}
			return err
		}
		devs = append(devs, d)
	}
	if len(devs) == 0 {
		return nil
	}
	if !*yes {
		var names []string
		for _, d := range devs {
			names = append(names, d.Name)
		}
		ok, err := cx.confirm("Delete " + strings.Join(names, ", ") + "? Everything on it is lost.")
		if err != nil {
			return err
		}
		if !ok {
			return &exitError{code: ExitError, err: errors.New("aborted")}
		}
	}
	for _, d := range devs {
		if err := cx.cl.DeleteDevice(cx.ctx, d.ID); err != nil {
			if !(*ignoreMissing && IsNotFound(err)) {
				return fmt.Errorf("deleting %s: %w", d.Name, err)
			}
		}
		if cx.lastDevice() == d.ID {
			cx.setLastDevice("")
		}
		cx.forgetHostKeys(d.ID)
		fmt.Fprintf(cx.Stdout, "Deleting %s (%s).\n", d.Name, d.ID)
	}
	if *wait {
		ctx, cancel := context.WithTimeout(cx.ctx, *timeout)
		defer cancel()
		for _, d := range devs {
			for {
				_, err := cx.cl.Device(ctx, d.ID)
				if IsNotFound(err) {
					break
				}
				select {
				case <-ctx.Done():
					return &exitError{code: ExitTimeout, err: fmt.Errorf("timed out waiting for %s to be deleted", d.Name)}
				case <-time.After(cx.PollInterval):
				}
			}
		}
	}
	return nil
}

// forgetHostKeys removes the per-device known_hosts file tb ssh keeps.
func (cx *cmdCtx) forgetHostKeys(id string) {
	if p, err := cx.knownHostsFile(id); err == nil {
		os.Remove(p)
	}
}

func (cx *cmdCtx) printJSONValue(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return cx.printJSON(b)
}
