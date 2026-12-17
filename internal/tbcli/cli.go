// Package tbcli implements tb, the command-line client for the Tossbox REST
// API (docs/API.md, docs/CLI.md).
//
// Commands are registered in the commands table (one entry per subcommand,
// each with its own flag set), so adding a command for a new API endpoint
// means: add a method to Client, add a cmdXxx function and a table entry.
package tbcli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Exit codes (documented in docs/CLI.md; stable for CI scripts).
const (
	ExitOK           = 0
	ExitError        = 1 // any other error (network, server, ...)
	ExitUsage        = 2 // bad arguments or rejected input (validation)
	ExitAuth         = 3 // not logged in, invalid token, forbidden
	ExitNotFound     = 4 // device / template / backup not found
	ExitQuota        = 5 // quota exceeded or no capacity
	ExitConflict     = 6 // conflict (name taken, action not possible now)
	ExitTimeout      = 7 // waiting timed out
	ExitDeviceFailed = 8 // the device failed or was deleted while waiting
)

type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string { return e.err.Error() }
func (e *exitError) Unwrap() error { return e.err }

func usageErrorf(format string, args ...any) error {
	return &exitError{code: ExitUsage, err: fmt.Errorf(format, args...)}
}

func notFoundf(format string, args ...any) error {
	return &exitError{code: ExitNotFound, err: fmt.Errorf(format, args...)}
}

// silentExit ends tb with a code without printing anything (e.g. the exit
// code of ssh).
type silentExit int

func (e silentExit) Error() string { return fmt.Sprintf("exit status %d", int(e)) }

