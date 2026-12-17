package tbcli

import (
	"errors"
	"flag"
	"fmt"
	"sort"
	"strings"
)

// Folders, tags and priorities (docs/CLI.md).

var priorityNames = []string{"low", "normal", "high", "critical"}

func validPriority(p string) bool { return contains(priorityNames, strings.ToLower(p)) }

// folderByRef finds one of the caller's folders by ID, ID prefix or name
// (case-insensitive).
func (cx *cmdCtx) folderByRef(ref string) (*Folder, error) {
	cl, err := cx.client()
	if err != nil {
		return nil, err
	}
	list, _, err := cl.Folders(cx.ctx, false)
	if err != nil {
		return nil, err
	}
	return matchFolder(list, ref)
}

func matchFolder(list []Folder, ref string) (*Folder, error) {
	for i := range list {
		if list[i].ID == ref || strings.EqualFold(list[i].Name, ref) {
			return &list[i], nil
		}
	}
	var hits []*Folder
	if len(ref) >= 4 {
		for i := range list {
			if strings.HasPrefix(list[i].ID, strings.ToLower(ref)) {
				hits = append(hits, &list[i])
			}
		}
	}
	if len(hits) == 1 {
		return hits[0], nil
	}
	names := make([]string, 0, len(list))
	for _, f := range list {
		names = append(names, f.Name)
	}
	msg := fmt.Sprintf("no folder %q", ref)
	if len(names) > 0 {
		msg += " (folders: " + strings.Join(names, ", ") + ")"
	}
	return nil, notFoundf("%s; create one with 'tb folder create <name>'", msg)
}

// ---------------------------------------------------------------- tb folder

func cmdFolder(cx *cmdCtx, args []string) error {
	return runSub(cx, "folder", "group devices in folders", []subcommand{
		{name: "ls", aliases: []string{"list"}, args: "[--all]", summary: "list your folders", run: folderLs},
		{name: "create", aliases: []string{"add", "new"}, args: "<name> [--color #rrggbb] [--priority low|normal|high|critical] [--order n]", summary: "create a folder", run: folderCreate},
		{name: "set", args: "<folder> [--color #rrggbb|none] [--priority ...|none] [--order n]", summary: "change colour, default priority or sort order", run: folderSet},
		{name: "rename", args: "<folder> <new-name>", summary: "rename a folder", run: folderRename},
		{name: "rm", aliases: []string{"delete"}, args: "<folder> [--yes]", summary: "delete a folder (its devices stay, unfiled)", run: folderRm},
	}, args)
}

func folderLs(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	all := fs.Bool("all", false, "admins: the folders of all users")
	if err := mustNoArgs(fs, args); err != nil {
		return err
	}
	cl, err := cx.client()
	if err != nil {
		return err
	}
	list, raw, err := cl.Folders(cx.ctx, *all)
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	if len(list) == 0 {
		fmt.Fprintln(cx.Stderr, "No folders. Create one with 'tb folder create <name>'.")
		return nil
	}
	owners := map[string]bool{}
	for _, f := range list {
		owners[f.Owner.Username] = true
	}
	tw := newTable(cx.Stdout)
	hdr := "NAME\tPRIORITY\tCOLOR\tDEVICES"
	if len(owners) > 1 {
		hdr += "\tOWNER"
	}
	fmt.Fprintln(tw, hdr)
	for _, f := range list {
		line := fmt.Sprintf("%s\t%s\t%s\t%d", f.Name, orDash(f.Priority), orDash(f.Color), f.Devices)
		if len(owners) > 1 {
			line += "\t" + f.Owner.Username
		}
		fmt.Fprintln(tw, line)
	}
	return tw.Flush()
}

func folderCreate(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	color := fs.String("color", "", "colour as #rrggbb")
	prio := fs.String("priority", "", "default priority of the folder's devices: low, normal, high, critical (admins)")
	order := fs.Int("order", 0, "sort order (lower first)")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErrorf("usage: tb folder create <name> [flags]")
	}
	body := map[string]any{"name": pos[0], "sort_order": *order}
	if *color != "" {
		body["color"] = *color
	}
	if *prio != "" {
		if !validPriority(*prio) {
			return usageErrorf("--priority must be %s", strings.Join(priorityNames, ", "))
		}
		body["priority"] = strings.ToLower(*prio)
	}
	cl, err := cx.client()
	if err != nil {
		return err
	}
	f, raw, err := cl.CreateFolder(cx.ctx, body)
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	fmt.Fprintf(cx.Stdout, "Created folder %s.\n", f.Name)
	return nil
}

