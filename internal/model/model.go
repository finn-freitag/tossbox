// Package model contains domain types shared by the store, scheduler, core
// service and API (JSON shapes follow docs/API.md).
package model

import (
	"errors"
	"fmt"
	"net/http"
)

// Resources of a device.
type Resources struct {
	VCPUs         int   `json:"vcpus"`
	CPUCapPercent int   `json:"cpu_cap_percent"`
	RAMMB         int64 `json:"ram_mb"`
	StorageGB     int64 `json:"storage_gb"`
}

// Quota limits per user; 0 / empty = unlimited / all allowed.
type Quota struct {
	MaxMachines         int      `json:"max_machines"`
	MaxVCPUs            int      `json:"max_vcpus"`
	MaxRAMMB            int64    `json:"max_ram_mb"`
	MaxStorageGB        int64    `json:"max_storage_gb"`
	MaxPhones           int      `json:"max_phones"`
	MaxGPUs             int      `json:"max_gpus"`
	AllowedDrivers      []string `json:"allowed_drivers"`
	AllowedTemplates    []string `json:"allowed_templates"`
	AllowedLicensePools []string `json:"allowed_license_pools"`
	AllowedExposures    []string `json:"allowed_exposures"`
	MaxTTLHours         int      `json:"max_ttl_hours"`
	// MaxArtifactStorageGB limits off-node backups and personal templates.
	MaxArtifactStorageGB int64 `json:"max_artifact_storage_gb"`
}

// Normalize replaces nil slices with empty ones (stable JSON).
func (q Quota) Normalize() Quota {
	for _, s := range []*[]string{&q.AllowedDrivers, &q.AllowedTemplates, &q.AllowedLicensePools, &q.AllowedExposures} {
		if *s == nil {
			*s = []string{}
		}
	}
	return q
}

