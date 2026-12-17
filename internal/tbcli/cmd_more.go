package tbcli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// Commands for sharing, resize, off-node backups, personal templates, moves
// and node draining.

// subcommand runs one of subs ("name" -> args synopsis, run) or prints help.
type subcommand struct {
	name, args, summary string
	aliases             []string
	run                 func(cx *cmdCtx, args []string) error
}

func runSub(cx *cmdCtx, group, summary string, subs []subcommand, args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprintf(cx.Stderr, "Usage: tb %s <subcommand> ...\n\n", group)
		for _, s := range subs {
			fmt.Fprintf(cx.Stderr, "  %-8s %s\n           %s\n", s.name, s.args, s.summary)
		}
		fmt.Fprintf(cx.Stderr, "\nRun 'tb %s <subcommand> -h' for flags.\n", group)
		if len(args) == 0 {
			return silentExit(ExitUsage)
		}
		return nil
	}
	var names []string
	for _, s := range subs {
		names = append(names, s.name)
		if s.name == args[0] || contains(s.aliases, args[0]) {
			cx.cmd = &command{name: group + " " + s.name, args: s.args, summary: s.summary}
			return s.run(cx, args[1:])
		}
	}
	return usageErrorf("unknown %s subcommand %q (%s)", group, args[0], strings.Join(names, ", "))
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func (cx *cmdCtx) aborted() error { return &exitError{code: ExitError, err: fmt.Errorf("aborted")} }

// ---------------------------------------------------------------- resize

