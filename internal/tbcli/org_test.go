package tbcli

import (
	"net/http"
	"strings"
	"testing"
)

// fakeOrg is the folder state of the fake API.
type fakeOrg struct {
	folders []map[string]any
}

func (f *fakeAPI) orgFolders() []map[string]any { return f.more.org.folders }

// orgRoute serves /api/folders and the folder / tag filters of the device list.
func (f *fakeAPI) orgRoute(w http.ResponseWriter, r *http.Request, rec recorded) bool {
	path := r.URL.Path
	switch {
	case path == "/api/folders" && r.Method == http.MethodGet:
		out := []any{}
		for _, fo := range f.more.org.folders {
			out = append(out, fo)
		}
		f.write(w, 200, out)
	case path == "/api/folders" && r.Method == http.MethodPost:
		fo := map[string]any{"id": "f0000001-0000-4000-8000-00000000000" + string(rune('0'+len(f.more.org.folders)+1)), "name": rec.Body["name"],
			"color": rec.Body["color"], "priority": rec.Body["priority"], "devices": 0, "owner": map[string]any{"username": "finn"}}
		f.more.org.folders = append(f.more.org.folders, fo)
		f.write(w, 201, fo)
	case strings.HasPrefix(path, "/api/folders/"):
		id := strings.TrimPrefix(path, "/api/folders/")
		for i, fo := range f.more.org.folders {
			if fo["id"] != id {
				continue
			}
			switch r.Method {
			case http.MethodPatch:
				for k, v := range rec.Body {
					fo[k] = v
				}
				f.write(w, 200, fo)
			case http.MethodDelete:
				f.more.org.folders = append(f.more.org.folders[:i], f.more.org.folders[i+1:]...)
				w.WriteHeader(204)
			}
			return true
		}
		f.fail(w, &apiErr{404, "not_found", "folder not found"})
	case path == "/api/devices" && r.Method == http.MethodGet && (r.URL.Query().Has("folder") || r.URL.Query().Has("tag")):
		out := []any{}
		for _, id := range f.order {
			d, ok := f.devices[id]
			if !ok {
				continue
			}
			if want := r.URL.Query().Get("folder"); want != "" {
				fo, _ := d["folder"].(map[string]any)
				if (want == "none") != (fo == nil) || (fo != nil && want != "none" && fo["id"] != want && !strings.EqualFold(fo["name"].(string), want)) {
					continue
				}
			}
			var tags []string
			switch v := d["tags"].(type) {
			case []string:
				tags = v
			case []any:
				for _, x := range v {
					tags = append(tags, x.(string))
				}
			}
			ok = true
			for _, t := range r.URL.Query()["tag"] {
				found := false
				for _, x := range tags {
					found = found || x == t
				}
				ok = ok && found
			}
			if ok {
				out = append(out, d)
			}
		}
		f.write(w, 200, out)
	default:
		return false
	}
	return true
}

func TestFolderCommands(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	ta.mustRun(t, "folder", "create", "build & test", "--color", "#aabbcc", "--priority", "low")
	if r := f.last("POST", "/api/folders"); r.Body["name"] != "build & test" || r.Body["color"] != "#aabbcc" || r.Body["priority"] != "low" {
		t.Fatalf("create request: %v", r.Body)
	}
	if code := ta.run("folder", "create", "x", "--priority", "urgent"); code != ExitUsage {
		t.Errorf("bad priority: %d", code)
	}
	if out := ta.mustRun(t, "folder", "ls"); !strings.Contains(out, "build & test") || !strings.Contains(out, "low") || !strings.Contains(out, "#aabbcc") {
		t.Errorf("ls: %s", out)
	}
	ta.mustRun(t, "folder", "rename", "BUILD & test", "ci")
	if r := f.last("PATCH", "/api/folders/"); r.Body["name"] != "ci" {
		t.Fatalf("rename request: %v", r.Body)
	}
	ta.mustRun(t, "folder", "set", "ci", "--priority", "none", "--color", "none", "--order", "0")
	if r := f.last("PATCH", "/api/folders/"); r.Body["priority"] != "" || r.Body["color"] != "" || r.Body["sort_order"] != 0.0 {
		t.Fatalf("set request: %v", r.Body)
	}
	if code := ta.run("folder", "set", "ci"); code != ExitUsage {
		t.Errorf("set without changes: %d", code)
	}
	if code := ta.run("folder", "rename", "nope", "x"); code != ExitNotFound {
		t.Errorf("unknown folder: %d", code)
	}
	f.orgFolders()[0]["devices"] = 2.0
	if code := ta.run("folder", "rm", "ci"); code != ExitUsage {
		t.Errorf("rm of a used folder without --yes: %d", code)
	}
	ta.mustRun(t, "folder", "rm", "ci", "--yes")
	if len(f.orgFolders()) != 0 {
		t.Errorf("folder not deleted")
	}
}

