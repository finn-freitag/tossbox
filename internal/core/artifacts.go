package core

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"strconv"
	"strings"
	"time"

	agentv1 "github.com/finn-freitag/tb-proto/gen/agent/v1"
	"github.com/google/uuid"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"

	"github.com/finn-freitag/tossbox/internal/artifactstore"
	"github.com/finn-freitag/tossbox/internal/model"
	"github.com/finn-freitag/tossbox/internal/secrets"
	"github.com/finn-freitag/tossbox/internal/store"
)

// Transfer directions of artifact tokens.
const (
	DirUpload   = "upload"
	DirDownload = "download"
)

// ChunkSize is the maximum payload per UploadRequest/DownloadResponse chunk.
const ChunkSize = 1 << 20

const tokenPrefix = "tbx1."

// ArtifactsAvailable reports whether artifact storage is configured.
func (s *Service) ArtifactsAvailable() bool { return s.blobs != nil }

func (s *Service) tokenTTL() time.Duration {
	if s.cfg.ArtifactTokenTTL > 0 {
		return s.cfg.ArtifactTokenTTL
	}
	return 24 * time.Hour
}

func (s *Service) maxArtifactBytes() int64 {
	if s.cfg.ArtifactMaxBytes > 0 {
		return s.cfg.ArtifactMaxBytes
	}
	return 500 << 30
}

// renderToken recomputes a token from its row: "tbx1." + id + "." + HMAC
// over everything the token is bound to. Only its hash is stored.
func (s *Service) renderToken(t *store.ArtifactToken) string {
	id, _ := uuid.Parse(t.ID)
	mac := s.box.MAC("artifact-token", t.ID, t.ArtifactID, t.NodeID, t.DeviceID, t.Direction, strconv.FormatInt(t.ExpiresAt.Unix(), 10))
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(id[:]) + "." + base64.RawURLEncoding.EncodeToString(mac)
}

// mintToken issues a new token for a transfer.
func (s *Service) mintToken(ctx context.Context, artifactID, nodeID, deviceID, dir string) (string, error) {
	t := &store.ArtifactToken{
		ID: uuid.NewString(), ArtifactID: artifactID, NodeID: nodeID, DeviceID: deviceID, Direction: dir,
		ExpiresAt: time.Now().Add(s.tokenTTL()).Truncate(time.Second),
	}
	tok := s.renderToken(t)
	t.Hash = secrets.Hash(tok)
	if err := s.store.InsertArtifactToken(ctx, t); err != nil {
		return "", err
	}
	return tok, nil
}

// tokenSet hands out tokens while a device spec is built. A current token
// is reused; a new one is minted if there is none, or if the transfer is
// still needed and the newest token expires soon.
type tokenSet struct {
	s        *Service
	ctx      context.Context
	nodeID   string
	deviceID string
	minted   bool
}

func (ts *tokenSet) get(artifactID, dir string, needed bool) string {
	t, err := ts.s.store.LatestArtifactToken(ts.ctx, artifactID, ts.nodeID, ts.deviceID, dir)
	if err == nil && (!needed || time.Until(t.ExpiresAt) > ts.s.tokenTTL()/4) {
		return ts.s.renderToken(t)
	}
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		ts.s.log.Warn("artifact token lookup", "err", err)
		return ""
	}
	tok, err := ts.s.mintToken(ts.ctx, artifactID, ts.nodeID, ts.deviceID, dir)
	if err != nil {
		ts.s.log.Warn("mint artifact token", "artifact", artifactID, "err", err)
		return ""
	}
	ts.minted = true
	return tok
}

