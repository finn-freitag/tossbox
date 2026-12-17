package tbcli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"time"

	"github.com/finn-freitag/tossbox/internal/version"
)

// Client talks to the Tossbox REST API (docs/API.md). It only depends on the
// documented JSON contract, not on the dashboard's internal packages.
type Client struct {
	BaseURL string // e.g. https://servers.example.com (without /api)
	Token   string // API token (Bearer); empty for cookie sessions
	HTTP    *http.Client
}

// NewClient returns a client for baseURL with a sensible timeout.
func NewClient(baseURL, token string) *Client {
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: token, HTTP: &http.Client{Timeout: 60 * time.Second, CheckRedirect: dropAuthOnRedirect}}
}

// dropAuthOnRedirect follows redirects but never sends the bearer token to
// another host or over a downgraded scheme (https -> http), where a
// misconfigured proxy or a man in the middle could read it.
func dropAuthOnRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	first := via[0]
	if req.URL.Host != first.URL.Host || (first.URL.Scheme == "https" && req.URL.Scheme != "https") {
		req.Header.Del("Authorization")
	}
	return nil
}

// APIError is a non-2xx answer of the API ({"error": "...", "code": "..."}).
type APIError struct {
	Status  int
	Code    string
	Message string
	// Preemption is set on a 409 no_capacity: the running devices that
	// could be stopped to make room.
	Preemption *Preemption
}

// Preemption is the "preemption" object of a 409 no_capacity answer.
type Preemption struct {
	Possible   bool `json:"possible"`
	Candidates []struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Owner    Ref    `json:"owner"`
		Priority string `json:"priority"`
		RAMMB    int64  `json:"ram_mb"`
	} `json:"candidates"`
	FreedRAMMB int64 `json:"freed_ram_mb"`
}

func (e *APIError) Error() string {
	if e.Message == "" {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return e.Message
}

// IsNotFound reports whether err is a 404 / not_found API error.
func IsNotFound(err error) bool {
	var ae *APIError
	return errors.As(err, &ae) && (ae.Code == "not_found" || ae.Status == http.StatusNotFound)
}

// do sends a request and decodes a JSON answer into out (if non-nil). It
// returns the raw body so callers can print exactly what the server sent.
func (c *Client) do(ctx context.Context, method, path string, body, out any) ([]byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "tb/"+version.Version)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	} else {
		// Cookie sessions (tb login with username/password) need the CSRF
		// header on writes; harmless otherwise.
		req.Header.Set("X-Tossbox-CSRF", "1")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return raw, apiError(method, path, resp.StatusCode, raw)
	}
	if out != nil && len(raw) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			return raw, fmt.Errorf("unexpected answer from %s: %w", path, err)
		}
	}
	return raw, nil
}

// doText is do for endpoints answering with plain text or files.
func (c *Client) doText(ctx context.Context, path string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "tb/"+version.Version)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, apiError(http.MethodGet, path, resp.StatusCode, raw)
	}
	return raw, nil
}

func apiError(method, path string, status int, raw []byte) *APIError {
	ae := &APIError{Status: status}
	var e struct {
		Error      string      `json:"error"`
		Code       string      `json:"code"`
		Preemption *Preemption `json:"preemption"`
	}
	if json.Unmarshal(raw, &e) == nil {
		ae.Code, ae.Message, ae.Preemption = e.Code, e.Error, e.Preemption
	}
	if ae.Message == "" {
		ae.Message = fmt.Sprintf("%s %s: HTTP %d", method, path, status)
	}
	return ae
}

func esc(s string) string { return url.PathEscape(s) }

// ---- API objects (only the fields tb uses; --json prints the raw answer)

// Info is GET /api/info.
type Info struct {
	Version          string `json:"version"`
	BaseDomain       string `json:"base_domain"`
	GuacamoleEnabled bool   `json:"guacamole_enabled"`
}

// User is GET /api/auth/me.
type User struct {
	ID       string   `json:"id"`
	Username string   `json:"username"`
	Role     string   `json:"role"`
	SSHKeys  []string `json:"ssh_keys"`
}

// Resources of a device or template.
type Resources struct {
	VCPUs         int `json:"vcpus"`
	CPUCapPercent int `json:"cpu_cap_percent"`
	RAMMB         int `json:"ram_mb"`
	StorageGB     int `json:"storage_gb"`
}

// Template is one entry of GET /api/templates.
type Template struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Description       string    `json:"description"`
	Family            string    `json:"family"`
	AvailableDrivers  []string  `json:"available_drivers"`
	SupportedServices []string  `json:"supported_services"`
	DefaultServices   []string  `json:"default_services"`
	MinResources      Resources `json:"min_resources"`
	DefaultResources  Resources `json:"default_resources"`
	License           bool      `json:"license"`
}