func folderSet(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	color := fs.String("color", "", "colour as #rrggbb, or none")
	prio := fs.String("priority", "", "default priority: low, normal, high, critical (admins), or none")
	order := fs.Int("order", 0, "sort order (lower first)")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErrorf("usage: tb folder set <folder> [--color ...] [--priority ...] [--order n]")
	}
	body := map[string]any{}
	if *color != "" {
		body["color"] = *color
		if strings.EqualFold(*color, "none") {
			body["color"] = ""
		}
	}
	if *prio != "" {
		switch {
		case strings.EqualFold(*prio, "none"):
			body["priority"] = ""
		case validPriority(*prio):
			body["priority"] = strings.ToLower(*prio)
		default:
			return usageErrorf("--priority must be %s or none", strings.Join(priorityNames, ", "))
		}
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "order" {
			body["sort_order"] = *order
		}
	})
	if len(body) == 0 {
		return usageErrorf("nothing to change: pass --color, --priority or --order")
	}
	f, err := cx.folderByRef(pos[0])
	if err != nil {
		return err
	}
	nf, raw, err := cx.cl.UpdateFolder(cx.ctx, f.ID, body)
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	fmt.Fprintf(cx.Stdout, "Updated folder %s (priority %s).\n", nf.Name, orDash(nf.Priority))
	return nil
}

func folderRename(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 2 {
		return usageErrorf("usage: tb folder rename <folder> <new-name>")
	}
	f, err := cx.folderByRef(pos[0])
	if err != nil {
		return err
	}
	nf, raw, err := cx.cl.UpdateFolder(cx.ctx, f.ID, map[string]any{"name": pos[1]})
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	fmt.Fprintf(cx.Stdout, "Renamed %s to %s.\n", f.Name, nf.Name)
	return nil
}

func folderRm(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	yes := fs.Bool("yes", false, "don't ask for confirmation")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErrorf("usage: tb folder rm <folder> [--yes]")
	}
	f, err := cx.folderByRef(pos[0])
	if err != nil {
		return err
	}
	if !*yes && f.Devices > 0 {
		if !cx.StdinIsTerminal() {
			return usageErrorf("folder %s has %d device(s); pass --yes to delete it anyway (they stay, unfiled)", f.Name, f.Devices)
		}
		ans, err := cx.prompt(fmt.Sprintf("Delete folder %s? Its %d device(s) stay, unfiled. [y/N] ", f.Name, f.Devices))
		if err != nil || !strings.HasPrefix(strings.ToLower(strings.TrimSpace(ans)), "y") {
			return cx.aborted()
		}
	}
	if err := cx.cl.DeleteFolder(cx.ctx, f.ID); err != nil {
		return err
	}
	if !cx.json {
		fmt.Fprintf(cx.Stdout, "Deleted folder %s.\n", f.Name)
	}
	return nil
}

// ---------------------------------------------------------------- tb mv / tag / priority

