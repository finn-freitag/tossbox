package core

import (
	"maps"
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
		if v := ap[k]; v != "" {
			out[k] = v
		}
	}
	return out
}