// checkToken validates a transfer token: it must exist, match its stored
// hash (constant time), be bound to this node, artifact and direction and
// not be expired.
func (s *Service) checkToken(ctx context.Context, nodeID, artifactID, token, dir string) (*store.ArtifactToken, error) {
	bad := status.Error(codes.Unauthenticated, "artifact token invalid, expired or not issued for this node/artifact/direction")
	if len(token) > 1024 || !strings.HasPrefix(token, tokenPrefix) {
		return nil, bad
	}
	idPart, _, ok := strings.Cut(strings.TrimPrefix(token, tokenPrefix), ".")
	if !ok {
		return nil, bad
	}
	raw, err := base64.RawURLEncoding.DecodeString(idPart)
	if err != nil || len(raw) != 16 {
		return nil, bad
	}
	id, _ := uuid.FromBytes(raw)
	t, err := s.store.GetArtifactToken(ctx, id.String())
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, bad
		}
		return nil, status.Error(codes.Unavailable, "token lookup failed")
	}
	if subtle.ConstantTimeCompare([]byte(secrets.Hash(token)), []byte(t.Hash)) != 1 ||
		t.NodeID != nodeID || t.ArtifactID != artifactID || t.Direction != dir || !time.Now().Before(t.ExpiresAt) {
		return nil, bad
	}
	return t, nil
}

func kindOf(k agentv1.ArtifactKind) string {
	switch k {
	case agentv1.ArtifactKind_ARTIFACT_KIND_BACKUP:
		return store.ArtifactKindBackup
	case agentv1.ArtifactKind_ARTIFACT_KIND_IMAGE:
		return store.ArtifactKindImage
	}
	return ""
}

func protoKind(k string) agentv1.ArtifactKind {
	if k == store.ArtifactKindImage {
		return agentv1.ArtifactKind_ARTIFACT_KIND_IMAGE
	}
	return agentv1.ArtifactKind_ARTIFACT_KIND_BACKUP
}

// parseInfo decodes a stored ArtifactInfo (empty on errors).
func parseInfo(raw json.RawMessage) *agentv1.ArtifactInfo {
	info := &agentv1.ArtifactInfo{}
	if len(raw) > 0 {
		_ = protojson.UnmarshalOptions{DiscardUnknown: true}.Unmarshal(raw, info)
	}
	return info
}

// artifactLimit is how many bytes an artifact may have: the global limit
// and, except for temporary move artifacts, the owner's remaining quota.
// With reserve, uploads of the owner that are still running count as used
// (their declared size), so parallel uploads can't each take the whole
// remaining quota; without it only finished artifacts count (the check
// when an upload completes).
func (s *Service) artifactLimit(ctx context.Context, a *store.Artifact, reserve bool) (int64, error) {
	limit := s.maxArtifactBytes()
	if a.Purpose == store.ArtifactPurposeMove {
		return limit, nil
	}
	u, err := s.store.GetUser(ctx, a.OwnerID)
	if err != nil {
		return 0, err
	}
	if q := u.Quota.MaxArtifactStorageGB; q > 0 {
		used, err := s.store.ArtifactUsageBytes(ctx, a.OwnerID)
		if err != nil {
			return 0, err
		}
		if reserve {
			res, err := s.store.ArtifactReservedBytes(ctx, a.OwnerID, a.ID)
			if err != nil {
				return 0, err
			}
			used += res
		}
		limit = min(limit, max(q<<30-used, 0))
	}
	return limit, nil
}

// checkArtifactQuota rejects new backups/templates of users whose artifact
// storage quota is used up.
func (s *Service) checkArtifactQuota(ctx context.Context, u *store.User) error {
	q := u.Quota.MaxArtifactStorageGB
	if q <= 0 {
		return nil
	}
	used, err := s.store.ArtifactUsageBytes(ctx, u.ID)
	if err != nil {
		return err
	}
	if used >= q<<30 {
		return model.Errf(model.CodeQuotaExceeded, "quota exceeded for off-node storage: %.1f GB of your %d GB used; delete off-node backups or templates first", float64(used)/(1<<30), q)
	}
	return nil
}

// ---------------------------------------------------------------- upload

// Upload is one artifact upload in progress (Artifacts.Upload).
type Upload struct {
	s        *Service
	a        *store.Artifact
	info     *agentv1.ArtifactInfo
	limit    int64
	declared int64
	n        int64
	h        hash.Hash
	pw       *io.PipeWriter
	cancel   context.CancelFunc
	result   chan putResult
	putDone  chan struct{} // closed when the storage Put returned
	done     chan struct{} // closed when the upload ended (registry)
	aborted  chan struct{} // closed when superseded
	finished bool
}

