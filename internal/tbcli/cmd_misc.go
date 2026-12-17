package tbcli

import (
	"context"
	"encoding/json"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/finn-freitag/tossbox/internal/version"
)

func cmdBackup(cx *cmdCtx, args []string) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(cx.Stderr, `Usage: tb backup <subcommand> [<device>] ...

  create      [<device>] [--name <name>] [--export] [--wait]  request a backup
  list        [<device>]                                list backups
  restore     [<device>] <backup> [--yes] [--wait]      restore the device from a backup
  rm          [<device>] <backup> [--keep-export]       delete a backup
  schedule    [<device>] --every 24h [--keep 7]         automatic backups (--every 0 = off)
  export      [<device>] <backup> [--wait]              store a backup off the node
  download    <off-node backup> [-o <file>] [--continue] download an off-node backup
  restore-new <off-node backup> [--name] [--node] [--ttl] [--wait]
                                                        create a new device from an off-node backup

<backup> is a backup ID, ID prefix or name of the device's backups; <off-node
backup> one of 'tb backups' (off-node backups survive deleting their device).
Run 'tb backup <subcommand> -h' for flags.
`)
		if len(args) == 0 {
			return silentExit(ExitUsage)
		}
		return nil
	}
	sub, args := args[0], args[1:]
	cx.cmd = &command{name: "backup " + sub, summary: "manage device backups"}
	switch sub {
	case "create", "new":
		cx.cmd.args = "[<device>] [--name <name>] [--wait]"
		return backupCreate(cx, args)
	case "list", "ls":
		cx.cmd.args = "[<device>]"
		return backupList(cx, args)
	case "restore":
		cx.cmd.args = "[<device>] <backup> [--yes] [--wait]"
		return backupRestore(cx, args)
	case "rm", "delete":
		cx.cmd.args = "[<device>] <backup>"
		return backupRm(cx, args)
	case "schedule":
		cx.cmd.args = "[<device>] --every <duration> [--keep <n>] [--export]"
		return backupSchedule(cx, args)
	case "export":
		cx.cmd.args = "[<device>] <backup> [--wait]"
		return backupExport(cx, args)
	case "download":
		cx.cmd.args = "<off-node backup> [-o <file>|-] [--continue]"
		return backupDownload(cx, args)
	case "restore-new":
		cx.cmd.args = "<off-node backup> [--name <name>] [--node <node>] [--ttl 4h] [--stopped] [--wait]"
		return backupRestoreNew(cx, args)
	}
	return usageErrorf("unknown backup subcommand %q (create, list, restore, rm, schedule, export, download, restore-new)", sub)
}

// deviceAndOne splits "[<device>] <x>".
func deviceAndOne(pos []string, what string) (string, string, error) {
	switch len(pos) {
	case 1:
		return "", pos[0], nil
	case 2:
		return pos[0], pos[1], nil
	}
	return "", "", usageErrorf("usage: tb %s [<device>] <%s>", "backup ...", what)
}

func findBackup(d *Device, arg string) (*Backup, error) {
	items := d.Backups.Items
	for i := range items {
		if items[i].ID == arg {
			return &items[i], nil
		}
	}
	var hits []*Backup
	for i := range items {
		if items[i].Name != "" && strings.EqualFold(items[i].Name, arg) {
			hits = append(hits, &items[i])
		}
	}
	if len(hits) == 0 && len(arg) >= 4 {
		for i := range items {
			if strings.HasPrefix(items[i].ID, strings.ToLower(arg)) {
				hits = append(hits, &items[i])
			}
		}
	}
	switch len(hits) {
	case 0:
		return nil, notFoundf("device %s has no backup %q (tb backup list)", d.Name, arg)
	case 1:
		return hits[0], nil
	}
	if strings.EqualFold(hits[0].Name, arg) {
		// Several backups with that name: take the newest (items are oldest first).
		return hits[len(hits)-1], nil
	}
	return nil, usageErrorf("%q matches several backups, use the ID", arg)
}

