package tbcli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func cmdLogin(cx *cmdCtx, args []string) error {
	fs := cx.flags(false)
	tokenStdin := fs.Bool("token-stdin", false, "read the API token from stdin (for scripts)")
	username := fs.String("username", "", "log in with this user and create an API token")
	passwordStdin := fs.Bool("password-stdin", false, "read the password from stdin (with --username)")
	tokenName := fs.String("token-name", "", "name of the created API token (default: tb@<hostname>)")
	expires := fs.Int("expires-days", 0, "expiry of the created API token in days (0 = never)")
	identity := fs.String("ssh-identity", "", "private key file tb ssh passes to ssh (-i)")
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	cfg, err := cx.config()
	if err != nil {
		return err
	}
	name := cx.profile
	if name == "" {
		name = cfg.Current
	}
	if name == "" {
		name = defaultProfile
	}
	old := cfg.Profiles[name]
	var url string
	switch {
	case len(pos) > 1:
		return usageErrorf("too many arguments")
	case len(pos) == 1:
		url = pos[0]
	case old != nil:
		url = old.URL
	case cx.Getenv("TOSSBOX_URL") != "":
		url = cx.Getenv("TOSSBOX_URL")
	default:
		return usageErrorf("usage: tb login <dashboard url>")
	}
	url = normalizeURL(url)
	cl := cx.newClient(url, "")
	info, err := cl.Info(cx.ctx)
	if err != nil {
		return fmt.Errorf("%s doesn't look like a Tossbox dashboard: %w", url, err)
	}

	p := &Profile{URL: url, SSHIdentity: *identity}
	if old != nil && p.SSHIdentity == "" {
		p.SSHIdentity = old.SSHIdentity
	}
	if p.SSHIdentity != "" {
		if abs, err := filepath.Abs(expandHome(p.SSHIdentity)); err == nil {
			p.SSHIdentity = abs
		}
	}
	var token string
	switch {
	case *tokenStdin:
		if token, err = cx.readLine(); err != nil {
			return fmt.Errorf("reading token: %w", err)
		}
	case *username != "":
	default:
		if !cx.StdinIsTerminal() {
			return usageErrorf("no terminal: use --token-stdin or --username with --password-stdin")
		}
		fmt.Fprintf(cx.Stderr, "Create an API token in the dashboard (%s, Profile page → API tokens) or leave it empty to log in with username and password.\n", url)
		if token, err = cx.ReadSecret("API token: "); err != nil {
			return err
		}
		if strings.TrimSpace(token) == "" {
			if *username, err = cx.prompt("Username: "); err != nil {
				return err
			}
		}
	}
	token = strings.TrimSpace(token)
	if token == "" {
		u := strings.TrimSpace(*username)
		if u == "" {
			return usageErrorf("no API token and no username given")
		}
		var pw string
		if *passwordStdin {
			pw, err = cx.readLine()
		} else {
			pw, err = cx.ReadSecret("Password: ")
		}
		if err != nil {
			return err
		}
		tn := *tokenName
		if tn == "" {
			host, _ := os.Hostname()
			tn = "tb@" + orDash(host)
		}
		sess := cx.newClient(url, "")
		if err := sess.Login(cx.ctx, u, pw); err != nil {
			return err
		}
		tok, err := sess.CreateToken(cx.ctx, tn, *expires)
		sess.Logout(cx.ctx)
		if err != nil {
			return fmt.Errorf("creating API token: %w", err)
		}
		token, p.TokenID = tok.Token, tok.ID
	}
	p.Token = token
	me, _, err := cx.newClient(url, token).Me(cx.ctx)
	if err != nil {
		return fmt.Errorf("checking the token: %w", err)
	}
	cfg.Profiles[name] = p
	cfg.Current = name
	if err := cfg.save(); err != nil {
		return err
	}
	fmt.Fprintf(cx.Stdout, "Logged in to %s (version %s) as %s, profile %q (%s).\n", url, orDash(info.Version), me.Username, name, cfg.path)
	if old != nil && old.TokenID != "" && old.TokenID != p.TokenID {
		// tb made the previous token; it's no longer used.
		if err := cx.newClient(url, old.Token).DeleteToken(cx.ctx, old.TokenID); err == nil {
			fmt.Fprintln(cx.Stderr, "Revoked the previous token of this profile.")
		}
	}
	return nil
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if h, err := os.UserHomeDir(); err == nil {
			return filepath.Join(h, p[1:])
		}
	}
	return p
}