type putResult struct {
	key string
	err error
}

// BeginUpload authenticates an upload header (the node is already
// authenticated by mTLS) and starts streaming into the artifact storage.
func (s *Service) BeginUpload(ctx context.Context, nodeID string, h *agentv1.UploadHeader) (*Upload, error) {
	if s.blobs == nil {
		return nil, status.Error(codes.FailedPrecondition, "artifact storage is not configured on this dashboard")
	}
	id := h.GetArtifactId()
	if _, err := uuid.Parse(id); err != nil {
		return nil, status.Error(codes.InvalidArgument, "invalid artifact_id")
	}
	if _, err := s.checkToken(ctx, nodeID, id, h.GetToken(), DirUpload); err != nil {
		return nil, err
	}
	a, err := s.store.GetArtifact(ctx, id)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, status.Error(codes.Unauthenticated, "artifact token invalid")
		}
		return nil, status.Error(codes.Unavailable, "artifact lookup failed")
	}
	if a.State == store.ArtifactReady {
		return nil, status.Error(codes.AlreadyExists, "artifact is already complete")
	}
	info := h.GetInfo()
	if info == nil {
		return nil, status.Error(codes.InvalidArgument, "header without info")
	}
	if kindOf(info.GetKind()) != a.Kind {
		return nil, status.Errorf(codes.InvalidArgument, "artifact kind %s doesn't match the requested %s", info.GetKind(), a.Kind)
	}
	if info.GetDriver() != a.Driver {
		return nil, status.Errorf(codes.InvalidArgument, "artifact driver %q doesn't match the source device's driver %q", info.GetDriver(), a.Driver)
	}
	if h.GetSizeBytes() < 0 {
		return nil, status.Error(codes.InvalidArgument, "negative size_bytes")
	}
	if err := validateArtifactInfo(info); err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	limit, err := s.artifactLimit(ctx, a, true)
	if err != nil {
		return nil, status.Error(codes.Unavailable, "quota lookup failed")
	}
	if h.GetSizeBytes() > limit {
		return nil, status.Errorf(codes.ResourceExhausted, "artifact of %d bytes exceeds the limit of %d bytes (size limit or the owner's storage quota)", h.GetSizeBytes(), limit)
	}

	u := &Upload{s: s, a: a, info: info, limit: limit, declared: h.GetSizeBytes(), h: sha256.New(),
		result: make(chan putResult, 1), putDone: make(chan struct{}), done: make(chan struct{}), aborted: make(chan struct{})}
	// Latest wins: stop an older upload of the same artifact first.
	s.uploadsMu.Lock()
	old := s.uploads[id]
	s.uploads[id] = u
	s.uploadsMu.Unlock()
	if old != nil {
		old.supersede()
		<-old.putDone
	}
	pr, pw := io.Pipe()
	u.pw = pw
	pctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	u.cancel = cancel
	go func() {
		key, err := s.blobs.Put(pctx, id, pr)
		pr.CloseWithError(errors.New("storage stopped reading"))
		u.result <- putResult{key, err}
		close(u.putDone)
	}()
	s.store.UpdateArtifactProgress(ctx, id, store.ArtifactProgress{Message: "Uploading", TotalBytes: h.GetSizeBytes()})
	return u, nil
}

func (u *Upload) supersede() {
	select {
	case <-u.aborted:
	default:
		close(u.aborted)
	}
	u.pw.CloseWithError(errors.New("superseded by a newer upload"))
	u.cancel()
}

// Write adds a chunk.
func (u *Upload) Write(p []byte) error {
	select {
	case <-u.aborted:
		return status.Error(codes.Aborted, "superseded by a newer upload of the same artifact")
	default:
	}
	next := u.n + int64(len(p))
	if u.declared > 0 && next > u.declared {
		err := status.Error(codes.DataLoss, "more bytes than header.size_bytes")
		u.Abort(err)
		return err
	}
	if next > u.limit {
		err := status.Errorf(codes.ResourceExhausted, "artifact exceeds the limit of %d bytes (size limit or the owner's storage quota)", u.limit)
		u.Abort(err)
		return err
	}
	u.h.Write(p)
	if _, err := u.pw.Write(p); err != nil {
		u.Abort(err)
		select {
		case <-u.aborted:
			return status.Error(codes.Aborted, "superseded by a newer upload of the same artifact")
		default:
		}
		return status.Error(codes.Unavailable, "artifact storage failed")
	}
	u.n += int64(len(p))
	return nil
}