func backupCreate(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	name := fs.String("name", "", "backup name (up to 64 characters)")
	var export optBool
	fs.Var(&export, "export", "also store the backup off the node (--export=false: don't; default: the admin's policy)")
	wait := fs.Bool("wait", false, "wait until the backup is ready")
	timeout := fs.Duration("timeout", time.Hour, "maximum time to wait")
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
	before := map[string]bool{}
	for _, b := range d.Backups.Items {
		before[b.ID] = true
	}
	var exp *bool
	if export.set {
		exp = &export.val
	}
	if d, err = cx.cl.CreateBackup(cx.ctx, d.ID, *name, exp); err != nil {
		return err
	}
	var id string
	for _, b := range d.Backups.Items {
		if !before[b.ID] {
			id = b.ID
		}
	}
	if id == "" {
		return fmt.Errorf("the server accepted the backup but didn't list it")
	}
	if *wait {
		d, err = cx.waitFor(d, *timeout, "backed up", false, func(d *Device) (bool, error) {
			b, err := findBackup(d, id)
			if err != nil {
				return false, &exitError{code: ExitDeviceFailed, err: fmt.Errorf("backup %s disappeared", id)}
			}
			if b.State == "failed" {
				return false, &exitError{code: ExitDeviceFailed, err: fmt.Errorf("backup failed: %s", orDash(b.Error))}
			}
			return b.State == "ready", nil
		})
		if err != nil {
			return err
		}
	}
	b, _ := findBackup(d, id)
	if cx.json {
		return cx.printJSONValue(b)
	}
	if *wait {
		fmt.Fprintf(cx.Stdout, "Backup %s of %s is ready (%d MB).\n", id, d.Name, b.SizeMB)
	} else {
		fmt.Fprintf(cx.Stdout, "Requested backup %s of %s.\n", id, d.Name)
	}
	return nil
}