// NodeSummary is a node as listed in GET /api/create-options.
type NodeSummary struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Status  string   `json:"status"`
	Drivers []string `json:"drivers"`
}

// CreateOptions is the subset of GET /api/create-options tb needs.
type CreateOptions struct {
	Nodes []NodeSummary `json:"nodes"`
}

// Service is an exposed device service.
type Service struct {
	Name         string `json:"name"`
	Port         int    `json:"port"`
	InternalPort int    `json:"internal_port"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	Connect      string `json:"connect"`
}

// Host returns the host name clients connect to, taken from the service's
// connect string (it differs from the FQDN for tailscale/none exposure).
func (s Service) Host() string {
	c := s.Connect
	if i := strings.Index(c, "://"); i >= 0 {
		c = c[i+3:]
	}
	if f := strings.Fields(c); len(f) > 0 {
		c = f[len(f)-1] // "ssh -p 40000 user@host" -> "user@host"
	}
	if i := strings.LastIndex(c, "@"); i >= 0 {
		c = c[i+1:]
	}
	if i := strings.IndexByte(c, '/'); i >= 0 {
		c = c[:i]
	}
	if h, _, ok := strings.Cut(c, ":"); ok && !strings.Contains(h, "[") {
		c = h
	}
	return c
}

// Ref references another object.
type Ref struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Username string `json:"username"`
	Family   string `json:"family"`
}

// Backup is one device backup.
type Backup struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Scheduled  bool       `json:"scheduled"`
	State      string     `json:"state"`
	Message    string     `json:"message"`
	Error      string     `json:"error"`
	SizeMB     int64      `json:"size_mb"`
	CreatedAt  time.Time  `json:"created_at"`
	CapturedAt *time.Time `json:"captured_at"`
	// Export is the backup's off-node copy (nil = none).
	Export *struct {
		ArtifactID string `json:"artifact_id"`
		State      string `json:"state"`
		Error      string `json:"error"`
	} `json:"export"`
}

// Backups is the backup section of a device.
type Backups struct {
	Supported       bool     `json:"supported"`
	ExportSupported bool     `json:"export_supported"`
	Items           []Backup `json:"items"`
	Schedule        struct {
		IntervalHours int        `json:"interval_hours"`
		Keep          int        `json:"keep"`
		NextAt        *time.Time `json:"next_at"`
	} `json:"schedule"`
	Restore struct {
		Pending  bool   `json:"pending"`
		BackupID string `json:"backup_id"`
		Error    string `json:"error"`
	} `json:"restore"`
}

// Device is the device object of the API.
type Device struct {
	ID            string     `json:"id"`
	Name          string     `json:"name"`
	Hostname      string     `json:"hostname"`
	FQDN          string     `json:"fqdn"`
	Owner         Ref        `json:"owner"`
	Node          *Ref       `json:"node"`
	Driver        string     `json:"driver"`
	Template      Ref        `json:"template"`
	Resources     Resources  `json:"resources"`
	Power         string     `json:"power"`
	State         string     `json:"state"`
	Ready         bool       `json:"ready"`
	StatusMessage string     `json:"status_message"`
	InternalIP    string     `json:"internal_ip"`
	Exposure      string     `json:"exposure"`
	Services      []Service  `json:"services"`
	TTLHours      int        `json:"ttl_hours"`
	ExpiresAt     *time.Time `json:"expires_at"`
	CreatedAt     time.Time  `json:"created_at"`
	NetworkPolicy string     `json:"network_policy"`
	GPU           bool       `json:"gpu"`
	PasswordReset struct {
		Supported bool   `json:"supported"`
		Pending   bool   `json:"pending"`
		Error     string `json:"error"`
	} `json:"password_reset"`
	Backups Backups `json:"backups"`
	// Access is the caller's role (owner, admin, manager, user, viewer).
	Access string `json:"access"`
	Shared bool   `json:"shared"`
	// Move is the running move to another node (nil = none).
	Move *struct {
		ID    string `json:"id"`
		State string `json:"state"`
	} `json:"move"`
	// Folder (nil = none; recipients get the name only), tags and priority:
	// Priority is the device's own (empty = inherited), EffectivePriority
	// what counts.
	Folder            *Folder  `json:"folder"`
	Tags              []string `json:"tags"`
	Priority          string   `json:"priority"`
	EffectivePriority string   `json:"effective_priority"`
	// Preempted: stopped to make room for another device.
	Preempted *struct {
		At     time.Time `json:"at"`
		Reason string    `json:"reason"`
	} `json:"preempted"`
	// StartPending: starts when the devices stopped for it have shut down.
	StartPending *struct {
		Since    time.Time `json:"since"`
		Deadline time.Time `json:"deadline"`
	} `json:"start_pending"`

	// Raw is the JSON object as sent by the server (for --json).
	Raw json.RawMessage `json:"-"`
}

// Service returns the named service (zero value if the device has none),
// so --format templates can use {{(.Service "ssh").Port}}.
func (d *Device) Service(name string) Service {
	for _, s := range d.Services {
		if s.Name == name {
			return s
		}
	}
	return Service{}
}

// HasService reports whether the device exposes the named service.
func (d *Device) HasService(name string) bool { return d.Service(name).Name != "" }

// User returns the device's login user (from the first credential service).
func (d *Device) User() string {
	for _, s := range d.Services {
		if s.Username != "" {
			return s.Username
		}
	}
	return ""
}

// Password returns the device's password (from the first credential service).
func (d *Device) Password() string {
	for _, s := range d.Services {
		if s.Password != "" {
			return s.Password
		}
	}
	return ""
}

// Host returns the host name of the device's services (FQDN by default).
func (d *Device) Host() string {
	for _, s := range d.Services {
		if h := s.Host(); h != "" {
			return h
		}
	}
	return d.FQDN
}

// Failed reports whether the device ended up in a state it won't leave on its own.
func (d *Device) Failed() bool {
	return d.State == "failed" || d.State == "destroyed" || d.State == "destroying"
}

// CreateDeviceRequest is the body of POST /api/devices.
type CreateDeviceRequest struct {
	Name          string            `json:"name,omitempty"`
	TemplateID    string            `json:"template_id"`
	Driver        string            `json:"driver,omitempty"`
	NodeID        string            `json:"node_id,omitempty"`
	Resources     *Resources        `json:"resources,omitempty"`
	Services      *[]string         `json:"services,omitempty"`
	Exposure      string            `json:"exposure,omitempty"`
	Allowlist     []string          `json:"allowlist,omitempty"`
	TTLHours      int               `json:"ttl_hours"`
	License       *LicenseRequest   `json:"license,omitempty"`
	Power         string            `json:"power,omitempty"`
	Params        map[string]string `json:"params,omitempty"`
	NetworkPolicy string            `json:"network_policy,omitempty"`
	GPU           *bool             `json:"gpu,omitempty"`
	FolderID      string            `json:"folder_id,omitempty"`
	Tags          []string          `json:"tags,omitempty"`
	Priority      string            `json:"priority,omitempty"`
	Preempt       bool              `json:"preempt,omitempty"`
}

// LicenseRequest selects the Windows license option.
type LicenseRequest struct {
	Mode string `json:"mode"`
	Pool string `json:"pool,omitempty"`
}

// TokenCreated is the answer of POST /api/me/tokens.
type TokenCreated struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Token string `json:"token"`
}

// ---- endpoints

// Info returns GET /api/info (no auth).
func (c *Client) Info(ctx context.Context) (*Info, error) {
	var v Info
	_, err := c.do(ctx, http.MethodGet, "/api/info", nil, &v)
	return &v, err
}

// Me returns the authenticated user.
func (c *Client) Me(ctx context.Context) (*User, []byte, error) {
	var v User
	raw, err := c.do(ctx, http.MethodGet, "/api/auth/me", nil, &v)
	return &v, raw, err
}

// Login starts a cookie session (the client must have a cookie jar).
func (c *Client) Login(ctx context.Context, username, password string) error {
	if c.HTTP.Jar == nil {
		jar, _ := cookiejar.New(nil)
		c.HTTP.Jar = jar
	}
	_, err := c.do(ctx, http.MethodPost, "/api/auth/login", map[string]string{"username": username, "password": password}, nil)
	return err
}

// Logout ends a cookie session.
func (c *Client) Logout(ctx context.Context) error {
	_, err := c.do(ctx, http.MethodPost, "/api/auth/logout", nil, nil)
	return err
}

// CreateToken creates an API token for the current user.
func (c *Client) CreateToken(ctx context.Context, name string, expiresInDays int) (*TokenCreated, error) {
	var v TokenCreated
	_, err := c.do(ctx, http.MethodPost, "/api/me/tokens", map[string]any{"name": name, "expires_in_days": expiresInDays}, &v)
	return &v, err
}

// DeleteToken revokes an API token of the current user.
func (c *Client) DeleteToken(ctx context.Context, id string) error {
	_, err := c.do(ctx, http.MethodDelete, "/api/me/tokens/"+esc(id), nil, nil)
	return err
}

// Templates lists the templates visible to the user.
func (c *Client) Templates(ctx context.Context) ([]Template, []byte, error) {
	var v []Template
	raw, err := c.do(ctx, http.MethodGet, "/api/templates", nil, &v)
	return v, raw, err
}

// CreateOptions returns the create form data (nodes etc.).
func (c *Client) CreateOptions(ctx context.Context) (*CreateOptions, error) {
	var v CreateOptions
	_, err := c.do(ctx, http.MethodGet, "/api/create-options", nil, &v)
	return &v, err
}

// DeviceFilter selects devices by folder (ID or name; "none" = unfiled)
// and tags (all must match).
type DeviceFilter struct {
	Folder string
	Tags   []string
}

// Devices lists devices (own; admins: all unless mine).
func (c *Client) Devices(ctx context.Context, mine bool) ([]Device, []byte, error) {
	return c.DevicesFiltered(ctx, mine, DeviceFilter{})
}

// DevicesFiltered lists devices narrowed by folder and tags.
func (c *Client) DevicesFiltered(ctx context.Context, mine bool, f DeviceFilter) ([]Device, []byte, error) {
	q := url.Values{}
	if mine {
		q.Set("all", "false")
	}
	if f.Folder != "" {
		q.Set("folder", f.Folder)
	}
	for _, t := range f.Tags {
		q.Add("tag", t)
	}
	path := "/api/devices"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var raws []json.RawMessage
	raw, err := c.do(ctx, http.MethodGet, path, nil, &raws)
	if err != nil {
		return nil, raw, err
	}
	out := make([]Device, 0, len(raws))
	for _, r := range raws {
		d, err := decodeDevice(r)
		if err != nil {
			return nil, raw, err
		}
		out = append(out, *d)
	}
	return out, raw, nil
}

func decodeDevice(raw []byte) (*Device, error) {
	var d Device
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, fmt.Errorf("unexpected device object: %w", err)
	}
	d.Raw = append(json.RawMessage(nil), raw...)
	return &d, nil
}

func (c *Client) deviceCall(ctx context.Context, method, path string, body any) (*Device, error) {
	raw, err := c.do(ctx, method, path, body, nil)
	if err != nil {
		return nil, err
	}
	return decodeDevice(raw)
}

// Device returns one device by ID.
func (c *Client) Device(ctx context.Context, id string) (*Device, error) {
	return c.deviceCall(ctx, http.MethodGet, "/api/devices/"+esc(id), nil)
}

// CreateDevice creates a device.
func (c *Client) CreateDevice(ctx context.Context, req *CreateDeviceRequest) (*Device, error) {
	return c.deviceCall(ctx, http.MethodPost, "/api/devices", req)
}

// UpdateDevice patches a device (power, name, ttl_hours, allowlist).
func (c *Client) UpdateDevice(ctx context.Context, id string, patch map[string]any) (*Device, error) {
	return c.deviceCall(ctx, http.MethodPatch, "/api/devices/"+esc(id), patch)
}

// DeleteDevice deletes a device (asynchronously on the node).
func (c *Client) DeleteDevice(ctx context.Context, id string) error {
	_, err := c.do(ctx, http.MethodDelete, "/api/devices/"+esc(id), nil, nil)
	return err
}

// ResetPassword generates a new device password.
func (c *Client) ResetPassword(ctx context.Context, id string) (*Device, error) {
	return c.deviceCall(ctx, http.MethodPost, "/api/devices/"+esc(id)+"/reset-password", nil)
}

// CreateBackup requests a backup of the device; export also stores it off
// the node (nil = the admin's default).
func (c *Client) CreateBackup(ctx context.Context, id, name string, export *bool) (*Device, error) {
	var body any
	if name != "" || export != nil {
		m := map[string]any{}
		if name != "" {
			m["name"] = name
		}
		if export != nil {
			m["export"] = *export
		}
		body = m
	}
	return c.deviceCall(ctx, http.MethodPost, "/api/devices/"+esc(id)+"/backups", body)
}

// DeleteBackup deletes a backup (keepExport: keep its off-node copy).
func (c *Client) DeleteBackup(ctx context.Context, id, backup string, keepExport bool) (*Device, error) {
	p := "/api/devices/" + esc(id) + "/backups/" + esc(backup)
	if keepExport {
		p += "?keep_export=true"
	}
	return c.deviceCall(ctx, http.MethodDelete, p, nil)
}

// RestoreBackup restores the device from a backup.
func (c *Client) RestoreBackup(ctx context.Context, id, backup string) (*Device, error) {
	return c.deviceCall(ctx, http.MethodPost, "/api/devices/"+esc(id)+"/backups/"+esc(backup)+"/restore", nil)
}

// SetBackupSchedule sets the automatic backup schedule.
func (c *Client) SetBackupSchedule(ctx context.Context, id string, intervalHours, keep int, export *bool) (*Device, error) {
	body := map[string]any{"interval_hours": intervalHours, "keep": keep}
	if export != nil {
		body["export"] = *export
	}
	return c.deviceCall(ctx, http.MethodPut, "/api/devices/"+esc(id)+"/backup-schedule", body)
}

// RDPFile downloads the device's .rdp file.
func (c *Client) RDPFile(ctx context.Context, id string) ([]byte, error) {
	return c.doText(ctx, "/api/devices/"+esc(id)+"/rdp")
}