func TestCreateListMoveTagPriority(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	ta.mustRun(t, "folder", "create", "prod", "--priority", "high")
	fid := f.orgFolders()[0]["id"].(string)

	ta.mustRun(t, "create", "debian-13", "--name", "web", "--ttl", "4h", "--folder", "PROD", "--tag", "a,b", "--tag", "c", "--priority", "HIGH", "--quiet")
	r := f.last("POST", "/api/devices")
	if r.Body["folder_id"] != fid || r.Body["priority"] != "high" || r.Body["preempt"] != nil {
		t.Fatalf("create request: %v", r.Body)
	}
	if tags, _ := r.Body["tags"].([]any); len(tags) != 3 {
		t.Fatalf("create tags: %v", r.Body["tags"])
	}
	if code := ta.run("create", "debian-13", "--ttl", "1h", "--folder", "nope"); code != ExitNotFound {
		t.Errorf("unknown folder: %d", code)
	}
	if code := ta.run("create", "debian-13", "--ttl", "1h", "--priority", "meh"); code != ExitUsage {
		t.Errorf("bad priority: %d", code)
	}
	ta.mustRun(t, "create", "debian-13", "--name", "pre", "--ttl", "1h", "--preempt", "--quiet")
	if r := f.last("POST", "/api/devices"); r.Body["preempt"] != true {
		t.Errorf("--preempt not sent: %v", r.Body)
	}

	// mv and tag.
	d := f.addDevice("db", func(d map[string]any) {
		d["tags"] = []string{"old", "keep"}
		d["effective_priority"] = "normal"
	})
	ta.mustRun(t, "mv", "db", "prod")
	if r := f.last("PATCH", "/api/devices/"); r.Body["folder_id"] != fid {
		t.Fatalf("mv request: %v", r.Body)
	}
	if out := ta.mustRun(t, "mv", "db", "none"); !strings.Contains(out, "no folder") {
		t.Errorf("mv none: %s", out)
	}
	if r := f.last("PATCH", "/api/devices/"); r.Body["folder_id"] != "" {
		t.Fatalf("unfile request: %v", r.Body)
	}
	if out := ta.mustRun(t, "tag", "db", "+New", "-old", "+keep"); !strings.Contains(out, "tags") {
		t.Errorf("tag out: %s", out)
	}
	r = f.last("PATCH", "/api/devices/")
	if tags, _ := r.Body["tags"].([]any); len(tags) != 2 || tags[0] != "keep" || tags[1] != "new" {
		t.Fatalf("tag request: %v", r.Body)
	}
	ta.mustRun(t, "tag", "db", "--remove", "keep", "--add", "x")
	if tags, _ := f.last("PATCH", "/api/devices/").Body["tags"].([]any); len(tags) != 2 || tags[0] != "new" || tags[1] != "x" {
		t.Fatalf("tag --add/--remove: %v", tags)
	}
	if code := ta.run("tag", "db"); code != ExitUsage {
		t.Errorf("tag without changes: %d", code)
	}
	_ = d
	ta.mustRun(t, "priority", "db", "critical")
	if r := f.last("PATCH", "/api/devices/"); r.Body["priority"] != "critical" {
		t.Fatalf("priority request: %v", r.Body)
	}
	ta.mustRun(t, "priority", "db", "inherit")
	if r := f.last("PATCH", "/api/devices/"); r.Body["priority"] != "" {
		t.Fatalf("inherit request: %v", r.Body)
	}
	if code := ta.run("priority", "db", "urgent"); code != ExitUsage {
		t.Errorf("bad priority: %d", code)
	}

	// list filters and columns.
	f.mu.Lock()
	for _, dd := range f.devices {
		if dd["name"] == "db" {
			dd["folder"] = map[string]any{"id": fid, "name": "prod"}
			dd["effective_priority"] = "high"
		}
	}
	f.mu.Unlock()
	out := ta.mustRun(t, "list", "--folder", "prod", "--tag", "x")
	if !strings.Contains(out, "FOLDER") || !strings.Contains(out, "PRIORITY") || !strings.Contains(out, "TAGS") || !strings.Contains(out, "db") || strings.Contains(out, "web") {
		t.Errorf("list: %s", out)
	}
	if got := f.last("GET", "/api/devices?"); got == nil || !strings.Contains(got.Path, "folder=prod") || !strings.Contains(got.Path, "tag=x") {
		t.Errorf("list request: %+v", got)
	}
	if out := ta.mustRun(t, "list", "--folder", "none", "-q"); strings.Contains(out, "db") {
		t.Errorf("unfiled filter: %s", out)
	}
	out = ta.mustRun(t, "show", "db")
	if !strings.Contains(out, "Folder:") || !strings.Contains(out, "Priority:") || !strings.Contains(out, "x") {
		t.Errorf("show: %s", out)
	}
}

