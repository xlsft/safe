package server

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/sys/unix"

	"github.com/xlsft/safe/config"
	repo "github.com/xlsft/safe/internal/repository"
	"github.com/xlsft/safe/internal/secret"
)

type request struct {
	Version          int
	Root             string
	Include, Exclude []string
}

func Read(ctx context.Context, in io.Reader, out io.Writer) error {
	return readTree(ctx, in, out, mounts)
}

func readTree(ctx context.Context, in io.Reader, out io.Writer, inventory func(string) (map[string]bool, error)) error {
	var req request
	b, e := secret.Read(in, 1<<20)
	if e != nil {
		return e
	}
	if json.Unmarshal(b, &req) != nil || req.Version != 1 || !filepath.IsAbs(req.Root) || filepath.Clean(req.Root) != req.Root {
		return errors.New("invalid capture request")
	}
	if _, e = out.Write([]byte("SAFE1")); e != nil {
		return e
	}
	v := config.Server{Root: req.Root, Include: req.Include, Exclude: req.Exclude}
	a := Access{Server: v, report: &mountReport{}}
	e = a.captureTree(ctx, func(v repo.Entry, r io.Reader) error {
		if a.report.Count > 0 && string(v.Path) == "." {
			return writeFrame(out, v, r, a.report)
		}
		return writeEntry(out, v, r)
	}, inventory)
	if e != nil {
		return e
	}
	return binary.Write(out, binary.BigEndian, uint32(0))
}
func receive(in io.Reader, sink Sink) error { return Receive(in, false, sink) }

// Receive reads a complete SAFE1 stream. Object keys are opaque, while file
// paths must stay relative to the root of the capture.
func Receive(in io.Reader, objects bool, sink Sink) error {
	return receiveStream(in, objects, "", sink)
}

// Embedding Entry keeps the SAFE1 encoding readable by older workers.
// The extra field never reaches the sink or the repository.
type streamEntry struct {
	repo.Entry
	SkippedMounts *mountReport `json:",omitempty"`
}

func receiveStream(in io.Reader, objects bool, source string, sink Sink) error {
	var magic [5]byte
	if _, e := io.ReadFull(in, magic[:]); e != nil || string(magic[:]) != "SAFE1" {
		return errors.New("invalid Safe stream")
	}
	for {
		var n uint32
		if e := binary.Read(in, binary.BigEndian, &n); e != nil {
			return fmt.Errorf("missing stream terminator: %w", e)
		}
		if n == 0 {
			var b [1]byte
			if m, e := in.Read(b[:]); m != 0 || e != io.EOF {
				return repo.ErrCorrupt
			}
			return nil
		}
		if n > repo.MaxEntryMetadata {
			return repo.ErrCorrupt
		}
		b := make([]byte, n)
		if _, e := io.ReadFull(in, b); e != nil {
			return e
		}
		var v streamEntry
		if json.Unmarshal(b, &v) != nil || v.Size < 0 || !objects && (!filepath.IsLocal(string(v.Path)) || filepath.Clean(string(v.Path)) != string(v.Path)) {
			return repo.ErrCorrupt
		}
		rd := &io.LimitedReader{R: in, N: v.Size}
		if source != "" && v.SkippedMounts != nil && string(v.Path) == "." && v.Kind == "dir" {
			v.SkippedMounts.log(source)
		}
		source = "" // Only the first frame can report skipped mounts.
		if e := sink(v.Entry, rd); e != nil {
			return e
		}
		if rd.N != 0 {
			return io.ErrUnexpectedEOF
		}
	}
}

type Access struct {
	Source   string
	report   *mountReport // SSH reader only
	Server   config.Server
	Resolve  secret.Resolver
	Dir      string
	Private  []os.FileInfo // Local-only exclusions, including hard links.
	HookLock *os.File
}

// ProbeIdentity validates an explicit SSH key without starting a client or opening a socket.
func (a Access) ProbeIdentity() error {
	_, err := a.keyring()
	return err
}