func cmdMv(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	var arg, folder string
	switch len(pos) {
	case 1:
		folder = pos[0]
	case 2:
		arg, folder = pos[0], pos[1]
	default:
		return usageErrorf("usage: tb mv [<device>] <folder|none>")
	}
	body := map[string]any{"folder_id": ""}
	if !strings.EqualFold(folder, "none") && folder != "-" {
		f, err := cx.folderByRef(folder)
		if err != nil {
			return err
		}
		body["folder_id"], folder = f.ID, f.Name
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	if d, err = cx.cl.UpdateDevice(cx.ctx, d.ID, body); err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	if body["folder_id"] == "" {
		fmt.Fprintf(cx.Stdout, "%s is in no folder now.\n", d.Name)
	} else {
		fmt.Fprintf(cx.Stdout, "%s is in folder %s now.\n", d.Name, folder)
	}
	return nil
}

// splitTagOps pulls "+tag" and "-tag" arguments out of args (flags like
// -h, -json and -profile stay). Anything else is returned unchanged.
func splitTagOps(args []string) (rest, add, remove []string) {
	for _, a := range args {
		switch {
		case len(a) > 1 && a[0] == '+':
			add = append(add, a[1:])
		case len(a) > 1 && a[0] == '-' && a[1] != '-' && a != "-h" && a != "-json" && a != "-profile":
			remove = append(remove, a[1:])
		default:
			rest = append(rest, a)
		}
	}
	return rest, add, remove
}

func cmdTag(cx *cmdCtx, args []string) error {
	args, opAdd, opRemove := splitTagOps(args)
	fs := cx.flags(true)
	var add, remove stringList
	fs.Var(&add, "add", "tag to add (repeatable)")
	fs.Var(&remove, "remove", "tag to remove (repeatable)")
	clear := fs.Bool("clear", false, "remove all tags first")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	add, remove = append(add, opAdd...), append(remove, opRemove...)
	if len(pos) > 1 {
		return usageErrorf("usage: tb tag [<device>] +tag -tag ...")
	}
	if len(add) == 0 && len(remove) == 0 && !*clear {
		return usageErrorf("usage: tb tag [<device>] +tag -tag ... (or --add, --remove, --clear)")
	}
	arg := ""
	if len(pos) == 1 {
		arg = pos[0]
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	tags := computeTags(d.Tags, add, remove, *clear)
	if d, err = cx.cl.UpdateDevice(cx.ctx, d.ID, map[string]any{"tags": tags}); err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	fmt.Fprintf(cx.Stdout, "%s: tags %s.\n", d.Name, orNone(d.Tags))
	return nil
}

func orNone(tags []string) string {
	if len(tags) == 0 {
		return "(none)"
	}
	return strings.Join(tags, ", ")
}

// computeTags applies adds and removes (case-insensitive) to the current tags.
func computeTags(cur, add, remove []string, clear bool) []string {
	var out []string
	if !clear {
		out = append(out, cur...)
	}
	for _, t := range add {
		t = strings.ToLower(strings.TrimSpace(t))
		if t != "" && !contains(out, t) {
			out = append(out, t)
		}
	}
	var res []string
	for _, t := range out {
		if !containsFold(remove, t) {
			res = append(res, t)
		}
	}
	sort.Strings(res)
	if res == nil {
		res = []string{}
	}
	return res
}

func containsFold(l []string, s string) bool {
	for _, x := range l {
		if strings.EqualFold(strings.TrimSpace(x), s) {
			return true
		}
	}
	return false
}

func cmdPriority(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	var arg, prio string
	switch len(pos) {
	case 1:
		prio = pos[0]
	case 2:
		arg, prio = pos[0], pos[1]
	default:
		return usageErrorf("usage: tb priority [<device>] low|normal|high|critical|inherit")
	}
	body := map[string]any{"priority": ""}
	switch {
	case strings.EqualFold(prio, "inherit") || strings.EqualFold(prio, "none"):
	case validPriority(prio):
		body["priority"] = strings.ToLower(prio)
	default:
		return usageErrorf("priority must be low, normal, high, critical or inherit")
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	if d, err = cx.cl.UpdateDevice(cx.ctx, d.ID, body); err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(d.Raw)
	}
	fmt.Fprintf(cx.Stdout, "%s has priority %s.\n", d.Name, d.EffectivePriority)
	return nil
}

// ---------------------------------------------------------------- preemption

// preemptible reports whether err is a 409 no_capacity listing running
// devices that could be stopped to make room.
func preemptible(err error) (*APIError, bool) {
	var ae *APIError
	if errors.As(err, &ae) && ae.Code == "no_capacity" && ae.Preemption != nil && ae.Preemption.Possible {
		return ae, true
	}
	return nil, false
}

// retryPreempt is called when an action failed for lack of capacity: it
// shows the running devices that could be stopped and, on a terminal, asks
// whether to stop them. It returns true to retry with preempt.
func (cx *cmdCtx) retryPreempt(err error) bool {
	ae, ok := preemptible(err)
	if !ok || cx.json {
		return false
	}
	fmt.Fprintf(cx.Stderr, "tb: %s\n\nThese running devices could be stopped to make room:\n", strings.SplitN(ae.Message, "; stopping", 2)[0])
	tw := newTable(cx.Stderr)
	fmt.Fprintln(tw, "  DEVICE\tOWNER\tPRIORITY\tRAM")
	for _, c := range ae.Preemption.Candidates {
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", c.Name, c.Owner.Username, c.Priority, ramString(int(c.RAMMB)))
	}
	tw.Flush()
	if !cx.StdinIsTerminal() {
		fmt.Fprintln(cx.Stderr, "\nRun it again with --preempt to stop them.")
		return false
	}
	ans, perr := cx.prompt("\nStop them and continue? [y/N] ")
	return perr == nil && strings.HasPrefix(strings.ToLower(strings.TrimSpace(ans)), "y")
}