// ownsOwnKey reports whether an upload's storage key is unique to it, i.e.
// differs from the artifact's name that a newer upload would reuse.
func ownsOwnKey(name, key string) bool { return key != "" && key != name }

// Abort discards the upload.
func (u *Upload) Abort(err error) {
	if u.finished {
		return
	}
	u.finished = true
	u.pw.CloseWithError(err)
	u.cancel()
	<-u.result
	u.end()
}

func (u *Upload) end() {
	u.s.uploadsMu.Lock()
	if u.s.uploads[u.a.ID] == u {
		delete(u.s.uploads, u.a.ID)
	}
	u.s.uploadsMu.Unlock()
	close(u.done)
}

// Finish verifies the trailer and commits the artifact.
func (u *Upload) Finish(ctx context.Context, t *agentv1.UploadTrailer) (*agentv1.UploadResponse, error) {
	sum := hex.EncodeToString(u.h.Sum(nil))
	var bad error
	switch {
	case t.GetSizeBytes() != u.n:
		bad = status.Errorf(codes.DataLoss, "received %d bytes, trailer says %d", u.n, t.GetSizeBytes())
	case u.declared > 0 && u.declared != u.n:
		bad = status.Errorf(codes.DataLoss, "received %d bytes, header said %d", u.n, u.declared)
	case !strings.EqualFold(t.GetSha256(), sum):
		bad = status.Error(codes.DataLoss, "sha256 mismatch")
	case t.GetContentSizeBytes() < 0:
		bad = status.Error(codes.InvalidArgument, "negative content_size_bytes")
	}
	if bad != nil {
		u.Abort(bad)
		return nil, bad
	}
	u.finished = true
	u.pw.Close()
	res := <-u.result
	defer u.end()
	defer u.cancel()
	select {
	case <-u.aborted:
		if res.err == nil {
			// Superseded right at the end: the newer upload owns the object
			// now, if the key is the artifact's name (local, S3: overwritten).
			// Backends with a key of their own per upload (restic snapshots)
			// would keep this one forever.
			if ownsOwnKey(u.a.ID, res.key) {
				u.s.blobs.Delete(context.WithoutCancel(ctx), res.key)
			}
			return nil, status.Error(codes.Aborted, "superseded by a newer upload of the same artifact")
		}
	default:
	}
	if res.err != nil {
		u.s.log.Warn("artifact storage put", "artifact", u.a.ID, "err", res.err)
		return nil, status.Error(codes.Unavailable, "storing the artifact failed")
	}
	// Uploads of one owner may have started in parallel: check the quota
	// again against what has been finished meanwhile.
	if lim, err := u.s.artifactLimit(ctx, u.a, false); err != nil {
		u.s.blobs.Delete(context.WithoutCancel(ctx), res.key)
		return nil, status.Error(codes.Unavailable, "quota lookup failed")
	} else if u.n > lim {
		u.s.blobs.Delete(context.WithoutCancel(ctx), res.key)
		return nil, status.Errorf(codes.ResourceExhausted, "artifact of %d bytes exceeds the limit of %d bytes (size limit or the owner's storage quota)", u.n, lim)
	}
	info := u.info
	info.Kind = protoKind(u.a.Kind)
	raw, _ := protojson.MarshalOptions{UseProtoNames: true}.Marshal(info)
	ok, err := u.s.store.CompleteArtifact(ctx, u.a.ID, u.n, t.GetContentSizeBytes(), sum, raw, u.s.blobs.Backend(), res.key)
	if err != nil {
		return nil, status.Error(codes.Unavailable, "committing the artifact failed")
	}
	if !ok {
		// Deleted meanwhile, or completed by a parallel request.
		if a, err := u.s.store.GetArtifact(ctx, u.a.ID); err == nil && a.State == store.ArtifactReady {
			if a.StorageKey != res.key {
				u.s.blobs.Delete(context.WithoutCancel(ctx), res.key)
			}
			return nil, status.Error(codes.AlreadyExists, "artifact is already complete")
		}
		u.s.blobs.Delete(context.WithoutCancel(ctx), res.key)
		return nil, status.Error(codes.NotFound, "artifact was deleted")
	}
	u.s.log.Info("artifact stored", "artifact", u.a.ID, "purpose", u.a.Purpose, "bytes", u.n, "backend", u.s.blobs.Backend())
	if a, err := u.s.store.GetArtifact(ctx, u.a.ID); err == nil {
		u.s.onArtifactReady(context.WithoutCancel(ctx), a)
	}
	return &agentv1.UploadResponse{ArtifactId: u.a.ID, SizeBytes: u.n, Sha256: sum}, nil
}