// Allows reports whether v is allowed by an allowlist (empty = all).
func Allows(list []string, v string) bool {
	if len(list) == 0 {
		return true
	}
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Usage of a user (counted over non-deleting devices).
type Usage struct {
	Machines  int   `json:"machines"`
	VCPUs     int   `json:"vcpus"`
	RAMMB     int64 `json:"ram_mb"`
	StorageGB int64 `json:"storage_gb"`
	Phones    int   `json:"phones"`
	GPUs      int   `json:"gpus"`
}

// Settings are the admin-editable runtime settings.
type Settings struct {
	OvercommitRAM      bool     `json:"overcommit_ram"`
	RAMOvercommitRatio float64  `json:"ram_overcommit_ratio"`
	OvercommitCPU      bool     `json:"overcommit_cpu"`
	CPUOvercommitRatio float64  `json:"cpu_overcommit_ratio"`
	StorageAccounting  string   `json:"storage_accounting"` // provisioned | actual
	DefaultServices    []string `json:"default_services"`
	PasswordLength     int      `json:"password_length"`
	DefaultTTLHours    int      `json:"default_ttl_hours"`
	APIRequiresTTL     bool     `json:"api_requires_ttl"`
	PublicVNCAllowed   bool     `json:"public_vnc_allowed"`
	// PublicADBAllowed: adb has no authentication and gives a root shell on
	// redroid (a privileged container), so it is off by default.
	PublicADBAllowed bool `json:"public_adb_allowed"`
	// BackupExport: whether backups are also stored off the node (in the
	// dashboard's artifact storage): "optional" (users choose, off by
	// default), "default" (on unless the user turns it off) or "forced".
	BackupExport string `json:"backup_export"`
	// OrphanBackupRetentionDays: off-node backups of deleted devices are
	// deleted this many days after the device (0 = kept until deleted).
	OrphanBackupRetentionDays int `json:"orphan_backup_retention_days"`
	// NotifyBlockPrivateTargets refuses webhook / ntfy deliveries to
	// loopback and private addresses (SSRF protection for shared instances).
	NotifyBlockPrivateTargets bool `json:"notify_block_private_targets"`
	// NewUserQuota is the quota of users created on their first single
	// sign-on login.
	NewUserQuota Quota `json:"new_user_quota"`
	// CrossUserPreemption: starting a device may also stop running devices
	// of other users with a strictly lower effective priority (off: only
	// the caller's own devices; admins can always preempt below critical).
	CrossUserPreemption bool `json:"cross_user_preemption"`
	// MemoryShedding: stop the lowest-priority non-critical device of a
	// node whose host RAM stays above MemoryShedThresholdPercent.
	MemoryShedding             bool `json:"memory_shedding"`
	MemoryShedThresholdPercent int  `json:"memory_shed_threshold_percent"`
}

// Backup export policies.
const (
	BackupExportOptional = "optional"
	BackupExportDefault  = "default"
	BackupExportForced   = "forced"
)

// DefaultSettings are used until an admin changes them.
func DefaultSettings() Settings {
	return Settings{
		OvercommitRAM:              false,
		RAMOvercommitRatio:         1.0,
		OvercommitCPU:              true,
		CPUOvercommitRatio:         4.0,
		StorageAccounting:          "provisioned",
		DefaultServices:            []string{"ssh", "rdp"},
		PasswordLength:             24,
		DefaultTTLHours:            0,
		APIRequiresTTL:             true,
		PublicVNCAllowed:           true,
		PublicADBAllowed:           false,
		BackupExport:               BackupExportOptional,
		NotifyBlockPrivateTargets:  true,
		NewUserQuota:               Quota{}.Normalize(),
		MemoryShedThresholdPercent: 95,
	}
}

// Validate checks settings constraints.
func (s Settings) Validate() error {
	if s.PasswordLength < 20 {
		return Errf(CodeValidation, "password_length must be at least 20")
	}
	if s.StorageAccounting != "provisioned" && s.StorageAccounting != "actual" {
		return Errf(CodeValidation, "storage_accounting must be provisioned or actual")
	}
	if s.RAMOvercommitRatio < 1 || s.CPUOvercommitRatio < 1 {
		return Errf(CodeValidation, "overcommit ratios must be >= 1")
	}
	if s.DefaultTTLHours < 0 {
		return Errf(CodeValidation, "default_ttl_hours must be >= 0")
	}
	switch s.BackupExport {
	case BackupExportOptional, BackupExportDefault, BackupExportForced:
	default:
		return Errf(CodeValidation, "backup_export must be optional, default or forced")
	}
	if s.OrphanBackupRetentionDays < 0 || s.OrphanBackupRetentionDays > 3650 {
		return Errf(CodeValidation, "orphan_backup_retention_days must be between 0 and 3650")
	}
	if s.MemoryShedThresholdPercent < 50 || s.MemoryShedThresholdPercent > 100 {
		return Errf(CodeValidation, "memory_shed_threshold_percent must be between 50 and 100")
	}
	for _, svc := range s.DefaultServices {
		if !IsService(svc) {
			return Errf(CodeValidation, "unknown service %q", svc)
		}
	}
	return nil
}

// Services known to Tossbox, in display order.
var Services = []string{"ssh", "rdp", "vnc", "adb", "http", "https"}

// Network policies of a device (outbound access).
const (
	NetworkInternet = "internet" // internet only; the node firewall blocks private networks
	NetworkOffline  = "offline"  // no outbound traffic; still reachable through its services
)

// NetworkPolicies in display order.
var NetworkPolicies = []string{NetworkInternet, NetworkOffline}

// CredentialService reports whether a service of a device of this template
// family gets the default user and password. Browser devices protect all
// their services (VNC and the web UI) with the device password.
func CredentialService(family, svc string) bool {
	return CredentialServices[svc] || family == "browser"
}

// CredentialServices use the device's default user and password.
var CredentialServices = map[string]bool{"ssh": true, "rdp": true, "vnc": true}

// IsService reports whether s is a known service.
func IsService(s string) bool { return Allows(Services, s) && s != "" }

// Exposure modes.
const (
	ExposurePublic    = "public"
	ExposureTailscale = "tailscale"
	ExposureNone      = "none"
)

// Exposures lists all exposure modes.
var Exposures = []string{ExposurePublic, ExposureTailscale, ExposureNone}

// Power states (desired).
const (
	PowerRunning = "running"
	PowerStopped = "stopped"
)

// Roles.
const (
	RoleAdmin = "admin"
	RoleUser  = "user"
)

// Error codes (API.md).
const (
	CodeUnauthorized  = "unauthorized"
	CodeForbidden     = "forbidden"
	CodeNotFound      = "not_found"
	CodeValidation    = "validation"
	CodeQuotaExceeded = "quota_exceeded"
	CodeNoCapacity    = "no_capacity"
	CodeConflict      = "conflict"
	CodeInternal      = "internal"
)

var codeStatus = map[string]int{
	CodeUnauthorized:  http.StatusUnauthorized,
	CodeForbidden:     http.StatusForbidden,
	CodeNotFound:      http.StatusNotFound,
	CodeValidation:    http.StatusBadRequest,
	CodeQuotaExceeded: http.StatusUnprocessableEntity,
	CodeNoCapacity:    http.StatusServiceUnavailable,
	CodeConflict:      http.StatusConflict,
	CodeInternal:      http.StatusInternalServerError,
}

// Error is an error with an API error code.
type Error struct {
	Code string
	Msg  string
	// HTTPStatus overrides the status of the code (0 = default).
	HTTPStatus int
	// Details are extra fields of the JSON error body (e.g. the
	// preemption candidates of a 409 no_capacity).
	Details map[string]any
}

func (e *Error) Error() string { return e.Msg }

// Status returns the HTTP status for the error code.
func (e *Error) Status() int {
	if e.HTTPStatus != 0 {
		return e.HTTPStatus
	}
	if s, ok := codeStatus[e.Code]; ok {
		return s
	}
	return http.StatusInternalServerError
}

// Errf creates an *Error.
func Errf(code, format string, args ...any) *Error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// AsError extracts an *Error (or wraps err as internal).
func AsError(err error) *Error {
	var e *Error
	if errors.As(err, &e) {
		return e
	}
	return &Error{Code: CodeInternal, Msg: err.Error()}
}
