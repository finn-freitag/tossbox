package tbcli

import (
	"context"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/finn-freitag/tossbox/internal/version"
)

// Endpoints of sharing, extend, resize, off-node backups, personal
// templates, moves and node draining (docs/API.md).

// Share is one entry of GET /api/devices/{id}/shares.
type Share struct {
	UserID    string    `json:"user_id"`
	Username  string    `json:"username"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
}

// OffNodeBackup is a backup in the dashboard's artifact storage.
type OffNodeBackup struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Owner     Ref    `json:"owner"`
	State     string `json:"state"`
	Message   string `json:"message"`
	Error     string `json:"error"`
	SizeBytes int64  `json:"size_bytes"`
	Driver    string `json:"driver"`
	Arch      string `json:"arch"`
	Device    struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Hostname string `json:"hostname"`
		Exists   bool   `json:"exists"`
	} `json:"device"`
	Template  Ref        `json:"template"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// UserTemplate is a personal template (GET /api/user-templates).
type UserTemplate struct {
	ID           string    `json:"id"`
	TemplateID   string    `json:"template_id"`
	Name         string    `json:"name"`
	Description  string    `json:"description"`
	Owner        Ref       `json:"owner"`
	State        string    `json:"state"`
	Message      string    `json:"message"`
	Error        string    `json:"error"`
	Shared       bool      `json:"shared"`
	BasedOn      Ref       `json:"based_on"`
	Driver       string    `json:"driver"`
	Arch         string    `json:"arch"`
	SizeBytes    int64     `json:"size_bytes"`
	MinStorageGB int64     `json:"min_storage_gb"`
	CreatedAt    time.Time `json:"created_at"`
}

// SaveTemplateRequest is the body of POST /api/devices/{id}/save-as-template.
type SaveTemplateRequest struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Generalize  bool   `json:"generalize"`
	BackupID    string `json:"backup_id,omitempty"`
}

// RestoreNewRequest is the body of POST /api/backups/{id}/restore.
type RestoreNewRequest struct {
	Name          string     `json:"name,omitempty"`
	NodeID        string     `json:"node_id,omitempty"`
	Resources     *Resources `json:"resources,omitempty"`
	TTLHours      int        `json:"ttl_hours"`
	Power         string     `json:"power,omitempty"`
	NetworkPolicy string     `json:"network_policy,omitempty"`
}

// Move is a device move (admin).
type Move struct {
	ID      string `json:"id"`
	Device  Ref    `json:"device"`
	Source  Ref    `json:"source"`
	Target  Ref    `json:"target"`
	State   string `json:"state"`
	Drain   bool   `json:"drain"`
	Message string `json:"message"`
	Error   string `json:"error"`
}

// Done reports whether the move ended (done, failed or cancelled).
func (m *Move) Done() bool { return m.State == "done" || m.State == "failed" || m.State == "cancelled" }

// Node is a node as listed by GET /api/nodes (admin).
type Node struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Address  string `json:"address"`
	Status   string `json:"status"`
	Draining bool   `json:"draining"`
}

// DrainStatus is the answer of the drain endpoints.
type DrainStatus struct {
	Node      Node   `json:"node"`
	Moves     []Move `json:"moves"`
	Unmovable []struct {
		Device Ref    `json:"device"`
		Owner  Ref    `json:"owner"`
		Driver string `json:"driver"`
		Reason string `json:"reason"`
	} `json:"unmovable"`
}

// Extend postpones a device's expiry by hours (manager access suffices).
func (c *Client) Extend(ctx context.Context, id string, hours int) (*Device, error) {
	return c.deviceCall(ctx, http.MethodPost, "/api/devices/"+esc(id)+"/extend", map[string]int{"hours": hours})
}

// Resize changes a device's resources (owner or admin).
func (c *Client) Resize(ctx context.Context, id string, body map[string]any) (*Device, error) {
	return c.deviceCall(ctx, http.MethodPost, "/api/devices/"+esc(id)+"/resize", body)
}

// Shares lists who a device is shared with (owner or admin).
func (c *Client) Shares(ctx context.Context, id string) ([]Share, []byte, error) {
	var v []Share
	raw, err := c.do(ctx, http.MethodGet, "/api/devices/"+esc(id)+"/shares", nil, &v)
	return v, raw, err
}