func (a Access) keyring() (agent.Agent, error) {
	if a.Server.Identity == (config.Secret{}) {
		return nil, nil
	}
	b, err := a.Resolve(a.Server.Identity)
	if err != nil {
		return nil, err
	}
	private, err := ssh.ParseRawPrivateKey(b)
	if err != nil {
		return nil, errors.New("invalid SSH identity")
	}
	ring := agent.NewKeyring()
	return ring, ring.Add(agent.AddedKey{PrivateKey: private})
}

func (a Access) ssh(ctx context.Context, cmd string, stdin io.Reader, consume func(io.Reader) error) error {
	v := a.Server
	args := []string{"-T", "-oBatchMode=yes", "-oStrictHostKeyChecking=yes", "-oForwardAgent=no", "-oClearAllForwardings=yes", "-oConnectTimeout=15", "-oUpdateHostKeys=no"}
	if v.Port != 0 {
		args = append(args, "-p", fmt.Sprint(v.Port))
	}
	if v.User != "" {
		args = append(args, "-l", v.User)
	}
	proc := exec.CommandContext(ctx, "ssh")
	keyring, e := a.keyring()
	if e != nil {
		return e
	}
	if keyring != nil {
		// Reserve space for MkdirTemp's random suffix and the socket name.
		// Keep the socket in a private 0700 directory even for long state paths.
		base := a.Dir
		if len(filepath.Join(base, "agent-4294967295", "s")) >= len(unix.RawSockaddrUnix{}.Path) {
			base = "/tmp"
		}
		dir, e := os.MkdirTemp(base, "agent-")
		if e != nil {
			return e
		}
		defer os.Remove(dir)
		sock := filepath.Join(dir, "s")
		l, e := net.Listen("unix", sock)
		if e != nil {
			return e
		}
		defer l.Close()
		child, stop := context.WithCancel(ctx)
		defer stop()
		go func() {
			for {
				conn, e := l.Accept()
				if e != nil {
					return
				}
				go func() {
					defer conn.Close()
					release := context.AfterFunc(child, func() { conn.Close() })
					defer release()
					_ = agent.ServeAgent(keyring, conn)
				}()
			}
		}()
		// Keep paths out of OpenSSH's option parser and bypass any configured agent.
		proc.Env = append(proc.Environ(), "SSH_AUTH_SOCK="+sock)
		args = append(args, "-oIdentityFile=none", "-oIdentityAgent=SSH_AUTH_SOCK", "-oIdentitiesOnly=no")
	}
	proc.Args = append(append(proc.Args, args...), "--", v.Host, cmd)
	proc.Stdin = stdin
	rd, e := proc.StdoutPipe()
	if e != nil {
		return e
	}
	if e = proc.Start(); e != nil {
		return e
	}
	e = consume(rd)
	if e != nil {
		_ = proc.Process.Kill()
	}
	end := proc.Wait()
	if e != nil {
		return e
	}
	return end
}
func (a Access) Capture(ctx context.Context, sink Sink) error {
	v := a.Server
	if v.Local {
		return a.captureTree(ctx, sink, mounts)
	}
	b, e := json.Marshal(request{1, v.Root, v.Include, v.Exclude})
	if e != nil {
		return e
	}
	return a.ssh(ctx, "safe read", bytes.NewReader(b), func(r io.Reader) error {
		return a.receiveTree(r, sink)
	})
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func (a Access) runSSH(ctx context.Context, command string) error {
	return a.ssh(ctx, command, nil, func(rd io.Reader) error {
		_, err := io.Copy(io.Discard, rd)
		return err
	})
}

// ProbeHooks checks both executable paths before preparation can change the host.
func (a Access) ProbeHooks(ctx context.Context) error {
	var checks []string
	for _, args := range [][]string{a.Server.Hooks.Before, a.Server.Hooks.After} {
		if len(args) == 0 {
			continue
		}
		if !filepath.IsAbs(args[0]) {
			return errors.New("hook requires absolute path")
		}
		if a.Server.Local {
			if _, err := exec.LookPath(args[0]); err != nil {
				return fmt.Errorf("local hook preflight: %w", err)
			}
			continue
		}
		path := shellQuote(args[0])
		checks = append(checks, "test -f "+path, "test -x "+path)
	}
	if len(checks) > 0 {
		if err := a.runSSH(ctx, strings.Join(checks, " && ")); err != nil {
			return fmt.Errorf("SSH hook preflight: %w", err)
		}
	}
	return nil
}

func (a Access) Hook(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return nil
	}
	if !filepath.IsAbs(args[0]) {
		return errors.New("hook requires absolute path")
	}
	if a.Server.Local {
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Env = []string{"PATH=/usr/bin:/bin:/usr/sbin:/sbin"}
		// Inherit the lock before exec so a crash of the coordinator cannot
		// expose a running hook to concurrent cleanup, even before Wait.
		if a.HookLock != nil {
			cmd.ExtraFiles = []*os.File{a.HookLock}
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return unix.Kill(-cmd.Process.Pid, unix.SIGKILL) }
		if err := cmd.Start(); err != nil {
			return err
		}
		err := cmd.Wait()
		// A shell may exit before its children, including during cancellation.
		// Give the group a bounded time to drain even if ctx has expired.
		end := time.Now().Add(time.Second)
		for HookGroupActive(cmd.Process.Pid) {
			if time.Now().After(end) {
				return errors.Join(err, &PendingHook{Group: cmd.Process.Pid})
			}
			time.Sleep(10 * time.Millisecond)
		}
		return err
	}
	var quoted []string
	for _, s := range args {
		quoted = append(quoted, shellQuote(s))
	}
	return a.runSSH(ctx, strings.Join(quoted, " "))
}