func cmdResize(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	vcpus := fs.Int("vcpus", 0, "virtual CPUs")
	cpuCap := fs.Int("cpu-cap", -1, "CPU cap in percent of the node (0 = none)")
	ram := fs.String("ram", "", "RAM, e.g. 8G (plain number = MiB)")
	disk := fs.String("disk", "", "disk size, e.g. 200G (plain number = GiB; can only grow)")
	apply := fs.String("apply", "auto", "auto (live if possible), next_restart or restart")
	preempt := fs.Bool("preempt", false, "stop running devices with a lower priority if the node lacks the RAM")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, err := oneDeviceArg(pos)
	if err != nil {
		return err
	}
	body := map[string]any{"apply": *apply}
	if *vcpus > 0 {
		body["vcpus"] = *vcpus
	}
	if *cpuCap >= 0 {
		body["cpu_cap_percent"] = *cpuCap
	}
	if *ram != "" {
		mb, err := parseSize(*ram, 1)
		if err != nil {
			return usageErrorf("--ram: %v", err)
		}
		body["ram_mb"] = mb
	}
	if *disk != "" {
		gb, err := parseSize(*disk, 1024)
		if err != nil {
			return usageErrorf("--disk: %v", err)
		}
		body["storage_gb"] = gb
	}
	if len(body) == 1 {
		return usageErrorf("nothing to change: pass --vcpus, --ram, --disk or --cpu-cap")
	}
	switch *apply {
	case "auto", "next_restart", "restart":
	default:
		return usageErrorf("--apply must be auto, next_restart or restart")
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	if *preempt {
		body["preempt"] = true
	}
	nd, err := cx.cl.Resize(cx.ctx, d.ID, body)
	if err != nil && !*preempt && cx.retryPreempt(err) {
		body["preempt"] = true
		nd, err = cx.cl.Resize(cx.ctx, d.ID, body)
	}
	if err != nil {
		return err
	}
	d = nd
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	msg := "now has"
	if *apply == "next_restart" {
		msg = "gets at its next restart"
	} else if *apply == "restart" {
		msg = "is restarted to get"
	}
	fmt.Fprintf(cx.Stdout, "%s %s %s.\n", d.Name, msg, resString(d.Resources))
	return nil
}

// ---------------------------------------------------------------- sharing

func cmdShare(cx *cmdCtx, args []string) error {
	return runSub(cx, "share", "share devices with other users", []subcommand{
		{name: "add", args: "[<device>] <user> [--role viewer|user|manager]", summary: "share a device or change a user's role", run: shareAdd},
		{name: "rm", aliases: []string{"remove", "delete"}, args: "[<device>] <user>", summary: "remove a share (your own name: leave a shared device)", run: shareRm},
		{name: "ls", aliases: []string{"list"}, args: "[<device>]", summary: "list who a device is shared with", run: shareLs},
	}, args)
}

func shareAdd(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	role := fs.String("role", "user", "viewer (status only), user (+ credentials, console, power) or manager (+ extend, backups, rename)")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, who, err := deviceAndOne(pos, "user")
	if err != nil {
		return err
	}
	if *role != "viewer" && *role != "user" && *role != "manager" {
		return usageErrorf("--role must be viewer, user or manager")
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	shares, raw, err := cx.cl.Share(cx.ctx, d.ID, who, *role)
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	fmt.Fprintf(cx.Stdout, "%s is shared with %s as %s (%d share(s)).\n", d.Name, who, *role, len(shares))
	return nil
}

func shareRm(cx *cmdCtx, args []string) error {
	fs := cx.flags(false)
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, who, err := deviceAndOne(pos, "user")
	if err != nil {
		return err
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	var userID string
	if d.Shared {
		// Recipients can only leave: the share list is the owner's.
		me, _, err := cx.cl.Me(cx.ctx)
		if err != nil {
			return err
		}
		if !strings.EqualFold(who, me.Username) && who != me.ID {
			return usageErrorf("%s is shared with you: you can only remove yourself (tb share rm %s %s)", d.Name, d.Name, me.Username)
		}
		userID = me.ID
	} else {
		shares, _, err := cx.cl.Shares(cx.ctx, d.ID)
		if err != nil {
			return err
		}
		for _, s := range shares {
			if s.UserID == who || strings.EqualFold(s.Username, who) {
				userID = s.UserID
			}
		}
		if userID == "" {
			return notFoundf("%s is not shared with %q", d.Name, who)
		}
	}
	if err := cx.cl.Unshare(cx.ctx, d.ID, userID); err != nil {
		return err
	}
	fmt.Fprintf(cx.Stdout, "%s is no longer shared with %s.\n", d.Name, who)
	return nil
}

func shareLs(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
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
	shares, raw, err := cx.cl.Shares(cx.ctx, d.ID)
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	if len(shares) == 0 {
		fmt.Fprintf(cx.Stderr, "%s is not shared.\n", d.Name)
		return nil
	}
	tw := newTable(cx.Stdout)
	fmt.Fprintln(tw, "USER\tROLE\tSINCE")
	for _, s := range shares {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", s.Username, s.Role, s.CreatedAt.Local().Format("2006-01-02 15:04"))
	}
	return tw.Flush()
}

// ---------------------------------------------------------------- off-node backups

// findOffNodeBackup finds arg among off-node backups: ID, name (newest
// first) or a unique ID prefix of at least 4 characters.
func findOffNodeBackup(list []OffNodeBackup, arg string) (*OffNodeBackup, error) {
	var hits []*OffNodeBackup
	for i := range list {
		if strings.EqualFold(list[i].ID, arg) {
			return &list[i], nil
		}
	}
	for i := range list {
		if list[i].Name != "" && strings.EqualFold(list[i].Name, arg) {
			hits = append(hits, &list[i])
		}
	}
	if len(hits) > 1 {
		newest := hits[0]
		for _, h := range hits {
			if h.CreatedAt.After(newest.CreatedAt) {
				newest = h
			}
		}
		return newest, nil
	}
	if len(hits) == 0 && len(arg) >= 4 {
		for i := range list {
			if strings.HasPrefix(strings.ToLower(list[i].ID), strings.ToLower(arg)) {
				hits = append(hits, &list[i])
			}
		}
	}
	switch len(hits) {
	case 0:
		return nil, notFoundf("no off-node backup %q (tb backups)", arg)
	case 1:
		return hits[0], nil
	}
	return nil, usageErrorf("%q matches several off-node backups, use the ID", arg)
}

func (cx *cmdCtx) offNodeBackup(arg string) (*OffNodeBackup, error) {
	cl, err := cx.client()
	if err != nil {
		return nil, err
	}
	if looksLikeUUID(arg) {
		return &OffNodeBackup{ID: strings.ToLower(arg)}, nil
	}
	list, _, err := cl.OffNodeBackups(cx.ctx, false)
	if err != nil {
		return nil, err
	}
	return findOffNodeBackup(list, arg)
}

func fmtBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

func cmdBackups(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	all := fs.Bool("all", false, "admins: the off-node backups of all users")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usageErrorf("tb backups takes no arguments (device backups: tb backup list <device>)")
	}
	cl, err := cx.client()
	if err != nil {
		return err
	}
	list, raw, err := cl.OffNodeBackups(cx.ctx, *all)
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	if len(list) == 0 {
		fmt.Fprintln(cx.Stderr, "No off-node backups.")
		return nil
	}
	tw := newTable(cx.Stdout)
	header := "ID\tNAME\tDEVICE\tSTATE\tSIZE\tCREATED"
	if *all {
		header += "\tOWNER"
	}
	fmt.Fprintln(tw, header)
	for _, b := range list {
		dev := orDash(b.Device.Name)
		if !b.Device.Exists {
			dev += " (deleted)"
		}
		state := b.State
		if b.State == "failed" && b.Error != "" {
			state += ": " + b.Error
		}
		line := fmt.Sprintf("%s\t%s\t%s\t%s\t%s\t%s", shortID(b.ID), orDash(b.Name), dev, state, fmtBytes(b.SizeBytes), b.CreatedAt.Local().Format("2006-01-02 15:04"))
		if *all {
			line += "\t" + b.Owner.Username
		}
		fmt.Fprintln(tw, line)
	}
	return tw.Flush()
}

func backupExport(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	wait := fs.Bool("wait", false, "wait until the backup is stored off the node")
	timeout := fs.Duration("timeout", 2*time.Hour, "maximum time to wait")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, which, err := deviceAndOne(pos, "backup")
	if err != nil {
		return err
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	b, err := findBackup(d, which)
	if err != nil {
		return err
	}
	if d, err = cx.cl.ExportBackup(cx.ctx, d.ID, b.ID); err != nil {
		return err
	}
	id := b.ID
	if *wait {
		d, err = cx.waitFor(d, *timeout, "stored off the node", false, func(d *Device) (bool, error) {
			b, err := findBackup(d, id)
			if err != nil {
				return false, &exitError{code: ExitDeviceFailed, err: fmt.Errorf("backup %s disappeared", id)}
			}
			if b.Export == nil {
				return false, nil
			}
			if b.Export.State == "failed" {
				return false, &exitError{code: ExitDeviceFailed, err: fmt.Errorf("storing the backup off the node failed: %s", orDash(b.Export.Error))}
			}
			return b.Export.State == "ready", nil
		})
		if err != nil {
			return err
		}
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	if *wait {
		fmt.Fprintf(cx.Stdout, "Backup %s of %s is stored off the node (tb backups).\n", id, d.Name)
	} else {
		fmt.Fprintf(cx.Stdout, "Storing backup %s of %s off the node.\n", id, d.Name)
	}
	return nil
}

func backupDownload(cx *cmdCtx, args []string) error {
	fs := cx.flags(false)
	out := fs.String("o", "", "output file (default: the server's file name; - = stdout)")
	cont := fs.Bool("continue", false, "resume a partial download into the existing output file")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErrorf("usage: tb backup download <off-node backup> [-o <file>] (see 'tb backups')")
	}
	b, err := cx.offNodeBackup(pos[0])
	if err != nil {
		return err
	}
	if *out == "-" {
		if *cont {
			return usageErrorf("--continue needs an output file")
		}
		_, err := cx.cl.DownloadBackup(cx.ctx, b.ID, 0, cx.Stdout)
		return err
	}
	path := *out
	if path == "" {
		// The file name comes from the server; ask for headers first by
		// starting the download into a temporary name in the current dir.
		path = b.ID + ".tar.zst.part"
	}
	var offset int64
	flags := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if *cont {
		if fi, err := os.Stat(path); err == nil {
			offset = fi.Size()
			flags = os.O_WRONLY | os.O_APPEND
		}
	} else if *out != "" {
		if _, err := os.Stat(path); err == nil {
			return &exitError{code: ExitConflict, err: fmt.Errorf("%s exists; pass --continue to resume or remove it", path)}
		}
	}
	f, err := os.OpenFile(path, flags, 0o600)
	if err != nil {
		return err
	}
	h := sha256.New()
	var w io.Writer = f
	if offset == 0 {
		w = io.MultiWriter(f, h)
	}
	fmt.Fprintf(cx.Stderr, "Downloading %s to %s...\n", b.ID, path)
	dl, err := cx.cl.DownloadBackup(cx.ctx, b.ID, offset, w)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if offset > 0 && dl.SHA256 != "" {
		// Resumed: hash the whole file.
		if f, err = os.Open(path); err != nil {
			return err
		}
		h.Reset()
		_, err = io.Copy(h, f)
		f.Close()
		if err != nil {
			return err
		}
	}
	if dl.SHA256 != "" && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), dl.SHA256) {
		return fmt.Errorf("checksum mismatch: the download of %s is corrupt (sha256 %s, expected %s)", path, hex.EncodeToString(h.Sum(nil)), dl.SHA256)
	}
	final := path
	if *out == "" && dl.Filename != "" {
		final = dl.Filename
		if _, err := os.Stat(final); err == nil {
			return &exitError{code: ExitConflict, err: fmt.Errorf("%s exists; the download is in %s", final, path)}
		}
		if err := os.Rename(path, final); err != nil {
			return err
		}
	}
	size := dl.Size
	if size < 0 {
		if fi, err := os.Stat(final); err == nil {
			size = fi.Size()
		}
	}
	fmt.Fprintf(cx.Stdout, "%s (%s)\n", final, fmtBytes(size))
	return nil
}

func backupRestoreNew(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	name := fs.String("name", "", "name of the new device (default: '<original> restored')")
	node := fs.String("node", "", "node name or ID (default: chosen by the scheduler)")
	ttl := fs.String("ttl", "", "lifetime, e.g. 4h (0 = never)")
	stopped := fs.Bool("stopped", false, "create powered off")
	network := fs.String("network", "", "network policy: internet or offline (default: the original's)")
	wait := fs.Bool("wait", false, "wait until the device is restored and ready")
	timeout := fs.Duration("timeout", time.Hour, "maximum time to wait")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErrorf("usage: tb backup restore-new <off-node backup> [flags] (see 'tb backups')")
	}
	b, err := cx.offNodeBackup(pos[0])
	if err != nil {
		return err
	}
	req := &RestoreNewRequest{Name: *name, NetworkPolicy: *network}
	if *ttl != "" {
		if req.TTLHours, err = ttlHours(*ttl); err != nil {
			return usageErrorf("--ttl: %v", err)
		}
	}
	if *stopped {
		if *wait {
			return usageErrorf("--wait and --stopped don't go together")
		}
		req.Power = "stopped"
	}
	if *node != "" {
		if req.NodeID, err = cx.nodeID(*node, false); err != nil {
			return err
		}
	}
	d, err := cx.cl.RestoreBackupNew(cx.ctx, b.ID, req)
	if err != nil {
		return err
	}
	cx.setLastDevice(d.ID)
	if *wait {
		d, err = cx.waitFor(d, *timeout, "restored", false, func(d *Device) (bool, error) {
			if d.Failed() {
				return false, &exitError{code: ExitDeviceFailed, err: fmt.Errorf("device %s is %s: %s", d.Name, d.State, orDash(d.StatusMessage))}
			}
			if e := d.Backups.Restore.Error; e != "" {
				return false, &exitError{code: ExitDeviceFailed, err: fmt.Errorf("restore failed: %s", e)}
			}
			return d.Ready && !d.Backups.Restore.Pending, nil
		})
		if err != nil {
			return err
		}
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	fmt.Fprintf(cx.Stdout, "%s\n", d.ID)
	if *wait {
		fmt.Fprintf(cx.Stderr, "Restored %s as new device %s.\n", b.ID, d.Name)
	} else {
		fmt.Fprintf(cx.Stderr, "Creating %s from off-node backup %s; 'tb wait' waits until it is ready.\n", d.Name, b.ID)
	}
	return nil
}

// nodeID resolves a node name or ID. Admin commands use the node list,
// others the create form's nodes.
func (cx *cmdCtx) nodeID(arg string, admin bool) (string, error) {
	cl, err := cx.client()
	if err != nil {
		return "", err
	}
	type nn struct{ id, name string }
	var nodes []nn
	if admin {
		list, err := cl.Nodes(cx.ctx)
		if err != nil {
			return "", err
		}
		for _, n := range list {
			nodes = append(nodes, nn{n.ID, n.Name})
		}
	} else {
		opts, err := cl.CreateOptions(cx.ctx)
		if err != nil {
			return "", err
		}
		for _, n := range opts.Nodes {
			nodes = append(nodes, nn{n.ID, n.Name})
		}
	}
	var names []string
	for _, n := range nodes {
		if n.id == arg || strings.EqualFold(n.name, arg) {
			return n.id, nil
		}
		names = append(names, n.name)
	}
	return "", notFoundf("no node %q (nodes: %s)", arg, strings.Join(names, ", "))
}

// ---------------------------------------------------------------- personal templates

func cmdTemplate(cx *cmdCtx, args []string) error {
	return runSub(cx, "template", "manage personal templates", []subcommand{
		{name: "save", args: "[<device>] --name <name> [--description] [--generalize] [--backup <backup>] [--wait]", summary: "save a device (or one of its backups) as a personal template", run: templateSave},
		{name: "ls", aliases: []string{"list"}, args: "[--all]", summary: "list personal templates (create devices with 'tb create user:<id>' or the name)", run: templateLs},
		{name: "rm", aliases: []string{"delete"}, args: "<template> [--yes]", summary: "delete a personal template and its image", run: templateRm},
	}, args)
}

func templateSave(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	name := fs.String("name", "", "template name (required)")
	desc := fs.String("description", "", "description")
	generalize := fs.Bool("generalize", false, "remove machine-specific state (machine-id, SSH host keys, ...; Windows: sysprep first)")
	backup := fs.String("backup", "", "save this ready backup of the device instead of its current disks")
	wait := fs.Bool("wait", false, "wait until the template is ready")
	timeout := fs.Duration("timeout", 2*time.Hour, "maximum time to wait")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, err := oneDeviceArg(pos)
	if err != nil {
		return err
	}
	if strings.TrimSpace(*name) == "" {
		return usageErrorf("--name is required")
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	req := &SaveTemplateRequest{Name: *name, Description: *desc, Generalize: *generalize}
	if *backup != "" {
		b, err := findBackup(d, *backup)
		if err != nil {
			return err
		}
		req.BackupID = b.ID
	}
	t, raw, err := cx.cl.SaveAsTemplate(cx.ctx, d.ID, req)
	if err != nil {
		return err
	}
	if *wait {
		deadline := time.Now().Add(*timeout)
		for t.State == "capturing" {
			if time.Now().After(deadline) {
				return &exitError{code: ExitTimeout, err: fmt.Errorf("template %s is still capturing after %s", t.Name, *timeout)}
			}
			select {
			case <-cx.ctx.Done():
				return cx.ctx.Err()
			case <-time.After(cx.PollInterval):
			}
			if t, raw, err = cx.cl.UserTemplate(cx.ctx, t.ID); err != nil {
				return err
			}
		}
		if t.State == "failed" {
			return &exitError{code: ExitDeviceFailed, err: fmt.Errorf("saving the template failed: %s", orDash(t.Error))}
		}
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	if *wait {
		fmt.Fprintf(cx.Stdout, "Template %q is ready: tb create %s\n", t.Name, t.TemplateID)
	} else {
		fmt.Fprintf(cx.Stdout, "Saving %s as template %q (%s); 'tb template ls' shows the progress.\n", d.Name, t.Name, t.TemplateID)
	}
	return nil
}

func templateLs(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	all := fs.Bool("all", false, "admins: the templates of all users")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usageErrorf("tb template ls takes no arguments")
	}
	cl, err := cx.client()
	if err != nil {
		return err
	}
	list, raw, err := cl.UserTemplates(cx.ctx, *all)
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	if len(list) == 0 {
		fmt.Fprintln(cx.Stderr, "No personal templates (tb template save <device> --name <name>).")
		return nil
	}
	tw := newTable(cx.Stdout)
	fmt.Fprintln(tw, "TEMPLATE ID\tNAME\tBASED ON\tDRIVER/ARCH\tSTATE\tSIZE\tOWNER")
	for _, t := range list {
		state := t.State
		if t.State == "capturing" && t.Message != "" {
			state += " (" + t.Message + ")"
		}
		if t.State == "failed" && t.Error != "" {
			state += ": " + t.Error
		}
		if t.Shared {
			state += ", shared"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s/%s\t%s\t%s\t%s\n", t.TemplateID, t.Name, orDash(t.BasedOn.ID), t.Driver, orDash(t.Arch), state, fmtBytes(t.SizeBytes), t.Owner.Username)
	}
	return tw.Flush()
}

// findUserTemplate finds arg among personal templates: ID, "user:<id>",
// name or a unique ID prefix of at least 4 characters.
func findUserTemplate(list []UserTemplate, arg string) (*UserTemplate, error) {
	id := strings.TrimPrefix(arg, "user:")
	var hits []*UserTemplate
	for i := range list {
		if strings.EqualFold(list[i].ID, id) {
			return &list[i], nil
		}
		if strings.EqualFold(list[i].Name, arg) {
			hits = append(hits, &list[i])
		}
	}
	if len(hits) == 0 && len(id) >= 4 {
		for i := range list {
			if strings.HasPrefix(strings.ToLower(list[i].ID), strings.ToLower(id)) {
				hits = append(hits, &list[i])
			}
		}
	}
	switch len(hits) {
	case 0:
		return nil, notFoundf("no personal template %q (tb template ls)", arg)
	case 1:
		return hits[0], nil
	}
	return nil, usageErrorf("%q matches several templates, use the ID", arg)
}

func templateRm(cx *cmdCtx, args []string) error {
	fs := cx.flags(false)
	yes := fs.Bool("yes", false, "don't ask for confirmation")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErrorf("usage: tb template rm <template> [--yes]")
	}
	cl, err := cx.client()
	if err != nil {
		return err
	}
	list, _, err := cl.UserTemplates(cx.ctx, false)
	if err != nil {
		return err
	}
	t, err := findUserTemplate(list, pos[0])
	if err != nil {
		return err
	}
	if !*yes {
		ok, err := cx.confirm(fmt.Sprintf("Delete template %q and its image? Existing devices keep working.", t.Name))
		if err != nil {
			return err
		}
		if !ok {
			return cx.aborted()
		}
	}
	if err := cl.DeleteUserTemplate(cx.ctx, t.ID); err != nil {
		return err
	}
	fmt.Fprintf(cx.Stdout, "Deleted template %q.\n", t.Name)
	return nil
}

// ---------------------------------------------------------------- moves and draining (admin)

func cmdMove(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	node := fs.String("node", "", "target node name or ID (default: chosen by the scheduler)")
	wait := fs.Bool("wait", false, "wait until the move finished")
	timeout := fs.Duration("timeout", 2*time.Hour, "maximum time to wait")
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
	target := ""
	if *node != "" {
		if target, err = cx.nodeID(*node, true); err != nil {
			return err
		}
	}
	m, raw, err := cx.cl.MoveDevice(cx.ctx, d.ID, target)
	if err != nil {
		return err
	}
	if *wait {
		deadline := time.Now().Add(*timeout)
		last := ""
		for !m.Done() {
			if time.Now().After(deadline) {
				return &exitError{code: ExitTimeout, err: fmt.Errorf("the move of %s is still %s after %s", d.Name, m.State, *timeout)}
			}
			select {
			case <-cx.ctx.Done():
				return cx.ctx.Err()
			case <-time.After(cx.PollInterval):
			}
			moves, err := cx.cl.Moves(cx.ctx)
			if err != nil {
				return err
			}
			found := false
			for i := range moves {
				if moves[i].ID == m.ID {
					m, found = &moves[i], true
				}
			}
			if !found {
				return fmt.Errorf("move %s disappeared", m.ID)
			}
			if s := m.State + " " + m.Message; s != last && !cx.json {
				fmt.Fprintf(cx.Stderr, "%s: %s\n", m.State, orDash(m.Message))
				last = s
			}
		}
		if m.State != "done" {
			return &exitError{code: ExitDeviceFailed, err: fmt.Errorf("the move of %s %s: %s", d.Name, m.State, orDash(m.Error))}
		}
		raw = nil
	}
	if cx.json {
		if raw == nil {
			return cx.printJSONValue(m)
		}
		return cx.printJSON(raw)
	}
	if m.State == "done" {
		fmt.Fprintf(cx.Stdout, "%s now runs on %s.\n", d.Name, m.Target.Name)
	} else {
		fmt.Fprintf(cx.Stdout, "Moving %s from %s to %s (%s, move %s).\n", d.Name, m.Source.Name, orDash(m.Target.Name), m.State, m.ID)
	}
	return nil
}

func cmdNode(cx *cmdCtx, args []string) error {
	return runSub(cx, "node", "drain nodes", []subcommand{
		{name: "drain", args: "<node>", summary: "place no new devices on a node and move its devices away", run: func(cx *cmdCtx, args []string) error { return nodeDrain(cx, args, true) }},
		{name: "undrain", args: "<node>", summary: "let a node take new devices again (queued moves are cancelled)", run: func(cx *cmdCtx, args []string) error { return nodeDrain(cx, args, false) }},
	}, args)
}

func nodeDrain(cx *cmdCtx, args []string, drain bool) error {
	fs := cx.flags(true)
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErrorf("usage: tb %s <node>", cx.cmd.name)
	}
	id, err := cx.nodeID(pos[0], true)
	if err != nil {
		return err
	}
	var st *DrainStatus
	var raw []byte
	if drain {
		st, raw, err = cx.cl.Drain(cx.ctx, id)
	} else {
		st, raw, err = cx.cl.Undrain(cx.ctx, id)
	}
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	if !drain {
		fmt.Fprintf(cx.Stdout, "%s takes new devices again.\n", st.Node.Name)
		return nil
	}
	fmt.Fprintf(cx.Stdout, "%s is draining: %d move(s) queued.\n", st.Node.Name, len(st.Moves))
	if len(st.Unmovable) > 0 {
		fmt.Fprintln(cx.Stdout, "\nThese devices can't be moved (delete or recreate them):")
		tw := newTable(cx.Stdout)
		fmt.Fprintln(tw, "DEVICE\tOWNER\tDRIVER\tREASON")
		for _, u := range st.Unmovable {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", u.Device.Name, u.Owner.Username, u.Driver, u.Reason)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	return nil
}