// exitCode maps an error to the process exit code.
func exitCode(err error) int {
	var se silentExit
	if errors.As(err, &se) {
		return int(se)
	}
	var ee *exitError
	if errors.As(err, &ee) {
		return ee.code
	}
	var ae *APIError
	if errors.As(err, &ae) {
		switch {
		case ae.Code == "unauthorized" || ae.Code == "forbidden" || ae.Status == 401 || ae.Status == 403:
			return ExitAuth
		case ae.Code == "not_found" || ae.Status == 404:
			return ExitNotFound
		case ae.Code == "quota_exceeded" || ae.Code == "no_capacity":
			return ExitQuota
		case ae.Code == "conflict" || ae.Status == 409:
			return ExitConflict
		case ae.Code == "validation" || ae.Status == 400:
			return ExitUsage
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return ExitTimeout
	}
	return ExitError
}

// App holds tb's environment; tests replace the OS hooks.
type App struct {
	Stdin  io.Reader
	Stdout io.Writer
	Stderr io.Writer

	Getenv        func(string) string
	UserConfigDir func() (string, error)
	LookPath      func(string) (string, error)
	// Exec runs an interactive program (ssh, sshpass) and returns its exit code.
	Exec func(name string, args, env []string) (int, error)
	// Open opens a file or URL with the desktop's default application.
	Open func(target string) error
	// StdinIsTerminal reports whether prompts can be answered.
	StdinIsTerminal func() bool
	// ReadSecret reads a line without echo (falls back to a plain line).
	ReadSecret func(prompt string) (string, error)
	HTTPClient *http.Client
	// PollInterval is the delay between status checks while waiting.
	PollInterval time.Duration

	in *lineReader
}

// New returns an App wired to the real OS.
func New() *App {
	a := &App{
		Stdin: os.Stdin, Stdout: os.Stdout, Stderr: os.Stderr,
		Getenv: os.Getenv, UserConfigDir: os.UserConfigDir, LookPath: exec.LookPath,
		Exec: runInteractive, Open: openDefault,
		StdinIsTerminal: func() bool {
			fi, err := os.Stdin.Stat()
			return err == nil && fi.Mode()&os.ModeCharDevice != 0
		},
		PollInterval: 3 * time.Second,
	}
	a.ReadSecret = a.readSecretTTY
	return a
}

// command is one tb subcommand.
type command struct {
	name    string
	aliases []string
	args    string // usage synopsis after the name
	summary string
	run     func(cx *cmdCtx, args []string) error
}

var commands []*command

func init() {
	commands = []*command{
		{name: "login", args: "[<url>] [--token-stdin | --username <u>] [--profile <name>]", summary: "log in to a dashboard and save an API token", run: cmdLogin},
		{name: "logout", args: "[--profile <name>]", summary: "remove a saved profile (revokes tokens tb created)", run: cmdLogout},
		{name: "profiles", args: "", summary: "list saved profiles", run: cmdProfiles},
		{name: "use", args: "<profile>", summary: "switch the current profile", run: cmdUse},
		{name: "whoami", args: "", summary: "show the logged-in user", run: cmdWhoami},
		{name: "templates", aliases: []string{"tpl"}, args: "", summary: "list templates (catalog and personal)", run: cmdTemplates},
		{name: "template", args: "save|ls|rm ...", summary: "manage personal templates (save a device as template)", run: cmdTemplate},
		{name: "create", args: "<template> [--name] [--ttl 4h] [--vcpus] [--ram] [--disk] [--node] [--network offline] [--folder] [--tag] [--priority] [--preempt] [--wait]", summary: "create a device", run: cmdCreate},
		{name: "list", aliases: []string{"ls", "ps"}, args: "[--folder <folder|none>] [--tag <tag>]", summary: "list devices", run: cmdList},
		{name: "show", aliases: []string{"get", "info"}, args: "[<device>]", summary: "show a device", run: cmdShow},
		{name: "folder", args: "ls|create|set|rename|rm ...", summary: "manage folders that group your devices", run: cmdFolder},
		{name: "mv", args: "[<device>] <folder|none>", summary: "put a device into a folder (or take it out)", run: cmdMv},
		{name: "tag", args: "[<device>] +tag -tag ...", summary: "add or remove tags of a device", run: cmdTag},
		{name: "priority", args: "[<device>] low|normal|high|critical|inherit", summary: "set the priority of a device (decides what is stopped for room)", run: cmdPriority},
		{name: "wait", args: "[<device>] [--timeout 15m]", summary: "wait until a device is ready", run: cmdWait},
		{name: "ssh", args: "[<device>] [-- <command>...]", summary: "open an SSH session (or run a command)", run: cmdSSH},
		{name: "ssh-config", args: "[<device>]", summary: "print an OpenSSH config block for the device", run: cmdSSHConfig},
		{name: "rdp", args: "[<device>] [--open | --file <path>]", summary: "show RDP connection info or open an RDP client", run: cmdRDP},
		{name: "vnc", args: "[<device>] [--open]", summary: "show VNC connection info or open a VNC viewer", run: cmdVNC},
		{name: "start", args: "[<device>] [--preempt] [--wait]", summary: "power a device on", run: cmdStart},
		{name: "stop", args: "[<device>] [--wait]", summary: "power a device off", run: cmdStop},
		{name: "restart", args: "[<device>] [--wait]", summary: "power a device off and on again", run: cmdRestart},
		{name: "extend", args: "[<device>] <duration>", summary: "extend the expiry of a device", run: cmdExtend},
		{name: "rm", aliases: []string{"delete", "destroy"}, args: "<device>... [--yes] [--wait]", summary: "delete devices", run: cmdRm},
		{name: "resize", args: "[<device>] [--vcpus] [--ram] [--disk] [--cpu-cap] [--apply auto|next_restart|restart] [--preempt]", summary: "change the resources of a device", run: cmdResize},
		{name: "share", args: "add|rm|ls [<device>] ...", summary: "share a device with other users", run: cmdShare},
		{name: "backup", args: "create|list|restore|rm|schedule|export|download|restore-new ...", summary: "manage device backups", run: cmdBackup},
		{name: "backups", args: "[--all]", summary: "list off-node backups (they survive deleting the device)", run: cmdBackups},
		{name: "move", args: "[<device>] [--node <node>] [--wait]", summary: "admin: move a device to another node", run: cmdMove},
		{name: "node", args: "drain|undrain <node>", summary: "admin: drain a node (move its devices away)", run: cmdNode},
		{name: "password", args: "show|reset [<device>]", summary: "show or reset a device password", run: cmdPassword},
		{name: "version", args: "", summary: "print client and server version", run: cmdVersion},
		{name: "help", args: "[<command>]", summary: "show help", run: cmdHelp},
	}
}

func findCommand(name string) *command {
	for _, c := range commands {
		if c.name == name {
			return c
		}
		for _, al := range c.aliases {
			if al == name {
				return c
			}
		}
	}
	return nil
}

// Run executes tb with args (without the program name) and returns the exit code.
func (a *App) Run(args []string) int {
	err := a.run(args)
	if err == nil {
		return ExitOK
	}
	code := exitCode(err)
	var se silentExit
	if !errors.As(err, &se) {
		fmt.Fprintln(a.Stderr, "tb:", err)
	}
	return code
}

func (a *App) run(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	cx := &cmdCtx{App: a, ctx: ctx}
	// Global flags before the command.
	for len(args) > 0 && strings.HasPrefix(args[0], "-") {
		switch f := args[0]; {
		case f == "--profile" || f == "-profile" || f == "-p":
			if len(args) < 2 {
				return usageErrorf("%s needs a value", f)
			}
			cx.profile, args = args[1], args[2:]
		case strings.HasPrefix(f, "--profile="):
			cx.profile, args = strings.TrimPrefix(f, "--profile="), args[1:]
		case f == "--json":
			cx.json, args = true, args[1:]
		case f == "-h" || f == "--help":
			return cmdHelp(cx, nil)
		case f == "-v" || f == "--version":
			return cmdVersion(cx, nil)
		default:
			return usageErrorf("unknown flag %s (see 'tb help')", f)
		}
	}
	if len(args) == 0 {
		a.printUsage(a.Stderr)
		return silentExit(ExitUsage)
	}
	c := findCommand(args[0])
	if c == nil {
		return usageErrorf("unknown command %q (see 'tb help')", args[0])
	}
	cx.cmd = c
	return c.run(cx, args[1:])
}

func (a *App) printUsage(w io.Writer) {
	fmt.Fprint(w, `tb - command-line client for Tossbox

Usage: tb [--profile <name>] <command> [arguments] [flags]

Commands:
`)
	for _, c := range commands {
		fmt.Fprintf(w, "  %-11s %s\n", c.name, c.summary)
	}
	fmt.Fprint(w, `
<device> is a device ID, ID prefix, name or hostname. Without it, commands use
the device created last by 'tb create'.

Environment: TOSSBOX_URL, TOSSBOX_TOKEN (override the profile, for CI),
TOSSBOX_PROFILE, TOSSBOX_CONFIG (config file path).

Run 'tb help <command>' for the flags of a command. Docs: docs/CLI.md
`)
}

func cmdHelp(cx *cmdCtx, args []string) error {
	if len(args) == 0 {
		cx.printUsage(cx.Stdout)
		return nil
	}
	c := findCommand(args[0])
	if c == nil {
		return usageErrorf("unknown command %q", args[0])
	}
	cx.cmd = c
	return c.run(cx, []string{"-h"})
}

// cmdCtx is the state of one invocation.
type cmdCtx struct {
	*App
	ctx     context.Context
	cmd     *command
	profile string
	json    bool

	cfg    *Config
	target *Target
	cl     *Client
}

// flags returns a flag set for the current command with the common flags.
func (cx *cmdCtx) flags(withJSON bool) *flag.FlagSet {
	name := "tb"
	if cx.cmd != nil {
		name = "tb " + cx.cmd.name
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(cx.Stderr)
	fs.StringVar(&cx.profile, "profile", cx.profile, "profile to use (default: current profile)")
	if withJSON {
		fs.BoolVar(&cx.json, "json", cx.json, "print the API's JSON answer")
	}
	fs.Usage = func() {
		if cx.cmd != nil {
			fmt.Fprintf(cx.Stderr, "Usage: tb %s %s\n\n%s.\n\nFlags:\n", cx.cmd.name, cx.cmd.args, upperFirst(cx.cmd.summary))
		}
		fs.PrintDefaults()
	}
	return fs
}

// parse parses flags anywhere between positional arguments ("tb create
// debian-13 --ttl 4h"). Everything after "--" is returned as passthrough.
func parse(fs *flag.FlagSet, args []string) (pos, passthrough []string, err error) {
	for i, a := range args {
		if a == "--" {
			args, passthrough = args[:i], append([]string{}, args[i+1:]...)
			break
		}
	}
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, nil, silentExit(ExitOK)
			}
			return nil, nil, &exitError{code: ExitUsage, err: err}
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return pos, passthrough, nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

func (cx *cmdCtx) config() (*Config, error) {
	if cx.cfg == nil {
		c, err := cx.loadConfig()
		if err != nil {
			return nil, err
		}
		cx.cfg = c
	}
	return cx.cfg, nil
}

// client returns the API client for the selected profile / environment.
func (cx *cmdCtx) client() (*Client, error) {
	if cx.cl != nil {
		return cx.cl, nil
	}
	cfg, err := cx.config()
	if err != nil {
		return nil, err
	}
	t, err := cx.resolve(cfg, cx.profile)
	if err != nil {
		return nil, err
	}
	cx.target = t
	cx.cl = cx.newClient(t.Profile.URL, t.Profile.Token)
	return cx.cl, nil
}

func (a *App) newClient(url, token string) *Client {
	c := NewClient(url, token)
	if a.HTTPClient != nil {
		c.HTTP = a.HTTPClient
	}
	return c
}

// lastDevice returns the remembered device of the current dashboard.
func (cx *cmdCtx) lastDevice() string {
	if cx.cfg == nil || cx.target == nil {
		return ""
	}
	return cx.cfg.LastDevice[cx.target.Profile.URL]
}

func (cx *cmdCtx) setLastDevice(id string) {
	if cx.cfg == nil || cx.target == nil {
		return
	}
	u := cx.target.Profile.URL
	if cx.cfg.LastDevice[u] == id {
		return
	}
	if id == "" {
		delete(cx.cfg.LastDevice, u)
	} else {
		cx.cfg.LastDevice[u] = id
	}
	if err := cx.cfg.save(); err != nil {
		fmt.Fprintln(cx.Stderr, "tb: warning: could not save config:", err)
	}
}

// device resolves a device argument (ID, ID prefix, name, hostname or FQDN;
// empty = last created device).
func (cx *cmdCtx) device(arg string) (*Device, error) {
	cl, err := cx.client()
	if err != nil {
		return nil, err
	}
	if arg == "" {
		id := cx.lastDevice()
		if id == "" {
			return nil, usageErrorf("no device given (and no device created with 'tb create' yet)")
		}
		d, err := cl.Device(cx.ctx, id)
		if IsNotFound(err) {
			cx.setLastDevice("")
			return nil, notFoundf("the last created device %s no longer exists; name a device", id)
		}
		return d, err
	}
	if looksLikeUUID(arg) {
		d, err := cl.Device(cx.ctx, strings.ToLower(arg))
		if err == nil || !IsNotFound(err) {
			return d, err
		}
	}
	list, _, err := cl.Devices(cx.ctx, false)
	if err != nil {
		return nil, err
	}
	d, err := matchDevice(list, arg)
	if err != nil {
		return nil, err
	}
	return d, nil
}

// matchDevice finds arg among devices: exact ID, name, hostname or FQDN
// (case-insensitive), else a unique ID prefix of at least 4 characters.
func matchDevice(list []Device, arg string) (*Device, error) {
	var hits []*Device
	for i := range list {
		d := &list[i]
		if strings.EqualFold(d.ID, arg) || strings.EqualFold(d.Name, arg) || strings.EqualFold(d.Hostname, arg) || strings.EqualFold(d.FQDN, arg) {
			hits = append(hits, d)
		}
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
		return nil, notFoundf("no device %q", arg)
	case 1:
		return hits[0], nil
	}
	var names []string
	for _, d := range hits {
		names = append(names, fmt.Sprintf("%s (%s, owner %s)", d.Name, d.ID, d.Owner.Username))
	}
	sort.Strings(names)
	return nil, usageErrorf("%q matches several devices, use the ID: %s", arg, strings.Join(names, "; "))
}

func looksLikeUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if r != '-' {
				return false
			}
		case (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F'):
		default:
			return false
		}
	}
	return true
}

