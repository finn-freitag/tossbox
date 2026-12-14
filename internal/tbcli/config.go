package tbcli

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Profile is one saved dashboard login.
type Profile struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	// TokenID is set when tb created the token itself (login with username
	// and password), so tb logout can revoke it.
	TokenID string `json:"token_id,omitempty"`
	// SSHIdentity is a private key file passed to ssh with -i.
	SSHIdentity string `json:"ssh_identity,omitempty"`
}

// Config is the tb config file (0600, in the user config dir).
type Config struct {
	Current  string              `json:"current"`
	Profiles map[string]*Profile `json:"profiles"`
	// LastDevice remembers the last created/used device per dashboard URL,
	// so "tb create ... && tb ssh" works without repeating the name.
	LastDevice map[string]string `json:"last_device,omitempty"`

	path string
}

const defaultProfile = "default"

// configPath returns the config file location: $TOSSBOX_CONFIG or
// <user config dir>/tossbox/config.json.
func (a *App) configPath() (string, error) {
	if p := a.Getenv("TOSSBOX_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := a.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("no config directory: %w (set TOSSBOX_CONFIG)", err)
	}
	return filepath.Join(dir, "tossbox", "config.json"), nil
}

func (a *App) loadConfig() (*Config, error) {
	p, err := a.configPath()
	if err != nil {
		return nil, err
	}
	c := &Config{path: p}
	b, err := os.ReadFile(p)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, c); err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
	}
	if c.Profiles == nil {
		c.Profiles = map[string]*Profile{}
	}
	if c.LastDevice == nil {
		c.LastDevice = map[string]string{}
	}
	return c, nil
}

// save writes the config atomically with mode 0600 (it holds API tokens).
func (c *Config) save() error {
	if err := os.MkdirAll(filepath.Dir(c.path), 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(c.path), ".config-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), c.path)
}

func (c *Config) profileNames() []string {
	names := make([]string, 0, len(c.Profiles))
	for n := range c.Profiles {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// Target is the resolved dashboard + credentials of one invocation.
type Target struct {
	ProfileName string // "" when only environment variables are used
	Profile     Profile
}

// resolve picks the dashboard: --profile / $TOSSBOX_PROFILE / current
// profile, with $TOSSBOX_URL and $TOSSBOX_TOKEN overriding (CI).
func (a *App) resolve(cfg *Config, profileFlag string) (*Target, error) {
	name := profileFlag
	if name == "" {
		name = a.Getenv("TOSSBOX_PROFILE")
	}
	explicit := name != ""
	if name == "" {
		name = cfg.Current
	}
	if name == "" && len(cfg.Profiles) == 1 {
		name = cfg.profileNames()[0]
	}
	t := &Target{}
	if p, ok := cfg.Profiles[name]; ok {
		t.ProfileName, t.Profile = name, *p
	} else if explicit {
		return nil, usageErrorf("no profile %q (known: %s)", name, strings.Join(cfg.profileNames(), ", "))
	}
	envURL, envToken := a.Getenv("TOSSBOX_URL"), a.Getenv("TOSSBOX_TOKEN")
	if envURL != "" && envURL != t.Profile.URL {
		// A different dashboard: don't send the profile's token there.
		t.Profile = Profile{URL: envURL, SSHIdentity: t.Profile.SSHIdentity}
		t.ProfileName = ""
	}
	if envToken != "" {
		t.Profile.Token = envToken
	}
	if t.Profile.URL == "" {
		return nil, &exitError{code: ExitAuth, err: errors.New("not logged in: run 'tb login <url>' or set TOSSBOX_URL and TOSSBOX_TOKEN")}
	}
	if t.Profile.Token == "" {
		return nil, &exitError{code: ExitAuth, err: errors.New("no API token: run 'tb login' or set TOSSBOX_TOKEN")}
	}
	t.Profile.URL = normalizeURL(t.Profile.URL)
	return t, nil
}

// normalizeURL adds https:// if missing and strips a trailing slash or /api.
func normalizeURL(u string) string {
	u = strings.TrimSpace(u)
	if !strings.Contains(u, "://") {
		u = "https://" + u
	}
	u = strings.TrimRight(u, "/")
	u = strings.TrimSuffix(u, "/api")
	return u
}
