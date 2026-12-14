package tbcli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// knownHostsFile is the per-device known_hosts file tb ssh uses: device
// ports and host names get reused by later devices, so a shared known_hosts
// would raise host key warnings; per device, keys are pinned on first use.
func (cx *cmdCtx) knownHostsFile(id string) (string, error) {
	for _, r := range id {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-') {
			return "", fmt.Errorf("unexpected device ID %q", id)
		}
	}
	p, err := cx.configPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(p), "known_hosts", id), nil
}

// sshService returns the device's SSH service or a helpful error.
func sshService(d *Device) (Service, error) {
	s := d.Service("ssh")
	if s.Name == "" {
		return s, &exitError{code: ExitConflict, err: fmt.Errorf("device %s has no SSH service", d.Name)}
	}
	return s, nil
}

// readyForConnect waits until the device is ready unless it already is.
func (cx *cmdCtx) readyForConnect(d *Device, noWait bool, timeout time.Duration) (*Device, error) {
	ok, err := readyCheck(d)
	if ok || noWait {
		return d, nil
	}
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(cx.Stderr, "Waiting for %s to be ready...\n", d.Name)
	return cx.waitReady(d, timeout, false)
}

func cmdSSH(cx *cmdCtx, args []string) error {
	fs := cx.flags(false)
	user := fs.String("user", "", "log in as this user instead of the device user")
	identity := fs.String("i", "", "private key file (default: the profile's ssh_identity)")
	forcePw := fs.Bool("password", false, "log in with the device password only (needs sshpass)")
	noPw := fs.Bool("no-password", false, "never use or print the device password")
	printOnly := fs.Bool("print", false, "print the ssh command instead of running it")
	noWait := fs.Bool("no-wait", false, "don't wait for the device to become ready")
	timeout := fs.Duration("timeout", defaultWaitTimeout, "maximum time to wait for the device")
	var opts stringList
	fs.Var(&opts, "o", "extra ssh option, e.g. -o ServerAliveInterval=30 (repeatable)")
	pos, remote, err := parse(fs, args)
	if err != nil {
		return err
	}
	arg, err := oneDeviceArg(pos)
	if err != nil {
		return err
	}
	if *forcePw && *noPw {
		return usageErrorf("--password and --no-password exclude each other")
	}
	d, err := cx.device(arg)
	if err != nil {
		return err
	}
	svc, err := sshService(d)
	if err != nil {
		return err
	}
	if !*printOnly {
		if d, err = cx.readyForConnect(d, *noWait, *timeout); err != nil {
			return err
		}
		svc = d.Service("ssh")
	}
	login := svc.Username
	if *user != "" {
		login = *user
	}
	id := *identity
	if id == "" {
		id = cx.target.Profile.SSHIdentity
	}
	kh, err := cx.knownHostsFile(d.ID)
	if err != nil {
		return err
	}
	sshArgs := []string{"-p", strconv.Itoa(svc.Port),
		"-o", "StrictHostKeyChecking=accept-new", "-o", "UserKnownHostsFile=" + kh}
	if id != "" {
		sshArgs = append(sshArgs, "-i", expandHome(id))
	}
	for _, o := range opts {
		sshArgs = append(sshArgs, "-o", o)
	}
	dest := svc.Host()
	if login != "" {
		dest = login + "@" + dest
	}
	sshArgs = append(sshArgs, dest)
	sshArgs = append(sshArgs, remote...)

	if *printOnly {
		fmt.Fprintln(cx.Stdout, shellJoin(append([]string{"ssh"}, sshArgs...)))
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(kh), 0o700); err != nil {
		return err
	}
	usePw := false
	pw := svc.Password
	if *user != "" && *user != svc.Username {
		pw = "" // the password belongs to the device user
	}
	if pw != "" && !*noPw {
		hasSSHPass := false
		if _, err := cx.LookPath("sshpass"); err == nil {
			hasSSHPass = true
		}
		switch {
		case *forcePw && !hasSSHPass:
			return usageErrorf("--password needs sshpass installed")
		case hasSSHPass:
			// ssh tries keys first; sshpass only answers a password prompt
			// if one comes (e.g. in CI without the account's private key).
			usePw = true
		case id == "" && cx.StdinIsTerminal() && !cx.userHasSSHKeys():
			fmt.Fprintf(cx.Stderr, "Password for %s: %s\n", login, pw)
		}
	}
	sshPath, err := cx.LookPath("ssh")
	if err != nil {
		return fmt.Errorf("no ssh client found in PATH: %w", err)
	}
	var code int
	if usePw {
		sp, _ := cx.LookPath("sshpass")
		env := append(os.Environ(), "SSHPASS="+pw)
		a := []string{"-e", sshPath}
		if *forcePw {
			a = append(a, "-o", "PreferredAuthentications=password,keyboard-interactive")
		}
		a = append(a, sshArgs...)
		code, err = cx.Exec(sp, a, env)
	} else {
		code, err = cx.Exec(sshPath, sshArgs, nil)
	}
	if err != nil {
		return err
	}
	if code != 0 {
		return silentExit(code)
	}
	return nil
}