func backupList(cx *cmdCtx, args []string) error {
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
	if cx.json {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(d.Raw, &m); err != nil {
			return err
		}
		return cx.printJSON(m["backups"])
	}
	if !d.Backups.Supported {
		fmt.Fprintf(cx.Stderr, "Note: the driver of %s can't create or restore backups.\n", d.Name)
	}
	if len(d.Backups.Items) == 0 {
		fmt.Fprintf(cx.Stderr, "%s has no backups.\n", d.Name)
		return nil
	}
	tw := newTable(cx.Stdout)
	fmt.Fprintln(tw, "ID\tNAME\tSTATE\tSIZE\tCREATED\tSCHEDULED")
	for _, b := range d.Backups.Items {
		state := b.State
		if b.State == "creating" && b.Message != "" {
			state += " (" + b.Message + ")"
		}
		if b.State == "failed" && b.Error != "" {
			state += ": " + b.Error
		}
		if ex := b.Export; ex != nil {
			state += ", off-node " + ex.State
		}
		if d.Backups.Restore.Pending && d.Backups.Restore.BackupID == b.ID {
			state += ", restoring"
		}
		sched := ""
		if b.Scheduled {
			sched = "yes"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d MB\t%s\t%s\n", shortID(b.ID), orDash(b.Name), state, b.SizeMB, b.CreatedAt.Local().Format("2006-01-02 15:04"), sched)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if s := d.Backups.Schedule; s.IntervalHours > 0 {
		fmt.Fprintf(cx.Stdout, "\nSchedule: every %dh, keeping %d.\n", s.IntervalHours, s.Keep)
	}
	if e := d.Backups.Restore.Error; e != "" {
		fmt.Fprintf(cx.Stdout, "Last restore failed: %s\n", e)
	}
	return nil
}

func backupRestore(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	yes := fs.Bool("yes", false, "don't ask for confirmation")
	wait := fs.Bool("wait", false, "wait until the restore is done")
	timeout := fs.Duration("timeout", time.Hour, "maximum time to wait")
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
	if !*yes {
		ok, err := cx.confirm(fmt.Sprintf("Restore %s from backup %s (%s)? Changes since then are lost.", d.Name, orDash(b.Name), b.CreatedAt.Local().Format("2006-01-02 15:04")))
		if err != nil {
			return err
		}
		if !ok {
			return &exitError{code: ExitError, err: fmt.Errorf("aborted")}
		}
	}
	if d, err = cx.cl.RestoreBackup(cx.ctx, d.ID, b.ID); err != nil {
		return err
	}
	if *wait {
		d, err = cx.waitFor(d, *timeout, "restored", false, func(d *Device) (bool, error) {
			if d.Backups.Restore.Pending {
				return false, nil
			}
			if e := d.Backups.Restore.Error; e != "" {
				return false, &exitError{code: ExitDeviceFailed, err: fmt.Errorf("restore failed: %s", e)}
			}
			return true, nil
		})
		if err != nil {
			return err
		}
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	if *wait {
		fmt.Fprintf(cx.Stdout, "Restored %s.\n", d.Name)
	} else {
		fmt.Fprintf(cx.Stdout, "Restoring %s from backup %s.\n", d.Name, b.ID)
	}
	return nil
}

func backupRm(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	keepExport := fs.Bool("keep-export", false, "keep the backup's off-node copy (it stays in 'tb backups')")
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
	if d, err = cx.cl.DeleteBackup(cx.ctx, d.ID, b.ID, *keepExport); err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	fmt.Fprintf(cx.Stdout, "Deleting backup %s of %s.\n", b.ID, d.Name)
	return nil
}

func backupSchedule(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	every := fs.String("every", "", "backup interval, e.g. 24h or 1d (0 = off; required)")
	keep := fs.Int("keep", 7, "number of scheduled backups to keep (1-30)")
	var export optBool
	fs.Var(&export, "export", "store scheduled backups off the node too (default: the admin's policy)")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, err := oneDeviceArg(pos)
	if err != nil {
		return err
	}
	if *every == "" {
		return usageErrorf("--every is required (e.g. --every 24h, --every 0 to turn it off)")
	}
	interval, err := ttlHours(*every)
	if err != nil {
		return usageErrorf("--every: %v", err)
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	var exp *bool
	if export.set {
		exp = &export.val
	}
	if d, err = cx.cl.SetBackupSchedule(cx.ctx, d.ID, interval, *keep, exp); err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	if interval == 0 {
		fmt.Fprintf(cx.Stdout, "Scheduled backups of %s are off.\n", d.Name)
	} else {
		fmt.Fprintf(cx.Stdout, "%s is backed up every %dh, keeping %d.\n", d.Name, interval, d.Backups.Schedule.Keep)
	}
	return nil
}

func cmdPassword(cx *cmdCtx, args []string) error {
	if len(args) == 0 || (args[0] != "show" && args[0] != "reset") {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
			fmt.Fprint(cx.Stderr, "Usage: tb password show|reset [<device>] [--wait]\n")
			return nil
		}
		return usageErrorf("usage: tb password show|reset [<device>]")
	}
	sub, args := args[0], args[1:]
	cx.cmd = &command{name: "password " + sub, args: "[<device>]", summary: sub + " the device password"}
	fs := cx.flags(true)
	var wait *bool
	var timeout *time.Duration
	if sub == "reset" {
		wait = fs.Bool("wait", false, "wait until the device uses the new password")
		timeout = fs.Duration("timeout", 10*time.Minute, "maximum time to wait")
	}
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
	if sub == "reset" {
		if d, err = cx.cl.ResetPassword(cx.ctx, d.ID); err != nil {
			return err
		}
		if *wait {
			d, err = cx.waitFor(d, *timeout, "using the new password", false, func(d *Device) (bool, error) {
				return !d.PasswordReset.Pending, nil
			})
			if err != nil {
				return err
			}
		}
	}
	if cx.json {
		b, _ := json.Marshal(map[string]any{"device": d.ID, "username": d.User(), "password": d.Password(), "pending": d.PasswordReset.Pending})
		return cx.printJSON(b)
	}
	if d.Password() == "" {
		return &exitError{code: ExitConflict, err: fmt.Errorf("device %s has no password", d.Name)}
	}
	fmt.Fprintln(cx.Stdout, d.Password())
	if d.PasswordReset.Pending {
		fmt.Fprintf(cx.Stderr, "The device doesn't use this password yet (the node applies it while the device runs).\n")
	}
	return nil
}

func cmdVersion(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	if err := mustNoArgs(fs, args); err != nil {
		return err
	}
	out := map[string]string{"client": version.Version, "go": runtime.Version(), "platform": runtime.GOOS + "/" + runtime.GOARCH}
	if cfg, err := cx.config(); err == nil {
		if t, err := cx.resolve(cfg, cx.profile); err == nil {
			ctx, cancel := context.WithTimeout(cx.ctx, 10*time.Second)
			defer cancel()
			if info, err := cx.newClient(t.Profile.URL, "").Info(ctx); err == nil {
				out["server"], out["server_url"] = info.Version, t.Profile.URL
			}
		}
	}
	if cx.json {
		b, _ := json.Marshal(out)
		return cx.printJSON(b)
	}
	fmt.Fprintf(cx.Stdout, "tb %s (%s, %s)\n", out["client"], out["platform"], out["go"])
	if out["server"] != "" {
		fmt.Fprintf(cx.Stdout, "server %s (%s)\n", out["server"], out["server_url"])
	}
	return nil
}