// ---------------------------------------------------------------- download

// OpenDownload authenticates a download and opens the payload at the
// requested offset.
func (s *Service) OpenDownload(ctx context.Context, nodeID string, req *agentv1.DownloadRequest) (*agentv1.DownloadHeader, io.ReadCloser, error) {
	if s.blobs == nil {
		return nil, nil, status.Error(codes.FailedPrecondition, "artifact storage is not configured on this dashboard")
	}
	id := req.GetArtifactId()
	if _, err := uuid.Parse(id); err != nil {
		return nil, nil, status.Error(codes.InvalidArgument, "invalid artifact_id")
	}
	// The token comes first: an unknown artifact and a bad token answer the
	// same (UNAUTHENTICATED), so ids can't be probed. Tokens of deleted
	// artifacts are revoked, so NOT_FOUND is only seen with a valid token.
	if _, err := s.checkToken(ctx, nodeID, id, req.GetToken(), DirDownload); err != nil {
		return nil, nil, err
	}
	a, err := s.store.GetArtifact(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, status.Error(codes.NotFound, "artifact not found")
	} else if err != nil {
		return nil, nil, status.Error(codes.Unavailable, "artifact lookup failed")
	}
	if a.State != store.ArtifactReady {
		return nil, nil, status.Error(codes.FailedPrecondition, "artifact is not complete")
	}
	if req.GetOffset() < 0 || req.GetOffset() > a.SizeBytes {
		return nil, nil, status.Errorf(codes.OutOfRange, "offset %d outside of 0..%d", req.GetOffset(), a.SizeBytes)
	}
	rc, err := s.openArtifact(ctx, a, req.GetOffset())
	if err != nil {
		if errors.Is(err, artifactstore.ErrNotFound) {
			return nil, nil, status.Error(codes.NotFound, "artifact payload missing in storage")
		}
		s.log.Warn("artifact storage open", "artifact", id, "err", err)
		return nil, nil, status.Error(codes.Unavailable, "artifact storage unavailable")
	}
	info := parseInfo(a.Info)
	info.Kind = protoKind(a.Kind)
	return &agentv1.DownloadHeader{
		ArtifactId: id, Info: info, SizeBytes: a.SizeBytes, Sha256: a.SHA256,
		ContentSizeBytes: a.ContentSizeBytes, Offset: req.GetOffset(),
	}, rc, nil
}

func (s *Service) openArtifact(ctx context.Context, a *store.Artifact, offset int64) (io.ReadCloser, error) {
	if s.blobs == nil {
		return nil, errors.New("artifact storage not configured")
	}
	if a.StorageBackend != s.blobs.Backend() {
		return nil, fmt.Errorf("artifact is stored in the %s backend, but %s is configured", a.StorageBackend, s.blobs.Backend())
	}
	return s.blobs.Open(ctx, a.StorageKey, offset)
}

// ---------------------------------------------------------------- lifecycle

