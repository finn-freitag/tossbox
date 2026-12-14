package artifactstore

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Restic stores every payload as one snapshot of a restic repository
// (deduplicated, encrypted; any restic backend such as a local path, sftp,
// S3 or rest-server). It shells out to the restic binary:
//
//	store   restic backup --stdin --stdin-filename <artifact id>
//	read    restic dump <snapshot> /<artifact id>
//	delete  restic forget --prune <snapshot>
//
// The storage key is "<snapshot id>:<artifact id>".
type Restic struct {
	bin  string
	env  []string
	mu   sync.Mutex // serializes forget --prune (needs an exclusive lock)
	wait time.Duration
}

var snapshotID = regexp.MustCompile(`^[0-9a-f]{8,64}$`)

// NewRestic checks the repository and initializes it if it doesn't exist yet.
func NewRestic(ctx context.Context, c Config) (*Restic, error) {
	if c.ResticRepository == "" && os.Getenv("RESTIC_REPOSITORY") == "" && os.Getenv("RESTIC_REPOSITORY_FILE") == "" {
		return nil, errors.New("restic artifact storage needs a repository (TOSSBOX_ARTIFACTS_RESTIC_REPOSITORY)")
	}
	if c.ResticPassword == "" && os.Getenv("RESTIC_PASSWORD") == "" && os.Getenv("RESTIC_PASSWORD_FILE") == "" && os.Getenv("RESTIC_PASSWORD_COMMAND") == "" {
		return nil, errors.New("restic artifact storage needs a password (TOSSBOX_ARTIFACTS_RESTIC_PASSWORD)")
	}
	bin := c.ResticBinary
	if bin == "" {
		bin = "restic"
	}
	path, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("restic binary: %w", err)
	}
	env := append(os.Environ(), c.ResticEnv...)
	if c.ResticRepository != "" {
		env = append(env, "RESTIC_REPOSITORY="+c.ResticRepository)
	}
	if c.ResticPassword != "" {
		env = append(env, "RESTIC_PASSWORD="+c.ResticPassword)
	}
	r := &Restic{bin: path, env: env, wait: 10 * time.Minute}
	// Exit code 10: the repository does not exist (restic >= 0.17).
	if _, err := r.run(ctx, nil, "cat", "config"); err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) || ee.ExitCode() != 10 {
			return nil, fmt.Errorf("restic repository: %w", err)
		}
		if _, err := r.run(ctx, nil, "init"); err != nil {
			return nil, fmt.Errorf("restic init: %w", err)
		}
	}
	return r, nil
}

// Backend implements Storage.
func (r *Restic) Backend() string { return "restic" }

func (r *Restic) command(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Env = r.env
	// SIGINT lets restic remove its lock and abort without writing a snapshot.
	cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
	cmd.WaitDelay = 30 * time.Second
	return cmd
}

// run executes restic and returns stdout; stderr goes into the error.
func (r *Restic) run(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := r.command(ctx, args...)
	cmd.Stdin = stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("restic %s: %w: %s", args[0], err, strings.TrimSpace(lastLine(errb.String())))
	}
	return out.Bytes(), nil
}

func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		return s[i+1:]
	}
	return s
}

func parseKey(key string) (snap, name string, err error) {
	snap, name, ok := strings.Cut(key, ":")
	if !ok || !snapshotID.MatchString(snap) || CheckName(name) != nil {
		return "", "", fmt.Errorf("invalid restic storage key %q", key)
	}
	return snap, name, nil
}

