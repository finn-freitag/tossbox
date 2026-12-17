package tbcli

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// fakeMore holds the state of the fake's sharing, resize, off-node backup,
// template, move and drain endpoints.
type fakeMore struct {
	shares    []map[string]any
	offNode   []map[string]any
	payload   []byte
	userTpls  []map[string]any
	tplPolls  int // GETs of a capturing template until it is ready
	moves     []map[string]any
	movePolls int
	draining  map[string]bool
	org       fakeOrg
}

var fakeNodes = []any{
	map[string]any{"id": "n1", "name": "homelab", "status": "online"},
	map[string]any{"id": "n2", "name": "pi", "status": "online"},
}

// setRole makes all devices shared with the caller in the given role.
func (f *fakeAPI) setRole(role string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.devices {
		d["access"], d["shared"] = role, true
	}
}

func (f *fakeAPI) addOffNode(id, name, device string, exists bool, created time.Time) map[string]any {
	b := map[string]any{"id": id, "name": name, "owner": map[string]any{"id": "u1", "username": "finn"}, "state": "ready",
		"size_bytes": 5 << 20, "driver": "libvirt", "arch": "x86_64",
		"device":     map[string]any{"id": "dev-" + device, "name": device, "hostname": device, "exists": exists},
		"created_at": created.UTC().Format(time.RFC3339)}
	f.more.offNode = append(f.more.offNode, b)
	return b
}

// moreRoute serves the non-device endpoints; it reports whether it did.
func (f *fakeAPI) moreRoute(w http.ResponseWriter, r *http.Request, rec recorded) bool {
	path, m := r.URL.Path, &f.more
	if f.orgRoute(w, r, rec) {
		return true
	}
	switch {
	case path == "/api/nodes" && r.Method == http.MethodGet:
		f.write(w, 200, fakeNodes)
	case strings.HasPrefix(path, "/api/nodes/") && strings.HasSuffix(path, "/drain") || strings.HasSuffix(path, "/undrain") && strings.HasPrefix(path, "/api/nodes/"):
		parts := strings.Split(strings.TrimPrefix(path, "/api/nodes/"), "/")
		if m.draining == nil {
			m.draining = map[string]bool{}
		}
		m.draining[parts[0]] = parts[1] == "drain"
		st := map[string]any{"node": map[string]any{"id": parts[0], "name": "homelab", "draining": m.draining[parts[0]]}, "moves": []any{}, "unmovable": []any{}}
		if parts[1] == "drain" {
			st["moves"] = []any{map[string]any{"id": "m0"}}
			st["unmovable"] = []any{map[string]any{"device": map[string]any{"name": "gpu-box"}, "owner": map[string]any{"username": "finn"}, "driver": "libvirt", "reason": "has a GPU"}}
		}
		f.write(w, 200, st)
	case path == "/api/moves":
		out := []any{}
		for _, mv := range m.moves {
			m.movePolls++
			if m.movePolls >= 2 && mv["state"] != "done" {
				mv["state"] = "done"
			}
			out = append(out, mv)
		}
		f.write(w, 200, out)
	case path == "/api/backups" && r.Method == http.MethodGet:
		out := []any{}
		for _, b := range m.offNode {
			out = append(out, b)
		}
		f.write(w, 200, out)
	case strings.HasPrefix(path, "/api/backups/"):
		parts := strings.Split(strings.TrimPrefix(path, "/api/backups/"), "/")
		var b map[string]any
		for _, x := range m.offNode {
			if x["id"] == parts[0] {
				b = x
			}
		}
		if b == nil {
			f.fail(w, &apiErr{404, "not_found", "backup not found"})
			return true
		}
		switch {
		case len(parts) == 2 && parts[1] == "restore":
			d := f.addDeviceLocked(fmt.Sprint(rec.Body["name"]), "debian-13", func(d map[string]any) {
				d["state"], d["ready"] = "provisioning", false
				d["backups"].(map[string]any)["restore"] = map[string]any{"pending": true}
			})
			f.write(w, 201, d)
		case len(parts) == 2 && parts[1] == "download":
			f.download(w, r)
		default:
			f.fail(w, &apiErr{404, "not_found", "no such endpoint"})
		}
	case path == "/api/user-templates" && r.Method == http.MethodGet:
		out := []any{}
		for _, t := range m.userTpls {
			out = append(out, t)
		}
		f.write(w, 200, out)
	case strings.HasPrefix(path, "/api/user-templates/"):
		id := strings.TrimPrefix(path, "/api/user-templates/")
		for i, t := range m.userTpls {
			if t["id"] != id {
				continue
			}
			if r.Method == http.MethodDelete {
				m.userTpls = append(m.userTpls[:i], m.userTpls[i+1:]...)
				w.WriteHeader(204)
				return true
			}
			if t["state"] == "capturing" {
				m.tplPolls++
				if m.tplPolls >= 2 {
					t["state"] = "ready"
				}
			}
			f.write(w, 200, t)
			return true
		}
		f.fail(w, &apiErr{404, "not_found", "template not found"})
	default:
		return false
	}
	return true
}