// PendingHook prevents cleanup from racing a local hook's remaining children.
type PendingHook struct{ Group int }

func (e *PendingHook) Error() string {
	return fmt.Sprintf("local hook process group %d may still be running", e.Group)
}

// HookGroupActive probes the group without signaling processes on a later
// retry, when its numeric ID could have been reused.
func HookGroupActive(group int) bool {
	return groupActive(group, os.Getpid() == 1)
}

func groupActive(group int, reap bool) bool {
	for !errors.Is(unix.Kill(-group, 0), unix.ESRCH) {
		// As container init we inherit orphaned descendants. Reap only
		// children from this group and only after the leader has exited.
		if !reap {
			return true
		}
		if pid, _ := unix.Wait4(-group, nil, unix.WNOHANG, nil); pid <= 0 {
			return true
		}
	}
	return false
}

func writeEntry(out io.Writer, v repo.Entry, r io.Reader) error { return WriteEntry(out, v, r) }

// WriteEntry emits a single bounded metadata frame and its payload.
func WriteEntry(out io.Writer, v repo.Entry, r io.Reader) error {
	return writeFrame(out, v, r, nil)
}

func writeFrame(out io.Writer, v repo.Entry, r io.Reader, report *mountReport) error {
	b, e := json.Marshal(streamEntry{v, report})
	if report != nil && len(b) > repo.MaxEntryMetadata {
		// A diagnostic must never push a valid entry beyond the frame limit.
		return WriteEntry(out, v, r)
	}
	if e != nil {
		return e
	}
	if len(b) > repo.MaxEntryMetadata {
		return fmt.Errorf("metadata for %q exceeds %d bytes", v.Path, repo.MaxEntryMetadata)
	}
	if e = binary.Write(out, binary.BigEndian, uint32(len(b))); e != nil {
		return e
	}
	if _, e = out.Write(b); e != nil {
		return e
	}
	if v.Size > 0 {
		_, e = io.CopyN(out, r, v.Size)
	}
	return e
}