// deleteArtifact stops a running upload, removes the row (revoking its
// tokens) and deletes the payload.
func (s *Service) deleteArtifact(ctx context.Context, a *store.Artifact) error {
	s.uploadsMu.Lock()
	up := s.uploads[a.ID]
	s.uploadsMu.Unlock()
	if up != nil {
		up.supersede()
	}
	if err := s.store.DeleteArtifactRow(ctx, a.ID); err != nil {
		return err
	}
	if a.StorageKey != "" && s.blobs != nil && a.StorageBackend == s.blobs.Backend() {
		if err := s.blobs.Delete(context.WithoutCancel(ctx), a.StorageKey); err != nil {
			s.log.Warn("delete artifact payload", "artifact", a.ID, "err", err)
		}
	}
	s.log.Info("artifact deleted", "artifact", a.ID, "purpose", a.Purpose)
	return nil
}

// onArtifactReady runs when an upload was committed.
func (s *Service) onArtifactReady(ctx context.Context, a *store.Artifact) {
	for _, hook := range s.artifactHooks() {
		hook(ctx, a)
	}
	if a.SourceDeviceID != "" {
		if d, err := s.store.GetDevice(ctx, a.SourceDeviceID); err == nil {
			s.pushDevice(d)
			s.publishDevice(ctx, d)
		}
	}
}

// handleRejectedTokens issues fresh tokens for transfers the agent put on
// hold (DeviceStatus.token_rejected_artifacts) and pushes the spec. A
// transfer gets at most one new token per 30 s.
func (s *Service) handleRejectedTokens(ctx context.Context, deviceID, nodeID string, ids []string) bool {
	changed := false
	for _, id := range ids {
		if _, err := uuid.Parse(id); err != nil {
			continue
		}
		key := id + "/" + nodeID + "/" + deviceID
		s.uploadsMu.Lock()
		last, seen := s.reissued[key]
		if seen && time.Since(last) < 30*time.Second {
			s.uploadsMu.Unlock()
			continue
		}
		s.reissued[key] = time.Now()
		for k, t := range s.reissued {
			if time.Since(t) > time.Hour {
				delete(s.reissued, k)
			}
		}
		s.uploadsMu.Unlock()
		if err := s.store.RevokeArtifactTokens(ctx, id, nodeID, deviceID); err == nil {
			changed = true
		}
	}
	return changed
}

// RunArtifactMaintenance (every 30 s from Run) refreshes tokens that expire
// soon, purges old tokens and deletes off-node backups of deleted devices
// after the retention period.
func (s *Service) RunArtifactMaintenance(ctx context.Context) {
	pairs, err := s.store.DevicesWithExpiringTokens(ctx, time.Now().Add(s.tokenTTL()/4))
	if err != nil {
		s.log.Warn("expiring artifact tokens", "err", err)
	}
	for _, p := range pairs {
		s.refreshDeviceTokens(ctx, p[0], p[1])
	}
	if err := s.store.PurgeArtifactTokens(ctx, time.Now().Add(-24*time.Hour)); err != nil {
		s.log.Warn("purge artifact tokens", "err", err)
	}
	s.purgeOrphanedBackups(ctx)
	s.runMoves(ctx)
}

// refreshDeviceTokens rebuilds the device's spec for that node and sends it
// if new tokens were minted.
func (s *Service) refreshDeviceTokens(ctx context.Context, deviceID, nodeID string) {
	d, err := s.store.GetDevice(ctx, deviceID)
	if err != nil || d.Deleting {
		return
	}
	spec, minted, err := s.specForNode(ctx, d, nodeID)
	if err != nil || !minted || spec == nil {
		return
	}
	s.link.Send(nodeID, &agentv1.DashboardMessage{Msg: &agentv1.DashboardMessage_ApplyDevice{ApplyDevice: &agentv1.ApplyDevice{Device: spec}}})
}

func (s *Service) purgeOrphanedBackups(ctx context.Context) {
	st, err := s.store.GetSettings(ctx)
	if err != nil || st.OrphanBackupRetentionDays <= 0 {
		return
	}
	list, err := s.store.ListOrphanedBackupArtifacts(ctx, time.Now().AddDate(0, 0, -st.OrphanBackupRetentionDays))
	if err != nil {
		s.log.Warn("orphaned backups", "err", err)
		return
	}
	for _, a := range list {
		if err := s.deleteArtifact(ctx, a); err == nil {
			s.store.Audit(ctx, "", "backup.expire", a.ID, map[string]any{"device": a.SourceDeviceName})
		}
	}
}
