package core

import (
	"fmt"
	"maps"
	"regexp"
	"strconv"
	"strings"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
)

// artifactTemplateParams merges the boot metadata a node reported for an
// artifact (ArtifactInfo.params) into template params, so that a device
// created from a personal template or restored from an off-node backup
// boots like its source: the libvirt agent reports firmware=bios|uefi|
// uefi-secureboot, tpm=2.0, machine, disk_bus, net_model and video, while
// templates use firmware: efi, secure_boot and tpm ("true"/"false"); Hyper-V reports
// generation, secure_boot and tpm, which become hyperv.secure_boot and tpm.
// Without reported metadata (other drivers, older agents) params are kept.
// infoToken matches the short identifiers nodes report in ArtifactInfo
// (machine types, bus names, formats, architectures, backends).
var infoToken = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]{0,31}$`)

// maxMinStorageGB bounds the minimum disk size a node may report.
const maxMinStorageGB = 1 << 16

// validateArtifactInfo checks the node-reported metadata of an upload. It
// ends up in specs sent to other nodes, so a compromised node must not be
// able to inject arbitrary values (the drivers escape them too, this does
// not depend on that).
func validateArtifactInfo(info *agentv1.ArtifactInfo) error {
	for name, v := range map[string]string{"format": info.GetFormat(), "arch": info.GetArch(), "backend": info.GetBackend(), "compression": info.GetCompression()} {
		if v != "" && !infoToken.MatchString(v) {
			return fmt.Errorf("invalid %s %q", name, v)
		}
	}
	if m := info.GetMinStorageGb(); m < 0 || m > maxMinStorageGB {
		return fmt.Errorf("min_storage_gb %d out of range", m)
	}
	if len(info.GetParams()) > 32 {
		return fmt.Errorf("too many params")
	}
	for k, v := range info.GetParams() {
		if len(k) > 64 || len(v) > 64 || strings.ContainsFunc(k+v, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return fmt.Errorf("invalid param %q", k)
		}
	}
	for _, k := range []string{"machine", "disk_bus", "net_model", "video"} {
		if v := info.GetParams()[k]; v != "" && !infoToken.MatchString(v) {
			return fmt.Errorf("invalid param %s %q", k, v)
		}
	}
	return nil
}

func artifactTemplateParams(params map[string]string, info *agentv1.ArtifactInfo) map[string]string {
	ap := info.GetParams()
	if len(ap) == 0 {
		return params
	}
	out := maps.Clone(params)
	if out == nil {
		out = map[string]string{}
	}
	if fw, ok := ap["firmware"]; ok {
		switch fw {
		case "bios":
			delete(out, "firmware")
			out["secure_boot"] = "false"
		case "uefi":
			out["firmware"] = "efi"
			out["secure_boot"] = "false"
		case "uefi-secureboot":
			out["firmware"] = "efi"
			out["secure_boot"] = "true"
		}
		// The metadata is complete: no tpm key means the source had none.
		if ap["tpm"] != "" {
			out["tpm"] = "true"
		} else {
			out["tpm"] = "false"
		}
	} else if ap["generation"] != "" {
		// Hyper-V reports the Secure Boot template name (or "off") and
		// the vTPM; its agent takes hyperv.secure_boot as on/off. The
		// generic firmware params are for libvirt-style guests.
		if sb := ap["secure_boot"]; sb != "" {
			if strings.EqualFold(sb, "off") {
				out["hyperv.secure_boot"] = "off"
			} else {
				out["hyperv.secure_boot"] = "on"
			}
		}
		out["tpm"] = strconv.FormatBool(ap["tpm"] != "")
	} else if ap["tpm"] != "" {
		out["tpm"] = "true"
	}
	for _, k := range []string{"machine", "disk_bus", "net_model", "video"} {
		if v := ap[k]; v != "" && infoToken.MatchString(v) {
			out[k] = v
		}
	}
	return out
}