// oneDeviceArg returns the optional single device argument.
func oneDeviceArg(pos []string) (string, error) {
	switch len(pos) {
	case 0:
		return "", nil
	case 1:
		return pos[0], nil
	}
	return "", usageErrorf("too many arguments: %s", strings.Join(pos[1:], " "))
}

// printJSON pretty-prints raw JSON from the server.
func (cx *cmdCtx) printJSON(raw []byte) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		_, err = cx.Stdout.Write(raw)
		return err
	}
	enc := json.NewEncoder(cx.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// confirm asks a yes/no question; without a terminal it refuses.
func (cx *cmdCtx) confirm(question string) (bool, error) {
	if !cx.StdinIsTerminal() {
		return false, usageErrorf("%s: refusing without a terminal; pass --yes", question)
	}
	fmt.Fprintf(cx.Stderr, "%s [y/N] ", question)
	line, err := cx.readLine()
	if err != nil {
		return false, err
	}
	line = strings.ToLower(strings.TrimSpace(line))
	return line == "y" || line == "yes", nil
}

// runInteractive runs a program with tb's stdio; tb ignores Ctrl-C meanwhile
// so the child (ssh) handles it.
func runInteractive(name string, args, env []string) (int, error) {
	c := exec.Command(name, args...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	if env != nil {
		c.Env = env
	}
	signal.Ignore(os.Interrupt)
	defer signal.Reset(os.Interrupt)
	err := c.Run()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 0, err
	}
	return 0, nil
}

// openDefault opens target (file or URL) in the default application.
func openDefault(target string) error {
	var c *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		c = exec.Command("open", target)
	case "windows":
		c = exec.Command("rundll32", "url.dll,FileProtocolHandler", target)
	default:
		c = exec.Command("xdg-open", target)
	}
	return c.Start()
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}