func TestPreemptionPrompt(t *testing.T) {
	f := newFakeAPI(t)
	ta := newTestApp(t, f)
	f.addDevice("big", func(d map[string]any) { d["power"], d["state"] = "stopped", "stopped" })
	noRoom := &apiErr{409, "no_capacity", "the node homelab can't start big: not enough RAM; stopping 1 running device(s) with lower priority would make room (retry with \"preempt\": true)"}
	f.failPreempt = noRoom

	// Not on a terminal: the candidates are listed and the exit code says "no capacity".
	if code := ta.run("start", "big"); code != ExitQuota {
		t.Fatalf("exit %d", code)
	}
	if e := ta.errb.String(); !strings.Contains(e, "could be stopped") || !strings.Contains(e, "scratch") || !strings.Contains(e, "--preempt") {
		t.Errorf("stderr: %s", e)
	}
	// --preempt sends the flag.
	ta.mustRun(t, "start", "big", "--preempt")
	if r := f.last("PATCH", "/api/devices/"); r.Body["preempt"] != true || r.Body["power"] != "running" {
		t.Fatalf("preempt request: %v", r.Body)
	}
	// On a terminal, answering yes retries with preempt.
	f.mu.Lock()
	for _, d := range f.devices {
		d["power"], d["state"] = "stopped", "stopped"
	}
	f.mu.Unlock()
	ta.terminal = true
	ta.Stdin = strings.NewReader("y\n")
	ta.mustRun(t, "start", "big")
	if r := f.last("PATCH", "/api/devices/"); r.Body["preempt"] != true {
		t.Fatalf("retry after prompt: %v", r.Body)
	}
	// Answering no keeps the error.
	f.mu.Lock()
	for _, d := range f.devices {
		d["power"], d["state"] = "stopped", "stopped"
	}
	f.mu.Unlock()
	ta.Stdin = strings.NewReader("n\n")
	if code := ta.run("start", "big"); code != ExitQuota {
		t.Fatalf("declined: exit %d", code)
	}
}

func TestComputeTags(t *testing.T) {
	got := computeTags([]string{"b", "a"}, []string{"C", "a"}, []string{"B"}, false)
	if strings.Join(got, ",") != "a,c" {
		t.Errorf("computeTags: %v", got)
	}
	if got := computeTags([]string{"a"}, nil, nil, true); len(got) != 0 || got == nil {
		t.Errorf("clear: %#v", got)
	}
	rest, add, rem := splitTagOps([]string{"dev", "+a", "-b", "-h", "--json", "-json", "x"})
	if strings.Join(rest, ",") != "dev,-h,--json,-json,x" || strings.Join(add, ",") != "a" || strings.Join(rem, ",") != "b" {
		t.Errorf("splitTagOps: %v %v %v", rest, add, rem)
	}
}