func (f *fakeAPI) download(w http.ResponseWriter, r *http.Request) {
	m := &f.more
	sum := sha256.Sum256(m.payload)
	w.Header().Set("X-Content-SHA256", hex.EncodeToString(sum[:]))
	w.Header().Set("Content-Disposition", `attachment; filename="../evil/web-1-20260101-1200.tar.zst"`)
	data := m.payload
	if h := r.Header.Get("Range"); h != "" {
		start, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimPrefix(h, "bytes="), "-"))
		if start >= len(data) {
			w.Header().Set("Content-Range", fmt.Sprintf("bytes */%d", len(data)))
			w.WriteHeader(416)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(data)-1, len(data)))
		w.Header().Set("Content-Length", strconv.Itoa(len(data)-start))
		w.WriteHeader(206)
		w.Write(data[start:])
		return
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	w.Write(data)
}

// deviceMore serves the new device sub-routes; it reports whether it did.
func (f *fakeAPI) deviceMore(w http.ResponseWriter, r *http.Request, rec recorded, d map[string]any, parts []string) bool {
	m := &f.more
	backups := d["backups"].(map[string]any)
	switch {
	case len(parts) == 2 && parts[1] == "extend":
		d["ttl_hours"] = d["ttl_hours"].(int) + int(rec.Body["hours"].(float64))
		f.write(w, 200, d)
	case len(parts) == 2 && parts[1] == "resize":
		res := d["resources"].(map[string]any)
		for _, k := range []string{"vcpus", "ram_mb", "storage_gb", "cpu_cap_percent"} {
			if v, ok := rec.Body[k]; ok {
				res[k] = v
			}
		}
		f.write(w, 200, d)
	case len(parts) == 2 && parts[1] == "shares" && r.Method == http.MethodGet:
		f.write(w, 200, m.shares)
	case len(parts) == 2 && parts[1] == "shares" && r.Method == http.MethodPost:
		m.shares = append(m.shares, map[string]any{"user_id": "u-" + fmt.Sprint(rec.Body["username"]), "username": rec.Body["username"],
			"role": rec.Body["role"], "created_at": time.Now().UTC().Format(time.RFC3339)})
		f.write(w, 200, m.shares)
	case len(parts) == 3 && parts[1] == "shares" && r.Method == http.MethodDelete:
		w.WriteHeader(204)
	case len(parts) == 4 && parts[1] == "backups" && parts[3] == "export":
		for _, it := range backups["items"].([]any) {
			if b := it.(map[string]any); b["id"] == parts[2] {
				b["export"] = map[string]any{"artifact_id": "art-1", "state": "pending"}
			}
		}
		f.write(w, 202, d)
	case len(parts) == 3 && parts[1] == "backups" && r.Method == http.MethodDelete:
		backups["items"] = []any{}
		f.write(w, 200, d)
	case len(parts) == 2 && parts[1] == "move":
		mv := map[string]any{"id": "mv-1", "device": map[string]any{"id": d["id"], "name": d["name"]}, "source": map[string]any{"id": "n1", "name": "homelab"},
			"target": map[string]any{"id": "n2", "name": "pi"}, "state": "exporting"}
		if n, ok := rec.Body["node_id"]; ok {
			mv["target"] = map[string]any{"id": n, "name": "pi"}
		}
		m.moves = append(m.moves, mv)
		f.write(w, 202, mv)
	case len(parts) == 2 && parts[1] == "save-as-template":
		t := map[string]any{"id": "11111111-2222-4333-8444-555555555555", "template_id": "user:11111111-2222-4333-8444-555555555555",
			"name": rec.Body["name"], "owner": map[string]any{"id": "u1", "username": "finn"}, "state": "capturing",
			"based_on": map[string]any{"id": "debian-13"}, "driver": "libvirt", "arch": "x86_64", "created_at": time.Now().UTC().Format(time.RFC3339)}
		m.userTpls = append(m.userTpls, t)
		f.write(w, 202, t)
	default:
		return false
	}
	return true
}
