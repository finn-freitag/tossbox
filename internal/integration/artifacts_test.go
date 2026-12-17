package integration

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/finn-freitag/tossbox/internal/config"
	"github.com/finn-freitag/tossbox/internal/core"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func v09Caps() *agentv1.Capabilities {
	return &agentv1.Capabilities{
		Arch: "x86_64", Os: "linux", HostCores: 8, HostRamMb: 32768, HostStorageGb: 1000,
		Limits: &agentv1.NodeLimits{RamMb: 16384, StorageGb: 300},
		Drivers: []*agentv1.DriverCapabilities{{Name: "libvirt", Families: []string{"linux", "windows"},
			Services: []string{"ssh", "rdp", "vnc", "http", "https"}, Healthy: true, PasswordReset: true,
			Backups: true, BackupArtifacts: true, ImageCapture: true,
			Resize: &agentv1.ResizeCapabilities{CpuRam: true, Disk: true, DiskLive: true}},
			{Name: "browser", Families: []string{"browser"}, Services: []string{"vnc", "http"}, Healthy: true}},
	}
}

// v09Agent registers a node with the given address and connects an agent
// with v0.9 capabilities.
func v09Agent(t *testing.T, e *env, name, addr string) (*agent, string) {
	t.Helper()
	var res struct {
		Node            struct{ ID string } `json:"node"`
		EnrollmentToken string              `json:"enrollment_token"`
	}
	if code := e.do("POST", "/api/nodes", map[string]string{"name": name, "address": addr}, &res); code != 201 {
		t.Fatalf("create node %s: %d", name, code)
	}
	a, err := enrollAgent(t, e.grpcAddr, res.EnrollmentToken)
	if err != nil {
		t.Fatal(err)
	}
	a.caps = v09Caps()
	if _, err := a.connect(e.grpcAddr, nil); err != nil {
		t.Fatal(err)
	}
	return a, res.Node.ID
}

// waitApply skips messages until an ApplyDevice matches.
func (a *agent) waitApply(what string, pred func(*agentv1.DeviceSpec) bool) *agentv1.DeviceSpec {
	a.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m, ok := <-a.in:
			if !ok {
				a.t.Fatalf("%s: stream closed", what)
			}
			if sp := m.GetApplyDevice().GetDevice(); sp != nil && pred(sp) {
				return sp
			}
		case <-deadline:
			a.t.Fatalf("timeout waiting for %s", what)
		}
	}
}

func (a *agent) waitDelete(id string) {
	a.t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m, ok := <-a.in:
			if !ok {
				a.t.Fatal("stream closed")
			}
			if m.GetDeleteDevice().GetDeviceId() == id {
				return
			}
		case <-deadline:
			a.t.Fatalf("timeout waiting for DeleteDevice %s", id)
		}
	}
}

func (a *agent) send(st *agentv1.DeviceStatus) {
	a.t.Helper()
	if err := a.stream.Send(&agentv1.AgentMessage{Msg: &agentv1.AgentMessage_DeviceStatus{DeviceStatus: st}}); err != nil {
		a.t.Fatal(err)
	}
}

func upload(a *agent, id, token string, info *agentv1.ArtifactInfo, data []byte, sum string) (*agentv1.UploadResponse, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := agentv1.NewArtifactsClient(a.conn).Upload(ctx)
	if err != nil {
		return nil, err
	}
	if err := st.Send(&agentv1.UploadRequest{Msg: &agentv1.UploadRequest_Header{Header: &agentv1.UploadHeader{ArtifactId: id, Token: token, Info: info}}}); err != nil {
		return nil, err
	}
	for off := 0; off < len(data); off += 1 << 20 {
		end := min(off+1<<20, len(data))
		if err := st.Send(&agentv1.UploadRequest{Msg: &agentv1.UploadRequest_Chunk{Chunk: data[off:end]}}); err != nil {
			break // the server ended the stream; CloseAndRecv has the status
		}
	}
	if sum == "" {
		h := sha256.Sum256(data)
		sum = hex.EncodeToString(h[:])
	}
	st.Send(&agentv1.UploadRequest{Msg: &agentv1.UploadRequest_Trailer{Trailer: &agentv1.UploadTrailer{SizeBytes: int64(len(data)), Sha256: sum, ContentSizeBytes: int64(len(data)) * 2}}})
	return st.CloseAndRecv()
}