// Share shares a device with a user or changes their role.
func (c *Client) Share(ctx context.Context, id, username, role string) ([]Share, []byte, error) {
	var v []Share
	raw, err := c.do(ctx, http.MethodPost, "/api/devices/"+esc(id)+"/shares", map[string]string{"username": username, "role": role}, &v)
	return v, raw, err
}

// Unshare removes a share (owners and admins any, recipients their own).
func (c *Client) Unshare(ctx context.Context, id, userID string) error {
	_, err := c.do(ctx, http.MethodDelete, "/api/devices/"+esc(id)+"/shares/"+esc(userID), nil, nil)
	return err
}

// ExportBackup stores a ready backup off the node (or retries a failed export).
func (c *Client) ExportBackup(ctx context.Context, id, backup string) (*Device, error) {
	return c.deviceCall(ctx, http.MethodPost, "/api/devices/"+esc(id)+"/backups/"+esc(backup)+"/export", nil)
}

// OffNodeBackups lists off-node backups (own; admins all with all=true).
func (c *Client) OffNodeBackups(ctx context.Context, all bool) ([]OffNodeBackup, []byte, error) {
	p := "/api/backups"
	if all {
		p += "?all=true"
	}
	var v []OffNodeBackup
	raw, err := c.do(ctx, http.MethodGet, p, nil, &v)
	return v, raw, err
}

// RestoreBackupNew creates a new device from an off-node backup.
func (c *Client) RestoreBackupNew(ctx context.Context, id string, req *RestoreNewRequest) (*Device, error) {
	return c.deviceCall(ctx, http.MethodPost, "/api/backups/"+esc(id)+"/restore", req)
}

// Download describes a started backup download.
type Download struct {
	Filename string // from Content-Disposition (base name only)
	Offset   int64  // where the body starts (resumed downloads)
	Size     int64  // total size (-1 = unknown)
	SHA256   string // of the whole payload ("" = unknown)
}

// DownloadBackup streams an off-node backup from offset into w. The
// download has no overall timeout (backups are large); ctx cancels it.
func (c *Client) DownloadBackup(ctx context.Context, id string, offset int64, w io.Writer) (*Download, error) {
	p := "/api/backups/" + esc(id) + "/download"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+p, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "tb/"+version.Version)
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	hc := *c.HTTP
	hc.Timeout = 0
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusRequestedRangeNotSatisfiable && offset > 0 {
		// The local file may already be complete: the server answers
		// "bytes */<size>" when offset is at or past the end.
		if total, ok := strings.CutPrefix(resp.Header.Get("Content-Range"), "bytes */"); ok {
			if n, err := strconv.ParseInt(total, 10, 64); err == nil && n == offset {
				dl := &Download{Offset: offset, Size: n, SHA256: resp.Header.Get("X-Content-SHA256")}
				if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
					dl.Filename = safeFilename(params["filename"])
				}
				return dl, nil
			}
		}
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		return nil, apiError(http.MethodGet, p, resp.StatusCode, raw)
	}
	if offset > 0 && resp.StatusCode == http.StatusOK {
		return nil, fmt.Errorf("the server can't resume this download; download it again without --continue")
	}
	dl := &Download{Size: -1, SHA256: resp.Header.Get("X-Content-SHA256")}
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		dl.Filename = safeFilename(params["filename"])
	}
	if resp.StatusCode == http.StatusPartialContent {
		// Content-Range: bytes <start>-<end>/<total>
		cr := strings.TrimPrefix(resp.Header.Get("Content-Range"), "bytes ")
		rng, total, _ := strings.Cut(cr, "/")
		start, _, _ := strings.Cut(rng, "-")
		if dl.Offset, err = strconv.ParseInt(start, 10, 64); err != nil || dl.Offset != offset {
			return nil, fmt.Errorf("the server answered with an unexpected range %q", cr)
		}
		if n, err := strconv.ParseInt(total, 10, 64); err == nil {
			dl.Size = n
		}
	} else if resp.ContentLength >= 0 {
		dl.Size = resp.ContentLength
	}
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		return dl, err
	}
	if dl.Size >= 0 && dl.Offset+n != dl.Size {
		return dl, fmt.Errorf("download ended after %d of %d bytes; run it again with --continue", dl.Offset+n, dl.Size)
	}
	return dl, nil
}

// safeFilename keeps only the base name of a server-provided file name.
func safeFilename(name string) string {
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	if name == "." || name == "/" || name == ".." || strings.HasPrefix(name, ".") {
		return ""
	}
	return name
}

