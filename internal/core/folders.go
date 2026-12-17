package core

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/store"
	"github.com/google/uuid"
)

// Limits of folders and tags.
const (
	MaxFoldersPerUser = 200
	MaxFolderName     = 64
	MaxTagsPerDevice  = 20
	MaxTagLength      = 32
)

var (
	tagRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9 ._-]*$`)
	colorRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
)

// FolderRef is the folder of a device as shown in its view. Share
// recipients only get the name (a label): they don't manage the folders of
// the owner.
type FolderRef struct {
	ID    string `json:"id,omitempty"`
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

// FolderView is the API representation of a folder.
type FolderView struct {
	ID    string   `json:"id"`
	Owner OwnerRef `json:"owner"`
	Name  string   `json:"name"`
	// Color is "#rrggbb" or empty.
	Color string `json:"color"`
	// Priority is the default priority of the folder's devices (null = none).
	Priority  *model.Priority `json:"priority"`
	SortOrder int             `json:"sort_order"`
	Devices   int             `json:"devices"`
}

func folderView(f *store.Folder) *FolderView {
	return &FolderView{ID: f.ID, Owner: OwnerRef{ID: f.OwnerID, Username: f.OwnerName}, Name: f.Name, Color: f.Color,
		Priority: f.Priority, SortOrder: f.SortOrder, Devices: f.Devices}
}

// FolderRequest is the body of POST /api/folders and PATCH /api/folders/{id}.
type FolderRequest struct {
	Name  *string `json:"name"`
	Color *string `json:"color"`
	// Priority: low, normal, high, critical (admins only) or "" for none.
	Priority  *string `json:"priority"`
	SortOrder *int    `json:"sort_order"`
	// Owner creates the folder for another user (admins only).
	Owner string `json:"owner"`
}

// NormalizeTags trims, lower-cases, validates and de-duplicates tags.
func NormalizeTags(in []string) ([]string, error) {
	out := []string{}
	for _, t := range in {
		t = strings.ToLower(strings.TrimSpace(t))
		if t == "" {
			continue
		}
		if utf8.RuneCountInString(t) > MaxTagLength || !tagRe.MatchString(t) {
			return nil, model.Errf(model.CodeValidation, "invalid tag %q (1-%d characters of a-z, 0-9, space, '-', '_' and '.', starting with a letter or digit)", t, MaxTagLength)
		}
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	if len(out) > MaxTagsPerDevice {
		return nil, model.Errf(model.CodeValidation, "a device can have at most %d tags", MaxTagsPerDevice)
	}
	return out, nil
}

// parseSettablePriority parses a priority an actor wants to assign. critical
// is for admins only.
func parseSettablePriority(p Principal, v string) (*model.Priority, error) {
	if strings.TrimSpace(v) == "" || v == "inherit" {
		return nil, nil
	}
	pr, ok := model.ParsePriority(v)
	if !ok {
		return nil, model.Errf(model.CodeValidation, "priority must be low, normal, high or critical, got %q", v)
	}
	if pr >= model.PriorityCritical && !p.IsAdmin() {
		return nil, model.Errf(model.CodeForbidden, "only administrators can assign the priority critical")
	}
	return &pr, nil
}

func validFolderName(n string) (string, error) {
	n = strings.TrimSpace(n)
	if n == "" || utf8.RuneCountInString(n) > MaxFolderName {
		return "", model.Errf(model.CodeValidation, "name is required (max %d characters)", MaxFolderName)
	}
	for _, r := range n {
		if r < 0x20 || r == 0x7f {
			return "", model.Errf(model.CodeValidation, "name must not contain control characters")
		}
	}
	return n, nil
}

// folderFor loads a folder the principal may manage (owner or admin).
func (s *Service) folderFor(ctx context.Context, p Principal, id string) (*store.Folder, error) {
	if _, err := uuid.Parse(id); err != nil {
		return nil, model.Errf(model.CodeNotFound, "folder not found")
	}
	f, err := s.store.GetFolder(ctx, id)
	if errors.Is(err, store.ErrNotFound) || (err == nil && f.OwnerID != p.User.ID && !p.IsAdmin()) {
		return nil, model.Errf(model.CodeNotFound, "folder not found")
	}
	return f, err
}

// ListFolders returns the caller's folders; admins may pass an owner (user
// ID) or all=true for the folders of every user.
func (s *Service) ListFolders(ctx context.Context, p Principal, owner string, all bool) ([]*FolderView, error) {
	filter := p.User.ID
	if p.IsAdmin() {
		switch {
		case owner != "":
			filter = owner
		case all:
			filter = ""
		}
	}
	list, err := s.store.ListFolders(ctx, filter)
	if err != nil {
		return nil, err
	}
	out := make([]*FolderView, 0, len(list))
	for _, f := range list {
		out = append(out, folderView(f))
	}
	return out, nil
}

// GetFolder returns one folder (owner or admin).
func (s *Service) GetFolder(ctx context.Context, p Principal, id string) (*FolderView, error) {
	f, err := s.folderFor(ctx, p, id)
	if err != nil {
		return nil, err
	}
	return folderView(f), nil
}

// CreateFolder creates a folder.
func (s *Service) CreateFolder(ctx context.Context, p Principal, req FolderRequest) (*FolderView, error) {
	if req.Name == nil {
		return nil, model.Errf(model.CodeValidation, "name is required")
	}
	name, err := validFolderName(*req.Name)
	if err != nil {
		return nil, err
	}
	f := &store.Folder{ID: uuid.NewString(), OwnerID: p.User.ID, Name: name}
	if req.Owner != "" && req.Owner != p.User.ID {
		if !p.IsAdmin() {
			return nil, model.Errf(model.CodeForbidden, "only administrators can create folders for other users")
		}
		if _, err := uuid.Parse(req.Owner); err != nil {
			return nil, model.Errf(model.CodeNotFound, "user not found")
		}
		if _, err := s.store.GetUser(ctx, req.Owner); err != nil {
			return nil, model.Errf(model.CodeNotFound, "user not found")
		}
		f.OwnerID = req.Owner
	}
	if err := s.applyFolderFields(p, f, req); err != nil {
		return nil, err
	}
	if list, err := s.store.ListFolders(ctx, f.OwnerID); err == nil && len(list) >= MaxFoldersPerUser {
		return nil, model.Errf(model.CodeQuotaExceeded, "at most %d folders per user", MaxFoldersPerUser)
	}
	if err := s.store.InsertFolder(ctx, f); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, model.Errf(model.CodeConflict, "a folder named %q already exists", name)
		}
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "folder.create", f.ID, map[string]any{"name": f.Name})
	return s.folderViewByID(ctx, f.ID)
}

func (s *Service) folderViewByID(ctx context.Context, id string) (*FolderView, error) {
	f, err := s.store.GetFolder(ctx, id)
	if err != nil {
		return nil, err
	}
	return folderView(f), nil
}

// applyFolderFields validates and applies the optional fields of a request.
func (s *Service) applyFolderFields(p Principal, f *store.Folder, req FolderRequest) error {
	if req.Name != nil {
		n, err := validFolderName(*req.Name)
		if err != nil {
			return err
		}
		f.Name = n
	}
	if req.Color != nil {
		if c := strings.TrimSpace(*req.Color); c != "" && !colorRe.MatchString(c) {
			return model.Errf(model.CodeValidation, "color must be #rrggbb or empty")
		}
		f.Color = strings.ToLower(strings.TrimSpace(*req.Color))
	}
	if req.Priority != nil {
		// Only admins may touch a critical default (either way).
		if f.Priority != nil && *f.Priority >= model.PriorityCritical && !p.IsAdmin() {
			return model.Errf(model.CodeForbidden, "only administrators can change the critical priority of a folder")
		}
		pr, err := parseSettablePriority(p, *req.Priority)
		if err != nil {
			return err
		}
		f.Priority = pr
	}
	if req.SortOrder != nil {
		if *req.SortOrder < -100000 || *req.SortOrder > 100000 {
			return model.Errf(model.CodeValidation, "sort_order must be between -100000 and 100000")
		}
		f.SortOrder = *req.SortOrder
	}
	return nil
}

// UpdateFolder changes a folder (owner or admin).
func (s *Service) UpdateFolder(ctx context.Context, p Principal, id string, req FolderRequest) (*FolderView, error) {
	f, err := s.folderFor(ctx, p, id)
	if err != nil {
		return nil, err
	}
	if err := s.applyFolderFields(p, f, req); err != nil {
		return nil, err
	}
	if err := s.store.UpdateFolder(ctx, f); err != nil {
		if errors.Is(err, store.ErrConflict) {
			return nil, model.Errf(model.CodeConflict, "a folder named %q already exists", f.Name)
		}
		if errors.Is(err, store.ErrNotFound) {
			return nil, model.Errf(model.CodeNotFound, "folder not found")
		}
		return nil, err
	}
	s.store.Audit(ctx, p.User.ID, "folder.update", f.ID, map[string]any{"name": f.Name})
	if req.Priority != nil || req.Name != nil || req.Color != nil {
		s.republishFolderDevices(ctx, f.ID)
	}
	return s.folderViewByID(ctx, f.ID)
}

// DeleteFolder deletes a folder; its devices become unfiled (and lose the
// folder's default priority).
func (s *Service) DeleteFolder(ctx context.Context, p Principal, id string) error {
	f, err := s.folderFor(ctx, p, id)
	if err != nil {
		return err
	}
	devs := s.folderDevices(ctx, f.ID, f.OwnerID)
	if err := s.store.DeleteFolder(ctx, f.ID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return model.Errf(model.CodeNotFound, "folder not found")
		}
		return err
	}
	s.store.Audit(ctx, p.User.ID, "folder.delete", f.ID, map[string]any{"name": f.Name, "devices": len(devs)})
	for _, d := range devs {
		if d2, err := s.store.GetDevice(ctx, d.ID); err == nil {
			s.publishDevice(ctx, d2)
		}
	}
	return nil
}

func (s *Service) folderDevices(ctx context.Context, folderID, ownerID string) []*store.Device {
	devs, err := s.store.ListDevices(ctx, ownerID)
	if err != nil {
		return nil
	}
	var out []*store.Device
	for _, d := range devs {
		if d.FolderID == folderID {
			out = append(out, d)
		}
	}
	return out
}

func (s *Service) republishFolderDevices(ctx context.Context, folderID string) {
	f, err := s.store.GetFolder(ctx, folderID)
	if err != nil {
		return
	}
	for _, d := range s.folderDevices(ctx, folderID, f.OwnerID) {
		s.publishDevice(ctx, d)
	}
}

// folderForDevice returns the folder a device of ownerID may be put in
// ("" = none). Non-admins can't file devices under a critical folder
// (that would give them the critical priority through the back door).
func (s *Service) folderForDevice(ctx context.Context, p Principal, ownerID, folderID string) (*store.Folder, error) {
	if folderID == "" {
		return nil, nil
	}
	if _, err := uuid.Parse(folderID); err != nil {
		return nil, model.Errf(model.CodeValidation, "unknown folder %q", folderID)
	}
	f, err := s.store.GetFolder(ctx, folderID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && f.OwnerID != ownerID) {
		return nil, model.Errf(model.CodeValidation, "unknown folder %q (folders belong to the device owner)", folderID)
	}
	if err != nil {
		return nil, err
	}
	if f.Priority != nil && *f.Priority >= model.PriorityCritical && !p.IsAdmin() {
		return nil, model.Errf(model.CodeForbidden, "only administrators can put devices into a folder with the critical priority")
	}
	return f, nil
}