// Put implements Storage. stdin is fed by hand: if r fails, restic is
// interrupted while its stdin is still open, so it never sees EOF and
// never commits a (truncated) snapshot.
func (r *Restic) Put(ctx context.Context, name string, src io.Reader) (string, error) {
	if err := CheckName(name); err != nil {
		return "", err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := r.command(ctx, "backup", "--stdin", "--stdin-filename", name, "--host", "tossbox",
		"--tag", "tossbox", "--json", "--retry-lock", r.wait.String())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Start(); err != nil {
		return "", err
	}
	_, copyErr := io.Copy(stdin, src)
	if copyErr != nil {
		cancel() // interrupt first, then release stdin
		stdin.Close()
		cmd.Wait()
		return "", copyErr
	}
	stdin.Close()
	if err := cmd.Wait(); err != nil {
		return "", fmt.Errorf("restic backup: %w: %s", err, lastLine(errb.String()))
	}
	snap := ""
	sc := bufio.NewScanner(&out)
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var m struct {
			MessageType string `json:"message_type"`
			SnapshotID  string `json:"snapshot_id"`
		}
		if json.Unmarshal(sc.Bytes(), &m) == nil && m.MessageType == "summary" {
			snap = m.SnapshotID
		}
	}
	if !snapshotID.MatchString(snap) {
		return "", errors.New("restic backup: no snapshot id in the output")
	}
	return snap + ":" + name, nil
}

// Open implements Storage. restic dump has no ranges: the first offset
// bytes are read and discarded.
func (r *Restic) Open(ctx context.Context, key string, offset int64) (io.ReadCloser, error) {
	snap, name, err := parseKey(key)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	cmd := r.command(ctx, "dump", "--retry-lock", r.wait.String(), snap, "/"+name)
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		return nil, err
	}
	errb := &bytes.Buffer{}
	cmd.Stderr = errb
	if err := cmd.Start(); err != nil {
		cancel()
		return nil, err
	}
	rc := &resticReader{r: bufio.NewReaderSize(out, 1<<20), cmd: cmd, cancel: cancel, stderr: errb}
	// Make "snapshot not found" an error of Open, not of the first Read.
	if _, err := rc.r.Peek(1); err != nil {
		werr := rc.wait()
		cancel()
		if err == io.EOF && werr == nil {
			return rc0(), nil // empty object
		}
		if s := errb.String(); strings.Contains(s, "no matching ID found") || strings.Contains(s, "failed to find snapshot") {
			return nil, ErrNotFound
		}
		if werr != nil {
			return nil, werr
		}
		return nil, err
	}
	if err := skip(rc.r, offset); err != nil {
		rc.Close()
		return nil, err
	}
	return rc, nil
}

func rc0() io.ReadCloser { return io.NopCloser(strings.NewReader("")) }

type resticReader struct {
	r      *bufio.Reader
	cmd    *exec.Cmd
	cancel context.CancelFunc
	stderr *bytes.Buffer
	done   bool
	err    error
}

func (rr *resticReader) Read(p []byte) (int, error) {
	n, err := rr.r.Read(p)
	if err == io.EOF {
		// Report a failed dump (e.g. corrupt pack) instead of a short read.
		if werr := rr.wait(); werr != nil {
			return n, werr
		}
	}
	return n, err
}

func (rr *resticReader) wait() error {
	if !rr.done {
		rr.done = true
		if err := rr.cmd.Wait(); err != nil {
			rr.err = fmt.Errorf("restic dump: %w: %s", err, lastLine(rr.stderr.String()))
		}
	}
	return rr.err
}

// Close stops restic if the payload wasn't read to the end.
func (rr *resticReader) Close() error {
	if !rr.done {
		rr.cancel() // aborted on purpose: the exit status doesn't matter
		rr.wait()
		return nil
	}
	rr.cancel()
	return rr.err
}

// Delete implements Storage.
func (r *Restic) Delete(ctx context.Context, key string) error {
	snap, _, err := parseKey(key)
	if err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, err = r.run(ctx, nil, "forget", "--prune", "--retry-lock", r.wait.String(), snap)
	if err != nil && (strings.Contains(err.Error(), "no matching ID found") || strings.Contains(err.Error(), "failed to find snapshot")) {
		return nil
	}
	return err
}