func cmdLogout(cx *cmdCtx, args []string) error {
	fs := cx.flags(false)
	keep := fs.Bool("keep-token", false, "don't revoke the API token tb created at login")
	if err := mustNoArgs(fs, args); err != nil {
		return err
	}
	cfg, err := cx.config()
	if err != nil {
		return err
	}
	name := cx.profile
	if name == "" {
		name = cfg.Current
	}
	p, ok := cfg.Profiles[name]
	if !ok {
		return notFoundf("no profile %q", name)
	}
	if p.TokenID != "" && !*keep {
		if err := cx.newClient(p.URL, p.Token).DeleteToken(cx.ctx, p.TokenID); err != nil && !IsNotFound(err) {
			fmt.Fprintln(cx.Stderr, "tb: warning: could not revoke the API token:", err)
		}
	}
	delete(cfg.Profiles, name)
	if cfg.Current == name {
		cfg.Current = ""
		if names := cfg.profileNames(); len(names) == 1 {
			cfg.Current = names[0]
		}
	}
	if err := cfg.save(); err != nil {
		return err
	}
	fmt.Fprintf(cx.Stdout, "Removed profile %q.\n", name)
	return nil
}

func cmdProfiles(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	if err := mustNoArgs(fs, args); err != nil {
		return err
	}
	cfg, err := cx.config()
	if err != nil {
		return err
	}
	type row struct {
		Name    string `json:"name"`
		URL     string `json:"url"`
		Current bool   `json:"current"`
	}
	rows := []row{}
	for _, n := range cfg.profileNames() {
		rows = append(rows, row{n, cfg.Profiles[n].URL, n == cfg.Current})
	}
	if cx.json {
		b, _ := json.Marshal(rows)
		return cx.printJSON(b)
	}
	if len(rows) == 0 {
		fmt.Fprintln(cx.Stderr, "No profiles. Run 'tb login <url>'.")
		return nil
	}
	tw := newTable(cx.Stdout)
	fmt.Fprintln(tw, "\tPROFILE\tURL")
	for _, r := range rows {
		mark := ""
		if r.Current {
			mark = "*"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\n", mark, r.Name, r.URL)
	}
	return tw.Flush()
}

func cmdUse(cx *cmdCtx, args []string) error {
	fs := cx.flags(false)
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return usageErrorf("usage: tb use <profile>")
	}
	cfg, err := cx.config()
	if err != nil {
		return err
	}
	if _, ok := cfg.Profiles[pos[0]]; !ok {
		return notFoundf("no profile %q (known: %s)", pos[0], strings.Join(cfg.profileNames(), ", "))
	}
	cfg.Current = pos[0]
	if err := cfg.save(); err != nil {
		return err
	}
	fmt.Fprintf(cx.Stdout, "Using profile %q (%s).\n", pos[0], cfg.Profiles[pos[0]].URL)
	return nil
}

func cmdWhoami(cx *cmdCtx, args []string) error {
	fs := cx.flags(true)
	if err := mustNoArgs(fs, args); err != nil {
		return err
	}
	cl, err := cx.client()
	if err != nil {
		return err
	}
	me, raw, err := cl.Me(cx.ctx)
	if err != nil {
		return err
	}
	if cx.json {
		return cx.printJSON(raw)
	}
	where := cl.BaseURL
	if cx.target.ProfileName != "" {
		where += fmt.Sprintf(" (profile %q)", cx.target.ProfileName)
	}
	fmt.Fprintf(cx.Stdout, "%s (%s) at %s, %d SSH key(s)\n", me.Username, me.Role, where, len(me.SSHKeys))
	return nil
}

func mustNoArgs(fs *flag.FlagSet, args []string) error {
	pos, _, err := parse(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return usageErrorf("unexpected argument %q", pos[0])
	}
	return nil
}