// userHasSSHKeys reports whether the dashboard user has SSH keys (they are
// added to every new device, so ssh can log in without a password).
func (cx *cmdCtx) userHasSSHKeys() bool {
	me, _, err := cx.cl.Me(cx.ctx)
	return err == nil && len(me.SSHKeys) > 0
}

// shellJoin quotes args for a POSIX shell.
func shellJoin(args []string) string {
	out := make([]string, len(args))
	for i, a := range args {
		if a != "" && strings.IndexFunc(a, func(r rune) bool {
			return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./=:@,+%", r))
		}) < 0 {
			out[i] = a
			continue
		}
		out[i] = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
	}
	return strings.Join(out, " ")
}

func cmdSSHConfig(cx *cmdCtx, args []string) error {
	fs := cx.flags(false)
	alias := fs.String("alias", "", "Host alias (default: the device hostname)")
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
	svc, err := sshService(d)
	if err != nil {
		return err
	}
	kh, err := cx.knownHostsFile(d.ID)
	if err != nil {
		return err
	}
	name := *alias
	if name == "" {
		name = d.Hostname
	}
	fmt.Fprintf(cx.Stdout, "Host %s\n    HostName %s\n    Port %d\n", name, svc.Host(), svc.Port)
	if svc.Username != "" {
		fmt.Fprintf(cx.Stdout, "    User %s\n", svc.Username)
	}
	if id := cx.target.Profile.SSHIdentity; id != "" {
		fmt.Fprintf(cx.Stdout, "    IdentityFile %q\n", id)
	}
	fmt.Fprintf(cx.Stdout, "    StrictHostKeyChecking accept-new\n    UserKnownHostsFile %q\n", kh)
	return os.MkdirAll(filepath.Dir(kh), 0o700)
}

// connectInfo is the --json output of tb rdp / tb vnc.
type connectInfo struct {
	Device   string `json:"device"`
	Service  string `json:"service"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Address  string `json:"address"`
	Username string `json:"username,omitempty"`
	Password string `json:"password,omitempty"`
	URL      string `json:"url,omitempty"`
}

func remoteDesktop(cx *cmdCtx, args []string, service string) error {
	fs := cx.flags(true)
	open := fs.Bool("open", false, "open the default "+strings.ToUpper(service)+" client")
	var file *string
	if service == "rdp" {
		file = fs.String("file", "", "save a .rdp file to this path")
	}
	noWait := fs.Bool("no-wait", false, "don't wait for the device to become ready (with --open)")
	timeout := fs.Duration("timeout", defaultWaitTimeout, "maximum time to wait for the device")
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
	svc := d.Service(service)
	if svc.Name == "" {
		return &exitError{code: ExitConflict, err: fmt.Errorf("device %s has no %s service", d.Name, strings.ToUpper(service))}
	}
	ci := connectInfo{Device: d.Name, Service: service, Host: svc.Host(), Port: svc.Port,
		Username: svc.Username, Password: svc.Password}
	ci.Address = ci.Host + ":" + strconv.Itoa(ci.Port)
	if service == "vnc" {
		ci.URL = "vnc://" + ci.Address
	}
	if file != nil && *file != "" {
		b, err := cx.cl.RDPFile(cx.ctx, d.ID)
		if err != nil {
			return err
		}
		if err := os.WriteFile(*file, b, 0o644); err != nil {
			return err
		}
		fmt.Fprintf(cx.Stderr, "Saved %s.\n", *file)
	}
	if cx.json {
		b, _ := json.Marshal(ci)
		if err := cx.printJSON(b); err != nil {
			return err
		}
	} else {
		tw := newTable(cx.Stdout)
		fmt.Fprintf(tw, "Address:\t%s\n", ci.Address)
		if ci.URL != "" {
			fmt.Fprintf(tw, "URL:\t%s\n", ci.URL)
		}
		fmt.Fprintf(tw, "User:\t%s\n", orDash(ci.Username))
		fmt.Fprintf(tw, "Password:\t%s\n", orDash(ci.Password))
		if service == "vnc" && len(ci.Password) > 8 {
			fmt.Fprintf(tw, "\t(classic VNC clients only use the first 8 characters: %s)\n", ci.Password[:8])
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}
	if !*open {
		return nil
	}
	if d, err = cx.readyForConnect(d, *noWait, *timeout); err != nil {
		return err
	}
	target := ci.URL
	if service == "rdp" {
		b, err := cx.cl.RDPFile(cx.ctx, d.ID)
		if err != nil {
			return err
		}
		f, err := os.CreateTemp("", "tb-"+d.Hostname+"-*.rdp")
		if err != nil {
			return err
		}
		if _, err := f.Write(b); err != nil {
			f.Close()
			return err
		}
		f.Close()
		target = f.Name()
	}
	return cx.Open(target)
}

func cmdRDP(cx *cmdCtx, args []string) error { return remoteDesktop(cx, args, "rdp") }
func cmdVNC(cx *cmdCtx, args []string) error { return remoteDesktop(cx, args, "vnc") }