func download(a *agent, id, token string, offset int64) (*agentv1.DownloadHeader, []byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	st, err := agentv1.NewArtifactsClient(a.conn).Download(ctx, &agentv1.DownloadRequest{ArtifactId: id, Token: token, Offset: offset})
	if err != nil {
		return nil, nil, err
	}
	first, err := st.Recv()
	if err != nil {
		return nil, nil, err
	}
	var buf bytes.Buffer
	for {
		m, err := st.Recv()
		if errors.Is(err, io.EOF) {
			return first.GetHeader(), buf.Bytes(), nil
		}
		if err != nil {
			return nil, nil, err
		}
		buf.Write(m.GetChunk())
	}
}

func code(err error) codes.Code { return status.Code(err) }

func TestArtifactsBackupsTemplatesResizeMove(t *testing.T) {
	e := setup(t, func(_ *config.Config, d *core.Deps) { d.NotifyRetryDelays = []time.Duration{} })
	nctx, ncancel := context.WithCancel(context.Background())
	t.Cleanup(ncancel)
	e.svc.Notifier().Start(nctx)
	if code := e.do("POST", "/api/auth/login", map[string]string{"username": "admin", "password": "adminpass"}, nil); code != 200 {
		t.Fatal("login")
	}
	agA, nodeA := v09Agent(t, e, "node-a", "10.0.0.1")
	agB, nodeB := v09Agent(t, e, "node-b", "10.0.0.2")

	var dev struct {
		ID       string
		Services []struct{ Password string }
	}
	if c := e.do("POST", "/api/devices", map[string]any{"name": "src", "template_id": "debian-13", "node_id": nodeA,
		"resources": map[string]any{"vcpus": 2, "ram_mb": 2048, "storage_gb": 20}}, &dev); c != 201 {
		t.Fatalf("create: %d", c)
	}
	agA.waitApply("create", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == dev.ID })
	agA.send(&agentv1.DeviceStatus{DeviceId: dev.ID, State: agentv1.DeviceState_DEVICE_STATE_RUNNING, Ready: true})

	// ---------------------------------------------------------------- backup + export
	var view struct {
		Backups struct {
			ExportSupported bool `json:"export_supported"`
			Items           []struct {
				ID     string
				Export *struct {
					ArtifactID string `json:"artifact_id"`
					State      string
				}
			}
		}
	}
	if c := e.do("POST", "/api/devices/"+dev.ID+"/backups", map[string]any{"name": "b1", "export": true}, &view); c != 202 {
		t.Fatalf("backup with export: %d", c)
	}
	if !view.Backups.ExportSupported || len(view.Backups.Items) != 1 || view.Backups.Items[0].Export == nil {
		t.Fatalf("export view: %+v", view.Backups)
	}
	bid, aid := view.Backups.Items[0].ID, view.Backups.Items[0].Export.ArtifactID
	sp := agA.waitApply("backup export spec", func(s *agentv1.DeviceSpec) bool { return len(s.GetBackups()) == 1 })
	tgt := sp.GetBackups()[0].GetExport()
	if tgt.GetArtifactId() != aid || !strings.HasPrefix(tgt.GetUploadToken(), "tbx1.") {
		t.Fatalf("export target: %v", tgt)
	}
	payload := make([]byte, 2<<20+123)
	rand.Read(payload)
	info := &agentv1.ArtifactInfo{Kind: agentv1.ArtifactKind_ARTIFACT_KIND_BACKUP, Driver: "libvirt", Arch: "x86_64", Format: "tar",
		Compression: "zstd", MinStorageGb: 20, CreatedUnix: time.Now().Unix(),
		// libvirt boot metadata: must come back as template params.
		Params: map[string]string{"firmware": "uefi-secureboot", "tpm": "2.0", "machine": "q35", "disk_bus": "sata"}}

	// Wrong token, other node, wrong kind, wrong driver, bad sha256.
	if _, err := upload(agA, aid, tgt.GetUploadToken()+"x", info, payload, ""); code(err) != codes.Unauthenticated {
		t.Fatalf("bad token: %v", err)
	}
	if _, err := upload(agB, aid, tgt.GetUploadToken(), info, payload, ""); code(err) != codes.Unauthenticated {
		t.Fatalf("token from another node: %v", err)
	}
	wrongKind := &agentv1.ArtifactInfo{Kind: agentv1.ArtifactKind_ARTIFACT_KIND_IMAGE, Driver: "libvirt"}
	if _, err := upload(agA, aid, tgt.GetUploadToken(), wrongKind, payload, ""); code(err) != codes.InvalidArgument {
		t.Fatalf("wrong kind: %v", err)
	}
	if _, err := upload(agA, aid, tgt.GetUploadToken(), &agentv1.ArtifactInfo{Kind: agentv1.ArtifactKind_ARTIFACT_KIND_BACKUP, Driver: "lxc"}, payload, ""); code(err) != codes.InvalidArgument {
		t.Fatalf("wrong driver: %v", err)
	}
	if _, err := upload(agA, aid, tgt.GetUploadToken(), info, payload, strings.Repeat("0", 64)); code(err) != codes.DataLoss {
		t.Fatalf("bad sha256: %v", err)
	}
	res, err := upload(agA, aid, tgt.GetUploadToken(), info, payload, "")
	if err != nil || res.GetSizeBytes() != int64(len(payload)) {
		t.Fatalf("upload: %v %v", res, err)
	}
	if _, err := upload(agA, aid, tgt.GetUploadToken(), info, payload, ""); code(err) != codes.AlreadyExists {
		t.Fatalf("second upload: %v", err)
	}
	agA.send(&agentv1.DeviceStatus{DeviceId: dev.ID, State: agentv1.DeviceState_DEVICE_STATE_RUNNING, Ready: true,
		Backups: []*agentv1.BackupStatus{{BackupId: bid, State: agentv1.BackupState_BACKUP_STATE_READY, CreatedUnix: time.Now().Unix(),
			Export: &agentv1.ExportStatus{ArtifactId: aid, State: agentv1.ExportState_EXPORT_STATE_DONE}}}})
	eventually(t, "export ready", func() bool {
		e.do("GET", "/api/devices/"+dev.ID, nil, &view)
		return len(view.Backups.Items) == 1 && view.Backups.Items[0].Export.State == "ready"
	})

	// Off-node backups list and HTTPS download (full and resumed).
	var list []struct {
		ID, State string
		SizeBytes int64 `json:"size_bytes"`
		Device    struct{ Exists bool }
	}
	e.do("GET", "/api/backups", nil, &list)
	if len(list) != 1 || list[0].ID != aid || list[0].State != "ready" || list[0].SizeBytes != int64(len(payload)) || !list[0].Device.Exists {
		t.Fatalf("backups: %+v", list)
	}
	resp, err := e.client.Get(e.api.URL + "/api/backups/" + aid + "/download")
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || !bytes.Equal(got, payload) || !strings.Contains(resp.Header.Get("Content-Disposition"), ".tar.zst") {
		t.Fatalf("download: %d %d bytes %v", resp.StatusCode, len(got), resp.Header)
	}
	req, _ := http.NewRequest("GET", e.api.URL+"/api/backups/"+aid+"/download", nil)
	req.Header.Set("Range", "bytes=1000-")
	resp, err = e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	got, _ = io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 206 || !bytes.Equal(got, payload[1000:]) {
		t.Fatalf("ranged download: %d %d", resp.StatusCode, len(got))
	}
	// A range starting at (or after) the end is not satisfiable.
	for _, off := range []int{len(payload), len(payload) + 5} {
		req, _ = http.NewRequest("GET", e.api.URL+"/api/backups/"+aid+"/download", nil)
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", off))
		resp, err = e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 416 || resp.Header.Get("Content-Range") != fmt.Sprintf("bytes */%d", len(payload)) {
			t.Fatalf("range at offset %d: %d %v", off, resp.StatusCode, resp.Header)
		}
	}

	// Another user can't see or download it, not even as a manager of the
	// device: off-node backups belong to the device's owner.
	eveU := e.newUser("eve", nil, nil)
	eve := eveU.c
	if c := e.doWith(eve, "GET", "/api/backups/"+aid+"/download", nil, nil, nil); c != 404 {
		t.Fatalf("eve download: %d", c)
	}
	if c := e.do("POST", "/api/devices/"+dev.ID+"/shares", map[string]string{"username": "eve", "role": "manager"}, nil); c != 200 {
		t.Fatalf("share: %d", c)
	}
	for _, r := range []struct{ method, path string }{
		{"GET", "/api/backups/" + aid}, {"GET", "/api/backups/" + aid + "/download"}, {"POST", "/api/backups/" + aid + "/restore"},
		{"PATCH", "/api/backups/" + aid}, {"DELETE", "/api/backups/" + aid},
	} {
		if c := eveU.do(r.method, r.path, map[string]any{"name": "x"}, nil); c != 404 {
			t.Fatalf("manager %s %s: %d", r.method, r.path, c)
		}
	}
	var eveList []any
	if eveU.do("GET", "/api/backups", nil, &eveList); len(eveList) != 0 {
		t.Fatalf("manager sees the owner's off-node backups: %v", eveList)
	}
	// Managers may store backups off the node (passes authorization: 409
	// because it is already stored), but not resize, save as template or move.
	if c := eveU.do("POST", "/api/devices/"+dev.ID+"/backups/"+bid+"/export", nil, nil); c != 409 {
		t.Fatalf("manager export: %d", c)
	}
	for _, r := range []struct {
		path string
		body any
	}{{"/resize", map[string]any{"storage_gb": 40}}, {"/save-as-template", map[string]any{"name": "x"}}, {"/move", map[string]any{}}} {
		if c := eveU.do("POST", "/api/devices/"+dev.ID+r.path, r.body, nil); c != 403 {
			t.Fatalf("manager %s: %d", r.path, c)
		}
	}
	var eveView struct {
		Access       string
		ImageCapture bool `json:"image_capture"`
		Resize       struct{ Capabilities struct{ Disk bool } }
		Backups      struct {
			ExportSupported bool `json:"export_supported"`
		}
	}
	if eveU.do("GET", "/api/devices/"+dev.ID, nil, &eveView); eveView.Access != "manager" || eveView.ImageCapture || eveView.Resize.Capabilities.Disk || !eveView.Backups.ExportSupported {
		t.Fatalf("manager view: %+v", eveView)
	}
	// Eve follows the device: move notifications by SSE and webhook.
	sink := &hookSink{}
	if c := eveU.do("POST", "/api/me/notification-channels", map[string]any{"name": "hook", "type": "webhook",
		"config": map[string]string{"url": httptestServer(t, sink)}}, nil); c != 201 {
		t.Fatalf("channel: %d", c)
	}
	eveEvents := eveU.sse(t)

	// ---------------------------------------------------------------- restore into a new device
	var restored struct {
		ID   string
		Node struct{ ID string }
	}
	if c := e.do("POST", "/api/backups/"+aid+"/restore", map[string]any{"name": "restored", "node_id": nodeB}, &restored); c != 201 {
		t.Fatalf("restore as new device: %d", c)
	}
	rsp := agB.waitApply("restore spec", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == restored.ID })
	src := rsp.GetRestore().GetArtifact()
	if tp := rsp.GetTemplate().GetParams(); tp["firmware"] != "efi" || tp["secure_boot"] != "true" || tp["tpm"] != "true" || tp["disk_bus"] != "sata" {
		t.Fatalf("restored boot params: %v", tp)
	}
	if rsp.GetRestore().GetRevision() != 1 || src.GetArtifactId() != aid || src.GetDownloadToken() == "" || rsp.GetServices()[0].GetPassword() != dev.Services[0].Password {
		t.Fatalf("restore spec: %v", rsp)
	}
	hdr, data, err := download(agB, aid, src.GetDownloadToken(), 0)
	if err != nil || !bytes.Equal(data, payload) || hdr.GetInfo().GetArch() != "x86_64" || hdr.GetSha256() == "" {
		t.Fatalf("grpc download: %v %d", err, len(data))
	}
	if _, data, err = download(agB, aid, src.GetDownloadToken(), 5000); err != nil || !bytes.Equal(data, payload[5000:]) {
		t.Fatalf("resumed download: %v", err)
	}
	if _, _, err := download(agB, aid, src.GetDownloadToken(), int64(len(payload))+1); code(err) != codes.OutOfRange {
		t.Fatalf("offset beyond end: %v", err)
	}
	if _, _, err := download(agA, aid, src.GetDownloadToken(), 0); code(err) != codes.Unauthenticated {
		t.Fatalf("download token used by another node: %v", err)
	}
	// No existence oracle: an unknown artifact answers like a bad token.
	if _, _, err := download(agB, uuid.NewString(), src.GetDownloadToken(), 0); code(err) != codes.Unauthenticated {
		t.Fatalf("download of an unknown artifact: %v", err)
	}
	if _, _, err := download(agB, aid, src.GetDownloadToken()+"x", 0); code(err) != codes.Unauthenticated {
		t.Fatalf("download with a bad token: %v", err)
	}
	// A rejected token is replaced by a new one.
	agB.send(&agentv1.DeviceStatus{DeviceId: restored.ID, State: agentv1.DeviceState_DEVICE_STATE_PROVISIONING, TokenRejectedArtifacts: []string{aid}})
	time.Sleep(100 * time.Millisecond)
	agB.send(&agentv1.DeviceStatus{DeviceId: restored.ID, State: agentv1.DeviceState_DEVICE_STATE_PROVISIONING, TokenRejectedArtifacts: []string{aid}})
	fresh := agB.waitApply("fresh token", func(s *agentv1.DeviceSpec) bool {
		return s.GetDeviceId() == restored.ID && s.GetRestore().GetArtifact().GetDownloadToken() != src.GetDownloadToken()
	})
	if _, _, err := download(agB, aid, src.GetDownloadToken(), 0); code(err) != codes.Unauthenticated {
		t.Fatalf("old token after refresh: %v", err)
	}
	if _, _, err := download(agB, aid, fresh.GetRestore().GetArtifact().GetDownloadToken(), 0); err != nil {
		t.Fatalf("fresh token: %v", err)
	}
	// Deleting the backup while the restore runs is refused.
	if c := e.do("DELETE", "/api/backups/"+aid, nil, nil); c != 409 {
		t.Fatalf("delete backup in use: %d", c)
	}
	agB.send(&agentv1.DeviceStatus{DeviceId: restored.ID, State: agentv1.DeviceState_DEVICE_STATE_RUNNING, Ready: true, RestoreRevision: 1})
	eventually(t, "restored", func() bool {
		var d struct {
			Backups struct{ Restore struct{ Pending bool } }
		}
		e.do("GET", "/api/devices/"+restored.ID, nil, &d)
		return !d.Backups.Restore.Pending
	})

	// ---------------------------------------------------------------- resize
	var rv struct {
		Resources struct {
			VCPUs     int   `json:"vcpus"`
			StorageGB int64 `json:"storage_gb"`
		}
		Resize struct{ Pending bool }
	}
	if c := e.do("POST", "/api/devices/"+dev.ID+"/resize", map[string]any{"vcpus": 4}, nil); c != 409 {
		t.Fatalf("cpu resize of a running device without live support: %d", c)
	}
	if c := e.do("POST", "/api/devices/"+dev.ID+"/resize", map[string]any{"storage_gb": 10}, nil); c != 400 {
		t.Fatalf("shrink: %d", c)
	}
	if c := e.do("POST", "/api/devices/"+dev.ID+"/resize", map[string]any{"ram_mb": 17000, "apply": "next_restart"}, nil); c != 503 {
		t.Fatalf("resize beyond node capacity: %d", c)
	}
	if c := e.do("POST", "/api/devices/"+dev.ID+"/resize", map[string]any{"storage_gb": 30}, &rv); c != 200 || rv.Resources.StorageGB != 30 {
		t.Fatalf("live disk grow: %d %+v", c, rv)
	}
	agA.waitApply("resize spec", func(s *agentv1.DeviceSpec) bool { return s.GetResources().GetStorageGb() == 30 })
	if c := e.do("POST", "/api/devices/"+dev.ID+"/resize", map[string]any{"vcpus": 4, "apply": "restart"}, &rv); c != 200 || rv.Resources.VCPUs != 4 {
		t.Fatalf("resize with restart: %d", c)
	}
	agA.waitApply("stop for resize", func(s *agentv1.DeviceSpec) bool {
		return s.GetResources().GetVcpus() == 4 && s.GetPower() == agentv1.PowerState_POWER_STATE_STOPPED
	})
	agA.send(&agentv1.DeviceStatus{DeviceId: dev.ID, State: agentv1.DeviceState_DEVICE_STATE_STOPPED,
		AppliedResources: &agentv1.Resources{Vcpus: 4, RamMb: 2048, StorageGb: 30}})
	agA.waitApply("start after resize", func(s *agentv1.DeviceSpec) bool { return s.GetPower() == agentv1.PowerState_POWER_STATE_RUNNING })
	agA.send(&agentv1.DeviceStatus{DeviceId: dev.ID, State: agentv1.DeviceState_DEVICE_STATE_RUNNING, Ready: true,
		AppliedResources: &agentv1.Resources{Vcpus: 4, RamMb: 2048, StorageGb: 30}})

	// ---------------------------------------------------------------- save as template
	var tpl struct {
		ID, TemplateID, State string `json:"-"`
	}
	var tplRaw map[string]any
	if c := e.do("POST", "/api/devices/"+dev.ID+"/save-as-template", map[string]any{"name": "My Debian", "generalize": true}, &tplRaw); c != 202 {
		t.Fatalf("save as template: %d %v", c, tplRaw)
	}
	tpl.ID, tpl.TemplateID = tplRaw["id"].(string), tplRaw["template_id"].(string)
	csp := agA.waitApply("capture spec", func(s *agentv1.DeviceSpec) bool { return len(s.GetImageCaptures()) == 1 })
	capt := csp.GetImageCaptures()[0]
	if !capt.GetGeneralize() || capt.GetTarget().GetUploadToken() == "" {
		t.Fatalf("capture: %v", capt)
	}
	img := []byte("qcow2 image bytes")
	if _, err := upload(agA, capt.GetTarget().GetArtifactId(), capt.GetTarget().GetUploadToken(),
		&agentv1.ArtifactInfo{Kind: agentv1.ArtifactKind_ARTIFACT_KIND_IMAGE, Driver: "libvirt", Arch: "x86_64", Format: "qcow2", MinStorageGb: 30, Generalized: true,
			Params: map[string]string{"firmware": "uefi", "machine": "q35"}}, img, ""); err != nil {
		t.Fatalf("image upload: %v", err)
	}
	agA.waitApply("capture removed", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == dev.ID && len(s.GetImageCaptures()) == 0 })
	var opts struct {
		Templates []struct{ ID, Source string } `json:"templates"`
	}
	e.do("GET", "/api/create-options", nil, &opts)
	found := false
	for _, o := range opts.Templates {
		found = found || (o.ID == tpl.TemplateID && o.Source == "user")
	}
	if !found {
		t.Fatalf("user template not in create options: %+v", opts.Templates)
	}
	if c := e.doWith(eve, "GET", "/api/user-templates/"+tpl.ID, nil, nil, nil); c != 404 {
		t.Fatalf("eve sees private template: %d", c)
	}
	var fromTpl struct{ ID string }
	if c := e.do("POST", "/api/devices", map[string]any{"name": "from-tpl", "template_id": tpl.TemplateID, "node_id": nodeB}, &fromTpl); c != 201 {
		t.Fatalf("create from template: %d", c)
	}
	tsp := agB.waitApply("template device", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == fromTpl.ID })
	if tp := tsp.GetTemplate().GetParams(); tp["firmware"] != "efi" || tp["secure_boot"] != "false" || tp["tpm"] != "false" {
		t.Fatalf("template boot params: %v", tp)
	}
	im := tsp.GetTemplate().GetImage()
	if im.GetUrl() != "artifact:"+capt.GetTarget().GetArtifactId() || im.GetDownloadToken() == "" || im.GetFormat() != "qcow2" || tsp.GetResources().GetStorageGb() < 30 {
		t.Fatalf("template image spec: %v", tsp)
	}
	if _, data, err := download(agB, capt.GetTarget().GetArtifactId(), im.GetDownloadToken(), 0); err != nil || !bytes.Equal(data, img) {
		t.Fatalf("image download: %v", err)
	}
	if c := e.do("DELETE", "/api/user-templates/"+tpl.ID, nil, nil); c != 409 {
		t.Fatalf("delete template in use: %d", c)
	}
	agB.send(&agentv1.DeviceStatus{DeviceId: fromTpl.ID, State: agentv1.DeviceState_DEVICE_STATE_RUNNING, Ready: true})
	eventually(t, "template device running", func() bool {
		var d struct{ State string }
		e.do("GET", "/api/devices/"+fromTpl.ID, nil, &d)
		return d.State == "running"
	})
	if c := e.do("DELETE", "/api/user-templates/"+tpl.ID, nil, nil); c != 204 {
		t.Fatalf("delete template: %d", c)
	}

	// ---------------------------------------------------------------- move A -> B
	var mv struct{ ID, State string }
	if c := e.do("POST", "/api/devices/"+dev.ID+"/move", map[string]any{"node_id": nodeB}, &mv); c != 202 || mv.State != "exporting" {
		t.Fatalf("move: %d %+v", c, mv)
	}
	if c := e.do("POST", "/api/devices/"+dev.ID+"/resize", map[string]any{"vcpus": 2}, nil); c != 409 {
		t.Fatalf("resize while moving: %d", c)
	}
	msp := agA.waitApply("move export", func(s *agentv1.DeviceSpec) bool {
		return s.GetPower() == agentv1.PowerState_POWER_STATE_STOPPED && len(s.GetBackups()) == 2
	})
	mb := msp.GetBackups()[1]
	if _, err := upload(agA, mb.GetExport().GetArtifactId(), mb.GetExport().GetUploadToken(), info, payload[:4096], ""); err != nil {
		t.Fatalf("move upload: %v", err)
	}
	tgtSpec := agB.waitApply("move target spec", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == dev.ID })
	if tgtSpec.GetRestore().GetArtifact().GetArtifactId() != mb.GetExport().GetArtifactId() || len(tgtSpec.GetBackups()) != 0 ||
		tgtSpec.GetPower() != agentv1.PowerState_POWER_STATE_RUNNING || tgtSpec.GetServices()[0].GetPublicPort() == 0 {
		t.Fatalf("target spec: %v", tgtSpec)
	}
	rrev := tgtSpec.GetRestore().GetRevision()
	agB.send(&agentv1.DeviceStatus{DeviceId: dev.ID, State: agentv1.DeviceState_DEVICE_STATE_PROVISIONING, Message: "Restoring"})
	agB.send(&agentv1.DeviceStatus{DeviceId: dev.ID, State: agentv1.DeviceState_DEVICE_STATE_RUNNING, Ready: true, RestoreRevision: rrev})
	agA.waitDelete(dev.ID)
	var moved struct {
		Node    struct{ ID string }
		Move    *struct{ State string }
		Backups struct{ Items []any }
	}
	if ev := eveEvents.next(t, "move_finished"); !strings.Contains(ev, dev.ID) {
		t.Fatalf("move_finished: %s", ev)
	}
	eventually(t, "device.moved webhook", func() bool { return sink.count("device.moved") == 1 })
	e.do("GET", "/api/devices/"+dev.ID, nil, &moved)
	if moved.Node.ID != nodeB || moved.Move != nil || len(moved.Backups.Items) != 0 {
		t.Fatalf("after move: %+v", moved)
	}
	for _, r := range e.gw.routes() {
		if r.DeviceID == dev.ID && !strings.HasPrefix(r.Target, "10.0.0.2:") {
			t.Fatalf("route still to the old node: %+v", r)
		}
	}
	// The off-node backup made before the move still exists; the move's artifact is gone.
	e.do("GET", "/api/backups", nil, &list)
	if len(list) != 1 || list[0].ID != aid {
		t.Fatalf("backups after move: %+v", list)
	}

	// ---------------------------------------------------------------- failed move rolls back
	if c := e.do("POST", "/api/devices/"+dev.ID+"/move", nil, &mv); c != 202 {
		t.Fatalf("move back: %d", c)
	}
	msp = agB.waitApply("move back export", func(s *agentv1.DeviceSpec) bool { return s.GetDeviceId() == dev.ID && len(s.GetBackups()) == 1 })
	agB.send(&agentv1.DeviceStatus{DeviceId: dev.ID, State: agentv1.DeviceState_DEVICE_STATE_STOPPED, Backups: []*agentv1.BackupStatus{{
		BackupId: msp.GetBackups()[0].GetBackupId(), State: agentv1.BackupState_BACKUP_STATE_FAILED, Error: "disk full"}}})
	agB.waitApply("rolled back", func(s *agentv1.DeviceSpec) bool {
		return s.GetDeviceId() == dev.ID && len(s.GetBackups()) == 0 && s.GetPower() == agentv1.PowerState_POWER_STATE_RUNNING
	})
	if ev := eveEvents.next(t, "move_failed"); !strings.Contains(ev, "disk full") {
		t.Fatalf("move_failed: %s", ev)
	}
	eventually(t, "device.move_failed webhook", func() bool { return sink.count("device.move_failed") == 1 })
	var mvs []struct{ State, Error string }
	e.do("GET", "/api/moves", nil, &mvs)
	if len(mvs) < 2 || mvs[0].State != "failed" || !strings.Contains(mvs[0].Error, "disk full") {
		t.Fatalf("moves: %+v", mvs)
	}

	// ---------------------------------------------------------------- drain
	if c := e.do("POST", "/api/devices", map[string]any{"name": "web", "template_id": "browser-test", "node_id": nodeB, "ttl_hours": 1}, nil); c != 201 {
		t.Fatalf("browser device: %d", c)
	}
	var drain struct {
		Node      struct{ Draining bool }
		Moves     []struct{ State string }
		Unmovable []struct {
			Device struct{ Name string }
			Reason string
		}
	}
	if c := e.do("POST", "/api/nodes/"+nodeB+"/drain", nil, &drain); c != 202 || !drain.Node.Draining {
		t.Fatalf("drain: %d %+v", c, drain)
	}
	unm := map[string]string{}
	for _, u := range drain.Unmovable {
		unm[u.Device.Name] = u.Reason
	}
	if !strings.Contains(unm["web"], "can't move") {
		t.Fatalf("unmovable: %+v", drain.Unmovable)
	}
	// No new devices on a draining node.
	if c := e.do("POST", "/api/devices", map[string]any{"name": "x9", "template_id": "debian-13", "node_id": nodeB}, nil); c != 503 {
		t.Fatalf("create on draining node: %d", c)
	}
	if c := e.do("POST", "/api/nodes/"+nodeB+"/undrain", nil, &drain); c != 200 || drain.Node.Draining {
		t.Fatalf("undrain: %d", c)
	}

	// ---------------------------------------------------------------- device deletion keeps off-node backups
	if c := e.do("DELETE", "/api/devices/"+dev.ID, nil, nil); c != 202 {
		t.Fatalf("delete: %d", c)
	}
	agB.waitDelete(dev.ID)
	agB.send(&agentv1.DeviceStatus{DeviceId: dev.ID, State: agentv1.DeviceState_DEVICE_STATE_DESTROYED})
	eventually(t, "device gone", func() bool { return e.do("GET", "/api/devices/"+dev.ID, nil, nil) == 404 })
	e.do("GET", "/api/backups", nil, &list)
	if len(list) != 1 || list[0].Device.Exists {
		t.Fatalf("orphaned backup: %+v", list)
	}
	if c := e.do("DELETE", "/api/backups/"+aid, nil, nil); c != 204 {
		t.Fatalf("delete off-node backup: %d", c)
	}
	if _, _, err := download(agB, aid, fresh.GetRestore().GetArtifact().GetDownloadToken(), 0); code(err) != codes.Unauthenticated {
		// Deleting the artifact revoked its tokens; gone looks like unknown.
		t.Fatalf("download of a deleted artifact: %v", err)
	}
}

func newClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{Jar: jar}
}