// SaveAsTemplate captures a device as a personal template.
func (c *Client) SaveAsTemplate(ctx context.Context, id string, req *SaveTemplateRequest) (*UserTemplate, []byte, error) {
	var v UserTemplate
	raw, err := c.do(ctx, http.MethodPost, "/api/devices/"+esc(id)+"/save-as-template", req, &v)
	return &v, raw, err
}

// UserTemplates lists personal templates (own and shared; admins all with all=true).
func (c *Client) UserTemplates(ctx context.Context, all bool) ([]UserTemplate, []byte, error) {
	p := "/api/user-templates"
	if all {
		p += "?all=true"
	}
	var v []UserTemplate
	raw, err := c.do(ctx, http.MethodGet, p, nil, &v)
	return v, raw, err
}

// UserTemplate returns one personal template.
func (c *Client) UserTemplate(ctx context.Context, id string) (*UserTemplate, []byte, error) {
	var v UserTemplate
	raw, err := c.do(ctx, http.MethodGet, "/api/user-templates/"+esc(id), nil, &v)
	return &v, raw, err
}

// DeleteUserTemplate deletes a personal template and its image.
func (c *Client) DeleteUserTemplate(ctx context.Context, id string) error {
	_, err := c.do(ctx, http.MethodDelete, "/api/user-templates/"+esc(id), nil, nil)
	return err
}

// MoveDevice moves a device to another node (admin; nodeID "" = scheduler's choice).
func (c *Client) MoveDevice(ctx context.Context, id, nodeID string) (*Move, []byte, error) {
	var body any
	if nodeID != "" {
		body = map[string]string{"node_id": nodeID}
	}
	var v Move
	raw, err := c.do(ctx, http.MethodPost, "/api/devices/"+esc(id)+"/move", body, &v)
	return &v, raw, err
}

// Moves lists running and recent moves (admin).
func (c *Client) Moves(ctx context.Context) ([]Move, error) {
	var v []Move
	_, err := c.do(ctx, http.MethodGet, "/api/moves", nil, &v)
	return v, err
}

// Nodes lists the nodes (admin).
func (c *Client) Nodes(ctx context.Context) ([]Node, error) {
	var v []Node
	_, err := c.do(ctx, http.MethodGet, "/api/nodes", nil, &v)
	return v, err
}

// Drain marks a node draining and moves its devices away (admin).
func (c *Client) Drain(ctx context.Context, nodeID string) (*DrainStatus, []byte, error) {
	var v DrainStatus
	raw, err := c.do(ctx, http.MethodPost, "/api/nodes/"+esc(nodeID)+"/drain", nil, &v)
	return &v, raw, err
}

// Undrain lets a node take new devices again (admin).
func (c *Client) Undrain(ctx context.Context, nodeID string) (*DrainStatus, []byte, error) {
	var v DrainStatus
	raw, err := c.do(ctx, http.MethodPost, "/api/nodes/"+esc(nodeID)+"/undrain", nil, &v)
	return &v, raw, err
}

// ---- folders

// Folder is a folder of devices (in a device it only has ID and Name for
// the owner, the name alone for share recipients).
type Folder struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Color    string `json:"color"`
	Owner    Ref    `json:"owner"`
	Priority string `json:"priority"`
	Order    int    `json:"sort_order"`
	Devices  int    `json:"devices"`
}

// Folders lists the caller's folders (admins: all=true for everybody's).
func (c *Client) Folders(ctx context.Context, all bool) ([]Folder, []byte, error) {
	path := "/api/folders"
	if all {
		path += "?all=true"
	}
	var v []Folder
	raw, err := c.do(ctx, http.MethodGet, path, nil, &v)
	return v, raw, err
}

// CreateFolder creates a folder.
func (c *Client) CreateFolder(ctx context.Context, body map[string]any) (*Folder, []byte, error) {
	var v Folder
	raw, err := c.do(ctx, http.MethodPost, "/api/folders", body, &v)
	return &v, raw, err
}

// UpdateFolder changes a folder.
func (c *Client) UpdateFolder(ctx context.Context, id string, body map[string]any) (*Folder, []byte, error) {
	var v Folder
	raw, err := c.do(ctx, http.MethodPatch, "/api/folders/"+esc(id), body, &v)
	return &v, raw, err
}

// DeleteFolder deletes a folder (its devices become unfiled).
func (c *Client) DeleteFolder(ctx context.Context, id string) error {
	_, err := c.do(ctx, http.MethodDelete, "/api/folders/"+esc(id), nil, nil)
	return err
}
