package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/d0ugal/graith/internal/config"
	"github.com/d0ugal/graith/internal/dependencyhealth"
	"github.com/d0ugal/graith/internal/protocol"
	grpty "github.com/d0ugal/graith/internal/pty"
	"github.com/d0ugal/graith/internal/version"
)

// testHarness wraps a client connection to HandleConnection for testing.
type testHarness struct {
	sm         *SessionManager
	conn       net.Conn
	serverConn net.Conn
	reader     *protocol.FrameReader
	writer     *protocol.FrameWriter
	cancel     context.CancelFunc
	done       chan struct{}
}

func newTestHarness(t *testing.T) *testHarness {
	t.Helper()
	tmpDir := t.TempDir()
	cfg := config.Default()
	paths := config.Paths{
		StateFile:  filepath.Join(tmpDir, "state.json"),
		LogDir:     filepath.Join(tmpDir, "logs"),
		DataDir:    filepath.Join(tmpDir, "data"),
		MessagesDB: filepath.Join(tmpDir, "messages.db"),
	}
	_ = os.MkdirAll(paths.LogDir, 0o700)
	_ = os.MkdirAll(paths.DataDir, 0o700)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sm := NewSessionManager(cfg, paths, log)
	sm.upgradeCh = make(chan *upgradeRequest, 1)

	msgStore, err := NewMsgStore(paths.MessagesDB)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = msgStore.Close() })

	sm.messages = msgStore

	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())

	h := &testHarness{
		sm:         sm,
		conn:       clientConn,
		serverConn: serverConn,
		reader:     protocol.NewFrameReader(clientConn),
		writer:     protocol.NewFrameWriter(clientConn),
		cancel:     cancel,
		done:       make(chan struct{}),
	}

	go func() {
		defer close(h.done)

		HandleConnection(ctx, serverConn, ConnOrigin{}, sm, log)
	}()

	t.Cleanup(func() {
		cancel()

		_ = clientConn.Close()
		_ = serverConn.Close()

		<-h.done
	})

	return h
}

func (h *testHarness) sendControl(t *testing.T, msgType string, payload any) {
	t.Helper()

	data, err := protocol.EncodeControl(msgType, payload)
	if err != nil {
		t.Fatal(err)
	}

	if err := h.writer.WriteFrame(protocol.ChannelControl, data); err != nil {
		t.Fatal(err)
	}
}

func (h *testHarness) readControlMsg(t *testing.T) protocol.Envelope {
	t.Helper()

	for {
		frame, err := h.reader.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}

		if frame.Channel == protocol.ChannelControl {
			env, err := protocol.DecodeControl(frame.Payload)
			if err != nil {
				t.Fatal(err)
			}

			return env
		}
	}
}

func (h *testHarness) readControlMsgTimeout(t *testing.T, timeout time.Duration) (protocol.Envelope, bool) {
	t.Helper()

	type result struct {
		env protocol.Envelope
		err error
	}

	ch := make(chan result, 1)

	go func() {
		for {
			frame, err := h.reader.ReadFrame()
			if err != nil {
				ch <- result{err: err}
				return
			}

			if frame.Channel == protocol.ChannelControl {
				env, err := protocol.DecodeControl(frame.Payload)
				ch <- result{env: env, err: err}

				return
			}
		}
	}()

	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatal(r.err)
		}

		return r.env, true
	case <-time.After(timeout):
		return protocol.Envelope{}, false
	}
}

// addFakeSession adds a session to state and creates a PTY running `sleep`.
func (h *testHarness) addPTYSession(t *testing.T, id, name string) {
	t.Helper()

	logPath := filepath.Join(h.sm.paths.LogDir, id+".log")

	sess, err := newDaemonPTYSession(t, grpty.SessionOpts{
		ID:      id,
		Command: "sleep",
		Args:    []string{"300"},
		Dir:     t.TempDir(),
		Rows:    24,
		Cols:    80,
		LogPath: logPath,
	})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		h.cancel()
		_ = h.conn.Close()
		_ = h.serverConn.Close()
		_ = sess.Kill()
		<-sess.Done()
		sess.Close()
	})

	h.sm.mu.Lock()
	h.sm.state.Sessions[id] = &SessionState{
		ID:        id,
		Name:      name,
		Agent:     "claude",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions[id] = sess
	h.sm.mu.Unlock()
}

func mustTestScrollback(t *testing.T) *grpty.Scrollback {
	t.Helper()

	sb, err := grpty.NewScrollback(filepath.Join(t.TempDir(), "scrollback.log"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = sb.Close() })

	return sb
}

type emptySnapshotAttachDriver struct {
	mu         sync.Mutex
	done       chan struct{}
	scrollback *grpty.Scrollback
	createdAt  time.Time
	writers    []io.Writer
	snapshot   grpty.ScreenCapture
}

func (d *emptySnapshotAttachDriver) ProcessPID() int { return 0 }
func (d *emptySnapshotAttachDriver) Pgid() int       { return 0 }
func (d *emptySnapshotAttachDriver) Done() <-chan struct{} {
	if d.done == nil {
		d.done = make(chan struct{})
	}

	return d.done
}
func (d *emptySnapshotAttachDriver) Exited() bool               { return false }
func (d *emptySnapshotAttachDriver) ExitCode() int              { return 0 }
func (d *emptySnapshotAttachDriver) ExitSignal() syscall.Signal { return 0 }
func (d *emptySnapshotAttachDriver) PeakRSSBytes() int64        { return 0 }
func (d *emptySnapshotAttachDriver) RecentlyAdopted(time.Duration) bool {
	return false
}
func (d *emptySnapshotAttachDriver) BytesRead() int64 { return 0 }
func (d *emptySnapshotAttachDriver) WasAdopted() bool { return false }
func (d *emptySnapshotAttachDriver) CreatedAt() time.Time {
	if d.createdAt.IsZero() {
		return time.Now()
	}

	return d.createdAt
}
func (d *emptySnapshotAttachDriver) Kill() error      { return nil }
func (d *emptySnapshotAttachDriver) ForceKill() error { return nil }
func (d *emptySnapshotAttachDriver) Close()           {}
func (d *emptySnapshotAttachDriver) WriteInput([]byte) error {
	return nil
}
func (d *emptySnapshotAttachDriver) WriteInputAndSubmit([]byte) error {
	return nil
}
func (d *emptySnapshotAttachDriver) Interrupt(int, time.Duration) error {
	return nil
}
func (d *emptySnapshotAttachDriver) Attach(w io.Writer) {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.writers = append(d.writers, w)
}
func (d *emptySnapshotAttachDriver) Detach() {
	d.mu.Lock()
	defer d.mu.Unlock()

	d.writers = nil
}
func (d *emptySnapshotAttachDriver) DetachWriter(w io.Writer) {
	d.mu.Lock()
	defer d.mu.Unlock()

	for i, candidate := range d.writers {
		if candidate == w {
			d.writers = append(d.writers[:i], d.writers[i+1:]...)

			return
		}
	}
}
func (d *emptySnapshotAttachDriver) ScreenPreview() string { return "" }
func (d *emptySnapshotAttachDriver) ScreenSnapshot() grpty.ScreenCapture {
	return d.snapshot
}
func (d *emptySnapshotAttachDriver) ScrollbackFile() *grpty.Scrollback {
	return d.scrollback
}
func (d *emptySnapshotAttachDriver) LastOutputAt() time.Time {
	return time.Time{}
}
func (d *emptySnapshotAttachDriver) AttachWithScreenSnapshot(w io.Writer) grpty.ScreenCapture {
	d.Attach(w)

	return d.snapshot
}
func (d *emptySnapshotAttachDriver) writerCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()

	return len(d.writers)
}

type rawOnlyAttachDriver struct {
	*emptySnapshotAttachDriver
}

func (*rawOnlyAttachDriver) AttachWithScreenSnapshot(io.Writer) {}

func waitForDriverWriterCount(t *testing.T, driver *emptySnapshotAttachDriver, want int) {
	t.Helper()

	deadline := time.After(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)

	defer ticker.Stop()

	for {
		if got := driver.writerCount(); got == want {
			return
		}

		select {
		case <-deadline:
			t.Fatalf("writer count = %d, want %d", driver.writerCount(), want)
		case <-ticker.C:
		}
	}
}

type deltaSnapshotDriver struct {
	emptySnapshotAttachDriver

	full          grpty.ScreenCapture
	delta         grpty.ScreenCapture
	lastDeltaFrom uint64
}

func (d *deltaSnapshotDriver) ScreenSnapshot() grpty.ScreenCapture {
	return d.full
}

func (d *deltaSnapshotDriver) ScreenSnapshotDelta(deltaFrom uint64) grpty.ScreenCapture {
	d.lastDeltaFrom = deltaFrom

	return d.delta
}

type fullSnapshotDriver struct {
	emptySnapshotAttachDriver

	full grpty.ScreenCapture
}

func (d *fullSnapshotDriver) ScreenSnapshot() grpty.ScreenCapture {
	return d.full
}

type resizeRecordingAttachDriver struct {
	emptySnapshotAttachDriver

	resizeCalls int
}

func (d *resizeRecordingAttachDriver) Fd() uintptr { return 0 }

func (d *resizeRecordingAttachDriver) Resize(uint16, uint16) error {
	d.resizeCalls++

	return nil
}

func (d *resizeRecordingAttachDriver) Poke() {}

func (d *resizeRecordingAttachDriver) NotifyUserInput() {}

func (d *resizeRecordingAttachDriver) WaitForUserIdle(time.Duration, time.Duration) bool {
	return true
}

func (d *emptySnapshotAttachDriver) attachedWriters() []io.Writer {
	d.mu.Lock()
	defer d.mu.Unlock()

	return append([]io.Writer(nil), d.writers...)
}

func TestHandshake(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "handshake", protocol.HandshakeMsg{
		Version:      "3.0",
		ClientID:     "test-client",
		TerminalSize: [2]uint16{120, 40},
		Cwd:          "/tmp",
	})

	env := h.expectType(t, "handshake_ok")

	var ok protocol.HandshakeOkMsg

	_ = protocol.DecodePayload(env, &ok)

	if ok.Version != protocol.Version {
		t.Errorf("version = %q, want %q", ok.Version, protocol.Version)
	}
}

func TestHandshakeTokenlessLocalAllowedWithHumanToken(t *testing.T) {
	h := newTestHarness(t)

	// A served daemon always has a human token. A tokenless LOCAL handshake must
	// still get handshake_ok: the handshake is protocol negotiation and confers
	// no authority (auth is enforced per-operation below). The fail-closed gate
	// used to reject it with a generic "error" frame, which wedged EnsureDaemon's
	// tokenless liveness probe and broke every CLI command except `gr doctor`
	// (v0.67.1 regression).
	h.sm.mu.Lock()
	h.sm.humanToken = "human-canny"
	h.sm.mu.Unlock()

	h.sendControl(t, "handshake", protocol.HandshakeMsg{
		Version:      protocol.Version,
		ClientID:     "braw-probe",
		TerminalSize: [2]uint16{80, 24},
		Cwd:          "/tmp",
	})

	env := h.expectType(t, "handshake_ok")

	var ok protocol.HandshakeOkMsg

	_ = protocol.DecodePayload(env, &ok)

	if ok.Version != protocol.Version {
		t.Errorf("version = %q, want %q", ok.Version, protocol.Version)
	}
}

func TestTokenlessLocalOpStillRejectedWithHumanToken(t *testing.T) {
	h := newTestHarness(t)

	// The handshake exemption must be surgical: every non-handshake message still
	// runs the fail-closed auth gate, so a tokenless privileged op is rejected
	// with an "error" even though the handshake itself is allowed through.
	h.sm.mu.Lock()
	h.sm.humanToken = "human-canny"
	h.sm.mu.Unlock()

	h.sendControl(t, "list", struct{}{})

	env := h.expectType(t, "error")

	var errMsg protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &errMsg)

	if !strings.Contains(errMsg.Message, "invalid token") {
		t.Errorf("error message = %q, want it to mention invalid token", errMsg.Message)
	}
}

func TestHandshakeVersionMismatch(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "handshake", protocol.HandshakeMsg{
		Version:      "999.0",
		ClientID:     "test-client",
		TerminalSize: [2]uint16{80, 24},
		Cwd:          "/tmp",
	})

	env := h.expectType(t, "handshake_err")

	var errMsg protocol.HandshakeErrMsg
	if err := protocol.DecodePayload(env, &errMsg); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(errMsg.Reason, "protocol version mismatch") {
		t.Errorf("reason = %q, want it to mention protocol version mismatch", errMsg.Reason)
	}

	if !strings.Contains(errMsg.Reason, "999.0") || !strings.Contains(errMsg.Reason, protocol.Version) {
		t.Errorf("reason = %q, want it to mention both versions", errMsg.Reason)
	}

	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return after version mismatch")
	}
}

func TestHandshakeCompatibleMinorVersion(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "handshake", protocol.HandshakeMsg{
		Version:      "3.99",
		ClientID:     "test-client",
		TerminalSize: [2]uint16{80, 24},
		Cwd:          "/tmp",
	})

	h.expectType(t, "handshake_ok")
}

func TestHandshakeInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"handshake","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestMalformedControlMessage(t *testing.T) {
	h := newTestHarness(t)

	_ = h.writer.WriteFrame(protocol.ChannelControl, []byte(`{not valid json`))

	env := h.expectType(t, "error")

	var errMsg protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &errMsg)

	if errMsg.Message != "malformed message" {
		t.Errorf("error message = %q", errMsg.Message)
	}
}

func TestListSessions(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["braw1"] = &SessionState{
		ID: "braw1", Name: "bonnie-lass", Status: StatusRunning,
		Agent: "claude", CreatedAt: time.Now().UTC(),
	}
	h.sm.state.Sessions["canny1"] = &SessionState{
		ID: "canny1", Name: "canny-lad", Status: StatusStopped,
		Agent: "codex", CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	h.sendControl(t, "list", struct{}{})

	env := h.expectType(t, "session_list")

	var list protocol.SessionListMsg

	_ = protocol.DecodePayload(env, &list)

	if len(list.Sessions) != 2 {
		t.Errorf("expected 2 sessions, got %d", len(list.Sessions))
	}
}

func TestListSessionsEmpty(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "list", struct{}{})

	env := h.expectType(t, "session_list")

	var list protocol.SessionListMsg

	_ = protocol.DecodePayload(env, &list)

	if len(list.Sessions) != 0 {
		t.Errorf("expected 0 sessions, got %d", len(list.Sessions))
	}
}

func TestDeleteSession(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "fash1", "fash-away")

	h.sendControl(t, "delete", protocol.DeleteMsg{SessionID: "fash1"})

	h.expectType(t, "deleted")
}

func TestDeleteSessionNotFound(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "delete", protocol.DeleteMsg{SessionID: "haar-mist"})

	h.expectType(t, "error")
}

func TestDeleteInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"delete","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestStopSession(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "bide1", "bide-still")

	h.sendControl(t, "stop", protocol.StopMsg{SessionID: "bide1"})

	h.expectType(t, "stopped")
}

func TestStopSessionNotFound(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "stop", protocol.StopMsg{SessionID: "haar-mist"})

	h.expectType(t, "error")
}

func TestStopInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"stop","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestUpdateSessionName(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["auld1"] = &SessionState{
		ID: "auld1", Name: "auld-kirk", Status: StatusRunning,
		Agent: "claude", CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	newName := "bonnie-kirk"
	h.sendControl(t, "update", protocol.UpdateMsg{SessionID: "auld1", Name: &newName})

	h.expectType(t, "updated")

	h.sm.mu.RLock()
	name := h.sm.state.Sessions["auld1"].Name
	h.sm.mu.RUnlock()

	if name != "bonnie-kirk" {
		t.Errorf("name = %q, want %q", name, "bonnie-kirk")
	}
}

func TestUpdateSessionNotFound(t *testing.T) {
	h := newTestHarness(t)

	newName := "x"
	h.sendControl(t, "update", protocol.UpdateMsg{SessionID: "haar", Name: &newName})

	h.expectType(t, "error")
}

func TestUpdateSessionLabels(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["braw-label"] = &SessionState{
		ID: "braw-label", Name: "braw", Status: StatusRunning,
		Agent: "claude", CreatedAt: time.Now().UTC(), Labels: []string{"Urgent", "release"},
	}
	h.sm.mu.Unlock()

	h.sendControl(t, "update", protocol.UpdateMsg{
		SessionID: "braw-label", AddLabels: []string{"urgent", "customer:Brae"}, RemoveLabels: []string{"RELEASE"},
	})

	env := h.expectType(t, "updated")

	var result protocol.UpdateResultMsg
	if err := protocol.DecodePayload(env, &result); err != nil {
		t.Fatal(err)
	}

	want := []string{"Urgent", "customer:Brae"}
	if !reflect.DeepEqual(result.Labels, want) {
		t.Fatalf("updated labels = %#v, want %#v", result.Labels, want)
	}
}

func TestSessionInfoJSONAlwaysIncludesCompleteLabelsArray(t *testing.T) {
	state := SessionState{ID: "canny-id", Name: "canny", Status: StatusStopped}

	info := toSessionInfo(state, config.Default(), nil)
	if info.Labels == nil {
		t.Fatal("unlabelled SessionInfo has nil labels, want explicit empty array")
	}

	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(data, []byte(`"labels":[]`)) {
		t.Fatalf("SessionInfo JSON omits complete empty labels: %s", data)
	}
}

func TestUpdateInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"update","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestResumeInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"resume","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestResumeSessionNotFound(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "resume", protocol.ResumeMsg{SessionID: "haar"})

	h.expectType(t, "error")
}

func TestCreateInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"create","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestResizeWhileAttached(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-rsz", "braw-resize")

	// Handshake + attach
	h.sendControl(t, "handshake", protocol.HandshakeMsg{
		Version: "3.0", ClientID: "c1",
		TerminalSize: [2]uint16{80, 24}, Cwd: "/tmp",
	})
	h.readControlMsg(t) // handshake_ok

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "braw-rsz"})

	h.expectType(t, "attached")

	h.sendControl(t, "resize", protocol.ResizeMsg{Cols: 200, Rows: 50})

	// Resize doesn't send a response, so we verify by sending another command
	// and confirming the handler is still alive.
	h.sendControl(t, "list", struct{}{})

	h.expectType(t, "session_list")
}

func TestResizeWithoutAttach(t *testing.T) {
	h := newTestHarness(t)

	// Resize with nothing attached should be silently ignored
	h.sendControl(t, "resize", protocol.ResizeMsg{Cols: 120, Rows: 40})

	// Confirm handler is still alive
	h.sendControl(t, "list", struct{}{})

	h.expectType(t, "session_list")
}

func TestAttachAndDetach(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-att", "bonnie-attach")

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "braw-att"})

	h.expectType(t, "attached")

	h.sendControl(t, "detach", struct{}{})

	env := h.expectType(t, "detached")

	var detached protocol.DetachedMsg

	_ = protocol.DecodePayload(env, &detached)

	if detached.Reason != "user" {
		t.Errorf("reason = %q, want %q", detached.Reason, "user")
	}
}

func TestTerminalOwnedAttachSendsSeed(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-term", "bonnie-term")

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "braw-term", TerminalOwned: true})

	frame, err := h.reader.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}

	if frame.Channel != protocol.ChannelControl {
		t.Fatalf("first frame channel = %d, want control seed", frame.Channel)
	}

	env, err := protocol.DecodeControl(frame.Payload)
	if err != nil {
		t.Fatal(err)
	}

	if env.Type != "terminal_owned_attached" {
		t.Fatalf("response type = %q, want terminal_owned_attached", env.Type)
	}

	var seed protocol.TerminalOwnedAttachSeedMsg
	if err := protocol.DecodePayload(env, &seed); err != nil {
		t.Fatal(err)
	}

	if seed.Session.ID != "braw-term" {
		t.Fatalf("seed session = %+v, want braw-term", seed.Session)
	}

	if seed.Snapshot.SessionID != "braw-term" || seed.Snapshot.Cols != 80 || seed.Snapshot.Rows != 24 {
		t.Fatalf("seed snapshot = %+v, want braw-term 80x24", seed.Snapshot)
	}

	if seed.Snapshot.InputModes == nil || seed.Snapshot.InputModes.MouseTracking != protocol.TerminalMouseTrackingNone {
		t.Fatalf("seed input modes = %+v, want default mouse tracking", seed.Snapshot.InputModes)
	}
}

func TestTerminalOwnedAttachSeedIncludesTerminalHistory(t *testing.T) {
	h := newTestHarness(t)

	driver := &emptySnapshotAttachDriver{
		done:       make(chan struct{}),
		createdAt:  time.Now().UTC(),
		scrollback: mustTestScrollback(t),
		snapshot: grpty.ScreenCapture{
			Frame:         "current bothy",
			Cols:          12,
			Rows:          3,
			CursorVisible: true,
			History: grpty.TerminalHistory{
				MaxLines:     17,
				ActiveScreen: grpty.TerminalScreenPrimary,
				Lines: []grpty.TerminalHistoryLine{
					{
						Frame:            "\x1b[31mbraw history\x1b[0m",
						Width:            12,
						Wrapped:          true,
						WrapContinuation: false,
					},
					{
						Frame:            "canny continuation\x1b[0m",
						Width:            12,
						WrapContinuation: true,
					},
				},
			},
		},
	}

	h.sm.mu.Lock()
	h.sm.state.Sessions["hist-term"] = &SessionState{
		ID:        "hist-term",
		Name:      "hist-term",
		Agent:     "claude",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["hist-term"] = driver
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "hist-term", TerminalOwned: true})

	env := h.expectType(t, "terminal_owned_attached")

	var seed protocol.TerminalOwnedAttachSeedMsg
	if err := protocol.DecodePayload(env, &seed); err != nil {
		t.Fatal(err)
	}

	if got := seed.History.ActiveScreen; got != grpty.TerminalScreenPrimary {
		t.Fatalf("history active screen = %q, want primary", got)
	}

	if seed.History.MaxLines != 17 || len(seed.History.Lines) != 2 {
		t.Fatalf("history = %+v, want two bounded lines", seed.History)
	}

	if !strings.Contains(seed.History.Lines[0].Frame, "braw history") || !seed.History.Lines[0].Wrapped {
		t.Fatalf("first history line = %+v, want wrapped braw history", seed.History.Lines[0])
	}

	if !seed.History.Lines[1].WrapContinuation {
		t.Fatalf("second history line = %+v, want wrap continuation", seed.History.Lines[1])
	}

	for _, line := range seed.History.Lines {
		if strings.Contains(line.Frame, "READ-ONLY") || strings.Contains(line.Frame, "hist-term") {
			t.Fatalf("history line includes Graith chrome: %+v", line)
		}
	}
}

func TestTerminalOwnedAttachSeedHistoryTrimKeepsControlPayloadBounded(t *testing.T) {
	const lineCount = 8

	seed := protocol.TerminalOwnedAttachSeedMsg{
		Session: protocol.SessionInfo{ID: "trim-exp", Name: "trim-exp"},
		Snapshot: protocol.ScreenSnapshotResponseMsg{
			SessionID:     "trim-exp",
			Frame:         "current bothy",
			Cols:          12,
			Rows:          3,
			CursorVisible: true,
		},
		History: protocol.TerminalHistoryMsg{
			MaxLines:     lineCount,
			ActiveScreen: grpty.TerminalScreenPrimary,
			Lines:        make([]protocol.TerminalHistoryLineMsg, lineCount),
		},
	}
	for i := range seed.History.Lines {
		seed.History.Lines[i] = protocol.TerminalHistoryLineMsg{
			Frame: strings.Repeat("braw", 175*1024),
			Width: 12,
		}
	}

	trimTerminalOwnedAttachSeedHistory(&seed)

	data, err := protocol.EncodeControl("terminal_owned_attached", seed)
	if err != nil {
		t.Fatal(err)
	}

	if len(data) > protocol.MaxPayload {
		t.Fatalf("encoded seed payload = %d bytes, want at most %d", len(data), protocol.MaxPayload)
	}

	if got := len(seed.History.Lines); got == 0 || got >= lineCount {
		t.Fatalf("history lines after trim = %d, want some but fewer than %d", got, lineCount)
	}

	if !seed.History.Truncated {
		t.Fatal("trimmed history did not set truncated")
	}
}

func TestTerminalOwnedAttachFailsWhenSnapshotEmpty(t *testing.T) {
	h := newTestHarness(t)

	sb, err := grpty.NewScrollback(filepath.Join(t.TempDir(), "empty-term.log"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := sb.Write([]byte("tail-braw\n")); err != nil {
		t.Fatal(err)
	}

	driver := &emptySnapshotAttachDriver{
		done:       make(chan struct{}),
		scrollback: sb,
		createdAt:  time.Now().UTC(),
	}

	h.sm.mu.Lock()
	h.sm.state.Sessions["empty-term"] = &SessionState{
		ID:        "empty-term",
		Name:      "empty-term",
		Agent:     "claude",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["empty-term"] = driver
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "empty-term", TerminalOwned: true})

	env := h.expectType(t, "error")

	var errMsg protocol.ErrorMsg
	if err := protocol.DecodePayload(env, &errMsg); err != nil {
		t.Fatal(err)
	}

	if errMsg.Message != protocol.TerminalOwnedAttachSeedNotReadyMessage {
		t.Fatalf("error = %q, want seed-not-ready message", errMsg.Message)
	}

	waitForDriverWriterCount(t, driver, 0)
}

func TestTerminalOwnedAttachFailsWhenAtomicOutputUnsupported(t *testing.T) {
	h := newTestHarness(t)

	sb, err := grpty.NewScrollback(filepath.Join(t.TempDir(), "raw-only-term.log"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := sb.Write([]byte("tail-canny\n")); err != nil {
		t.Fatal(err)
	}

	driver := &rawOnlyAttachDriver{emptySnapshotAttachDriver: &emptySnapshotAttachDriver{
		done:       make(chan struct{}),
		scrollback: sb,
		createdAt:  time.Now().UTC(),
	}}
	if _, ok := any(driver).(atomicAttachOutput); ok {
		t.Fatal("raw-only driver unexpectedly implements atomic attach output")
	}

	h.sm.mu.Lock()
	h.sm.state.Sessions["raw-only-term"] = &SessionState{
		ID:        "raw-only-term",
		Name:      "raw-only-term",
		Agent:     "claude",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["raw-only-term"] = driver
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "raw-only-term", TerminalOwned: true})

	env := h.expectType(t, "error")

	var errMsg protocol.ErrorMsg
	if err := protocol.DecodePayload(env, &errMsg); err != nil {
		t.Fatal(err)
	}

	if errMsg.Message != protocol.TerminalOwnedAttachUnsupportedMessage {
		t.Fatalf("error = %q, want unsupported terminal-owned attach output", errMsg.Message)
	}
}

func TestTerminalOwnedAttachSeedFailureDiscardsGatedWriterAndClearsAttach(t *testing.T) {
	h := newTestHarness(t)

	sb, err := grpty.NewScrollback(filepath.Join(t.TempDir(), "empty-term-cleanup.log"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}

	driver := &emptySnapshotAttachDriver{
		done:       make(chan struct{}),
		scrollback: sb,
		createdAt:  time.Now().UTC(),
	}

	h.sm.mu.Lock()
	h.sm.state.Sessions["empty-term-cleanup"] = &SessionState{
		ID:        "empty-term-cleanup",
		Name:      "empty-term-cleanup",
		Agent:     "claude",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["empty-term-cleanup"] = driver
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "empty-term-cleanup", TerminalOwned: true})

	env := h.readControlMsg(t)
	if env.Type != "error" {
		t.Fatalf("response type = %q, want error", env.Type)
	}

	waitForDriverWriterCount(t, driver, 0)

	_ = h.conn.Close()

	select {
	case <-h.done:
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not exit after client close")
	}

	if got := driver.writerCount(); got != 0 {
		t.Fatalf("writers after seed failure client close = %d, want 0", got)
	}
}

func TestTerminalOwnedAttachSeedFailureDoesNotReplaceExistingClient(t *testing.T) {
	h := newTestHarness(t)

	sb, err := grpty.NewScrollback(filepath.Join(t.TempDir(), "empty-term-existing.log"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}

	driver := &emptySnapshotAttachDriver{
		done:       make(chan struct{}),
		scrollback: sb,
		createdAt:  time.Now().UTC(),
	}

	h.sm.mu.Lock()
	h.sm.state.Sessions["empty-term-existing"] = &SessionState{
		ID:        "empty-term-existing",
		Name:      "empty-term-existing",
		Agent:     "claude",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["empty-term-existing"] = driver
	h.sm.mu.Unlock()

	oldConn, oldPeer := net.Pipe()
	defer func() { _ = oldConn.Close() }()
	defer func() { _ = oldPeer.Close() }()

	kicked := false

	h.sm.SetAttachedClient("empty-term-existing", oldConn, func() { kicked = true }, nil)

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "empty-term-existing", TerminalOwned: true})

	env := h.expectType(t, "error")

	var errMsg protocol.ErrorMsg
	if err := protocol.DecodePayload(env, &errMsg); err != nil {
		t.Fatal(err)
	}

	if errMsg.Message != protocol.TerminalOwnedAttachSeedNotReadyMessage {
		t.Fatalf("error = %q, want seed-not-ready message", errMsg.Message)
	}

	if kicked {
		t.Fatal("seed-not-ready attach kicked the previously attached client")
	}

	if !h.sm.IsAttachedClient("empty-term-existing", oldConn) {
		t.Fatal("seed-not-ready attach replaced or cleared the previously attached client")
	}

	h.sm.mu.RLock()
	lastAttached := h.sm.state.Sessions["empty-term-existing"].LastAttachedAt
	h.sm.mu.RUnlock()

	if lastAttached != nil {
		t.Fatalf("LastAttachedAt = %v, want unchanged nil after failed attach", lastAttached)
	}
}

func TestAttachFailureAfterPriorAttachClearsConnectionState(t *testing.T) {
	h := newTestHarness(t)

	first := &resizeRecordingAttachDriver{
		emptySnapshotAttachDriver: emptySnapshotAttachDriver{
			done:       make(chan struct{}),
			scrollback: mustTestScrollback(t),
			createdAt:  time.Now().UTC(),
		},
	}
	second := &emptySnapshotAttachDriver{
		done:       make(chan struct{}),
		scrollback: mustTestScrollback(t),
		createdAt:  time.Now().UTC(),
	}

	h.sm.mu.Lock()
	h.sm.state.Sessions["braw-stale"] = &SessionState{
		ID:        "braw-stale",
		Name:      "braw-stale",
		Agent:     "claude",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["braw-stale"] = first
	h.sm.state.Sessions["empty-stale"] = &SessionState{
		ID:        "empty-stale",
		Name:      "empty-stale",
		Agent:     "claude",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["empty-stale"] = second
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "braw-stale"})
	h.expectType(t, "attached")

	resizesAfterAttach := first.resizeCalls
	if resizesAfterAttach == 0 {
		t.Fatal("initial attach did not resize the interactive driver")
	}

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "empty-stale", TerminalOwned: true})
	h.expectType(t, "error")
	h.sendControl(t, "resize", protocol.ResizeMsg{Rows: 33, Cols: 111})

	h.sendControl(t, "list", struct{}{})
	h.expectType(t, "session_list")

	if first.resizeCalls != resizesAfterAttach {
		t.Fatalf("resize calls after failed reattach = %d, want unchanged %d", first.resizeCalls, resizesAfterAttach)
	}
}

func TestAttachFiltersTerminalAuthorityFromScrollbackTail(t *testing.T) {
	h := newTestHarness(t)

	sb, err := grpty.NewScrollback(filepath.Join(t.TempDir(), "tail-filter.log"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = sb.Close() })

	if _, err := sb.Write([]byte("tail\x1b[6n-braw\x1b]52;c;Ym9ubmll\x1b\\-croft\n")); err != nil {
		t.Fatal(err)
	}

	driver := &emptySnapshotAttachDriver{
		done:       make(chan struct{}),
		scrollback: sb,
		createdAt:  time.Now().UTC(),
	}

	h.sm.mu.Lock()
	h.sm.state.Sessions["tail-filter"] = &SessionState{
		ID:        "tail-filter",
		Name:      "tail-filter",
		Agent:     "claude",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["tail-filter"] = driver
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "tail-filter"})
	h.expectType(t, "attached")

	frame, err := h.reader.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}

	if frame.Channel != protocol.ChannelData || string(frame.Payload) != "tail-braw-croft\n" {
		t.Fatalf("tail frame = (%d, %q), want filtered data", frame.Channel, string(frame.Payload))
	}
}

func TestAttachFiltersTerminalAuthorityFromLiveOutput(t *testing.T) {
	h := newTestHarness(t)

	sb, err := grpty.NewScrollback(filepath.Join(t.TempDir(), "live-filter.log"), 1024*1024)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = sb.Close() })

	driver := &emptySnapshotAttachDriver{
		done:       make(chan struct{}),
		scrollback: sb,
		createdAt:  time.Now().UTC(),
	}

	h.sm.mu.Lock()
	h.sm.state.Sessions["live-filter"] = &SessionState{
		ID:        "live-filter",
		Name:      "live-filter",
		Agent:     "claude",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["live-filter"] = driver
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "live-filter"})
	h.expectType(t, "attached")

	deadline := time.Now().Add(time.Second)

	writers := driver.attachedWriters()
	for len(writers) != 1 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)

		writers = driver.attachedWriters()
	}

	if got := len(writers); got != 1 {
		t.Fatalf("attached writers = %d, want 1", got)
	}

	writeDone := make(chan error, 1)

	go func() {
		_, err := writers[0].Write([]byte("live\x1b[6n-braw\x1b]8;;https://example.invalid\x1b\\ link\x1b]8;;\x1b\\"))
		writeDone <- err
	}()

	frame, err := h.reader.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}

	if frame.Channel != protocol.ChannelData || string(frame.Payload) != "live-braw link" {
		t.Fatalf("live frame = (%d, %q), want filtered data", frame.Channel, string(frame.Payload))
	}

	if err := <-writeDone; err != nil {
		t.Fatal(err)
	}
}

func TestAttachNotFound(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "haar"})

	h.expectType(t, "error")
}

func TestAttachInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"attach","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestDetachWithoutAttach(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "detach", struct{}{})

	h.expectType(t, "detached")
}

func TestDataChannelForwarding(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-data", "bonnie-data")

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "braw-data"})
	h.readControlMsg(t) // attached

	// Send data on the data channel — should be forwarded to PTY input.
	// Won't error even if the PTY ignores it (sleep doesn't read stdin).
	if err := h.writer.WriteFrame(protocol.ChannelData, []byte("hello")); err != nil {
		t.Fatal(err)
	}

	// Confirm handler is still processing
	h.sendControl(t, "list", struct{}{})

	h.expectType(t, "session_list")
}

func TestAttachSlowReaderDoesNotBlockPTYDrain(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSessionCmd(t, "braw-slow", "bonnie-slow", "sh", "-c", `
read start
i=0
while [ "$i" -lt 6000 ]; do
	printf 'braw-%04d-0123456789abcdef\n' "$i"
	i=$((i + 1))
done
sleep 300
`)
	t.Cleanup(func() { _ = h.conn.Close() })

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "braw-slow"})
	h.expectType(t, "attached")

	ptySess, ok := h.sm.GetPTY("braw-slow")
	if !ok {
		t.Fatal("missing PTY session")
	}

	if err := h.writer.WriteFrame(protocol.ChannelData, []byte("go\n")); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if got := ptySess.BytesRead(); got >= 64*1024 {
			return
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatalf("PTY read loop stalled at %d bytes with an attached slow reader", ptySess.BytesRead())
}

func TestAttachedInputRejectedDuringUpgradeClosesConnectionExplicitly(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "thrawn-data", "thrawn-data")
	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "thrawn-data"})
	h.expectType(t, "attached")

	driver, ok := h.sm.GetPTY("thrawn-data")
	if !ok {
		t.Fatal("missing PTY")
	}

	session, ok := driver.(*grpty.Session)
	if !ok {
		t.Fatalf("driver = %T, want PTY session", driver)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	release, err := session.QuiesceIOForUpgrade(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	if err := h.writer.WriteFrame(protocol.ChannelData, []byte("canny retryable input")); err != nil {
		t.Fatal(err)
	}

	env := h.expectType(t, "error")

	var msg protocol.ErrorMsg
	if err := protocol.DecodePayload(env, &msg); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(msg.Message, "reconnect and retry") {
		t.Fatalf("attach rejection = %q, want explicit retry", msg.Message)
	}

	select {
	case <-h.done:
	case <-time.After(time.Second):
		t.Fatal("attach connection remained open after rejected input")
	}
}

func TestDataChannelWithoutAttach(t *testing.T) {
	h := newTestHarness(t)

	// Data with nothing attached should be silently ignored
	if err := h.writer.WriteFrame(protocol.ChannelData, []byte("ignored")); err != nil {
		t.Fatal(err)
	}

	h.sendControl(t, "list", struct{}{})

	h.expectType(t, "session_list")
}

func TestLogsNonFollow(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-log", "bonnie-logs")

	h.sendControl(t, "logs", protocol.LogsMsg{SessionID: "braw-log", Lines: 100})

	h.expectType(t, "logs_done")
}

func TestLogsNotFound(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "logs", protocol.LogsMsg{SessionID: "haar"})

	h.expectType(t, "error")
}

// addStoppedSession registers a session in state with no live PTY, mimicking a
// session that has stopped or crashed. If scrollback is non-empty it is written
// to the on-disk log so it can be read back without a live PTY.
func (h *testHarness) addStoppedSession(t *testing.T, id, name string, exitCode int, scrollback string) {
	t.Helper()

	if scrollback != "" {
		logPath := filepath.Join(h.sm.paths.LogDir, id+".log")
		if err := os.WriteFile(logPath, []byte(scrollback), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	code := exitCode

	h.sm.mu.Lock()
	h.sm.state.Sessions[id] = &SessionState{
		ID:        id,
		Name:      name,
		Agent:     "claude",
		Status:    StatusStopped,
		ExitCode:  &code,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()
}

func TestLogsStoppedSessionWithScrollback(t *testing.T) {
	h := newTestHarness(t)
	h.addStoppedSession(t, "bide-log", "bide-still", 0, "line one\nline two\n")

	h.sendControl(t, "logs", protocol.LogsMsg{SessionID: "bide-log", Lines: 100})

	var (
		gotData []byte
		done    bool
	)

	for !done {
		frame, err := h.reader.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}

		switch frame.Channel {
		case protocol.ChannelData:
			gotData = append(gotData, frame.Payload...)
		case protocol.ChannelControl:
			env, err := protocol.DecodeControl(frame.Payload)
			if err != nil {
				t.Fatal(err)
			}

			if env.Type != "logs_done" {
				t.Fatalf("expected logs_done, got %q", env.Type)
			}

			done = true
		}
	}

	if !strings.Contains(string(gotData), "line two") {
		t.Fatalf("expected scrollback content, got %q", gotData)
	}
}

func TestLogsStoppedSessionNoOutput(t *testing.T) {
	h := newTestHarness(t)
	h.addStoppedSession(t, "dreich-log", "dreich-crash", 1, "")

	h.sendControl(t, "logs", protocol.LogsMsg{SessionID: "dreich-log"})

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg
	if err := protocol.DecodePayload(env, &e); err != nil {
		t.Fatal(err)
	}

	if strings.Contains(e.Message, "session not found") {
		t.Fatalf("crashed session should not report 'session not found', got %q", e.Message)
	}

	if !strings.Contains(e.Message, "no output captured") || !strings.Contains(e.Message, "exited with code 1") {
		t.Fatalf("expected a clear no-output message with exit code, got %q", e.Message)
	}
}

func TestLogsInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"logs","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestLogsDefaultLines(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "neep-log", "neep-default")

	// Lines=0 should fall back to the configured [limits] log_lines default
	h.sendControl(t, "logs", protocol.LogsMsg{SessionID: "neep-log", Lines: 0})

	h.expectType(t, "logs_done")
}

// TestLogsDefaultUsesConfiguredLimit proves the daemon-default sentinel
// (Lines=0) resolves to the *configured* [limits] log_lines rather than a
// hard-coded 300 or the whole file. A GUI log peek sends 0 (issue #1289), so a
// non-300 configured value must be honored: with 20 lines on disk and
// log_lines=5, a peek must return exactly the last 5 lines. If the sentinel
// were ignored (falling back to the 300 default), all 20 lines would stream.
func TestLogsDefaultUsesConfiguredLimit(t *testing.T) {
	cfg := config.Default()
	cfg.Limits.LogLines = 5

	h := newTestHarnessWithConfig(t, cfg)

	var scrollback strings.Builder
	for i := 1; i <= 20; i++ {
		fmt.Fprintf(&scrollback, "line %02d\n", i)
	}

	h.addStoppedSession(t, "strath-log", "strath-still", 0, scrollback.String())

	// No line count → daemon-default sentinel, exercising the GUI's no-override peek.
	h.sendControl(t, "logs", protocol.LogsMsg{SessionID: "strath-log", Lines: 0})

	var (
		gotData []byte
		done    bool
	)

	for !done {
		frame, err := h.reader.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}

		switch frame.Channel {
		case protocol.ChannelData:
			gotData = append(gotData, frame.Payload...)
		case protocol.ChannelControl:
			env, err := protocol.DecodeControl(frame.Payload)
			if err != nil {
				t.Fatal(err)
			}

			if env.Type != "logs_done" {
				t.Fatalf("expected logs_done, got %q", env.Type)
			}

			done = true
		}
	}

	lines := strings.Split(strings.TrimRight(string(gotData), "\n"), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected exactly 5 lines (configured log_lines), got %d: %q", len(lines), gotData)
	}

	if !strings.Contains(string(gotData), "line 20") || !strings.Contains(string(gotData), "line 16") {
		t.Fatalf("expected the last 5 lines (16-20), got %q", gotData)
	}

	if strings.Contains(string(gotData), "line 15") {
		t.Fatalf("configured log_lines=5 not honored; older lines leaked: %q", gotData)
	}
}

// TestLogsDefaultUsesReloadedLimitAfterReconnect is the daemon-side regression
// for issue #1320. A reconnect that repeats the zero sentinel must resolve the
// latest live [limits].log_lines value, not a value snapshotted by the CLI.
func TestLogsDefaultUsesReloadedLimitAfterReconnect(t *testing.T) {
	cfg := config.Default()
	cfg.Limits.LogLines = 3
	h := newTestHarnessWithConfig(t, cfg)

	var scrollback strings.Builder
	for i := 1; i <= 12; i++ {
		fmt.Fprintf(&scrollback, "line %02d\n", i)
	}

	h.addStoppedSession(t, "bothy-log", "bothy-still", 0, scrollback.String())

	got := fetchLogsOnNewConnection(t, h.sm, "bothy-log", 0)
	if count := countLogLines(got); count != 3 {
		t.Fatalf("before reload got %d lines, want 3: %q", count, got)
	}

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("[limits]\nlog_lines = 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	h.sm.configFile = cfgPath
	if err := h.sm.ReloadConfig(); err != nil {
		t.Fatalf("ReloadConfig() error = %v", err)
	}

	got = fetchLogsOnNewConnection(t, h.sm, "bothy-log", 0)
	if count := countLogLines(got); count != 7 {
		t.Fatalf("after reload and reconnect got %d lines, want 7: %q", count, got)
	}

	if strings.Contains(got, "line 05") || !strings.Contains(got, "line 06") || !strings.Contains(got, "line 12") {
		t.Fatalf("after reload expected exactly lines 06-12, got %q", got)
	}
}

func fetchLogsOnNewConnection(t *testing.T, sm *SessionManager, sessionID string, lines int) string {
	t.Helper()

	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	go func() {
		defer close(done)

		HandleConnection(ctx, serverConn, ConnOrigin{}, sm, log)
	}()

	defer func() {
		cancel()

		_ = clientConn.Close()
		_ = serverConn.Close()

		<-done
	}()

	data, err := protocol.EncodeControl("logs", protocol.LogsMsg{SessionID: sessionID, Lines: lines})
	if err != nil {
		t.Fatal(err)
	}

	writer := protocol.NewFrameWriter(clientConn)
	if err := writer.WriteFrame(protocol.ChannelControl, data); err != nil {
		t.Fatal(err)
	}

	reader := protocol.NewFrameReader(clientConn)

	var output strings.Builder

	for {
		frame, err := reader.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}

		switch frame.Channel {
		case protocol.ChannelData:
			output.Write(frame.Payload)
		case protocol.ChannelControl:
			env, err := protocol.DecodeControl(frame.Payload)
			if err != nil {
				t.Fatal(err)
			}

			if env.Type != "logs_done" {
				t.Fatalf("expected logs_done, got %q", env.Type)
			}

			return output.String()
		}
	}
}

func countLogLines(logs string) int {
	if strings.TrimSpace(logs) == "" {
		return 0
	}

	return len(strings.Split(strings.TrimRight(logs, "\n"), "\n"))
}

func TestLogsFollowThenDetach(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-logf", "bonnie-follow")

	h.sendControl(t, "logs", protocol.LogsMsg{SessionID: "braw-logf", Follow: true})

	h.expectType(t, "logs_following")

	// Send detach to stop following
	h.sendControl(t, "detach", struct{}{})

	h.expectType(t, "logs_done")
}

func TestTypeMessage(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-typ", "bonnie-type")

	h.sendControl(t, "type", protocol.TypeMsg{
		SessionID: "braw-typ",
		Input:     "hello",
	})

	h.expectType(t, "typed")
}

func TestTypeMessageNoNewline(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "canny-typ", "canny-type")

	h.sendControl(t, "type", protocol.TypeMsg{
		SessionID: "canny-typ",
		Input:     "y",
		NoNewline: true,
	})

	h.expectType(t, "typed")
}

func TestTypeSessionNotFound(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "type", protocol.TypeMsg{SessionID: "haar", Input: "x"})

	h.expectType(t, "error")
}

func TestTypeInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"type","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestScreenPreview(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-sp", "bonnie-preview")

	h.sendControl(t, "screen_preview", protocol.ScreenPreviewMsg{SessionID: "braw-sp"})

	env := h.expectType(t, "screen_preview_response")

	var resp protocol.ScreenPreviewResponseMsg

	_ = protocol.DecodePayload(env, &resp)

	if resp.SessionID != "braw-sp" {
		t.Errorf("session_id = %q, want %q", resp.SessionID, "braw-sp")
	}
}

func TestScreenPreviewNotFound(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "screen_preview", protocol.ScreenPreviewMsg{SessionID: "haar"})

	h.expectType(t, "error")
}

func TestScreenPreviewInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"screen_preview","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestScreenSnapshot(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-ss", "bonnie-snapshot")

	h.sendControl(t, "screen_snapshot", protocol.ScreenSnapshotMsg{SessionID: "braw-ss"})

	env := h.expectType(t, "screen_snapshot_response")

	var resp protocol.ScreenSnapshotResponseMsg

	_ = protocol.DecodePayload(env, &resp)

	if resp.SessionID != "braw-ss" {
		t.Errorf("session_id = %q, want %q", resp.SessionID, "braw-ss")
	}

	if resp.Cols == 0 || resp.Rows == 0 {
		t.Error("expected non-zero cols/rows")
	}
}

func TestScreenSnapshotDelta(t *testing.T) {
	h := newTestHarness(t)

	driver := &deltaSnapshotDriver{
		full: grpty.ScreenCapture{
			Frame:      "full-braw",
			SnapshotID: 6,
			Cols:       80,
			Rows:       24,
		},
		delta: grpty.ScreenCapture{
			Delta:         true,
			DeltaFrom:     6,
			SnapshotID:    7,
			CursorX:       3,
			CursorY:       2,
			CursorVisible: true,
			Cols:          80,
			Rows:          24,
			RowDeltas: []grpty.ScreenRow{
				{Y: 2, Frame: "delta-braw\x1b[0m"},
			},
		},
	}

	h.sm.mu.Lock()
	h.sm.state.Sessions["canny-delta"] = &SessionState{
		ID:        "canny-delta",
		Name:      "canny-delta",
		Agent:     "codex",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["canny-delta"] = driver
	h.sm.mu.Unlock()

	h.sendControl(t, "screen_snapshot", protocol.ScreenSnapshotMsg{SessionID: "canny-delta", DeltaFrom: 6})

	env := h.expectType(t, "screen_snapshot_response")

	var resp protocol.ScreenSnapshotResponseMsg
	if err := protocol.DecodePayload(env, &resp); err != nil {
		t.Fatal(err)
	}

	if driver.lastDeltaFrom != 6 {
		t.Fatalf("driver delta_from = %d, want 6", driver.lastDeltaFrom)
	}

	if !resp.Delta || resp.DeltaFrom != 6 || resp.SnapshotID != 7 {
		t.Fatalf("delta response metadata = %+v, want delta from 6 snapshot 7", resp)
	}

	if len(resp.RowDeltas) != 1 || resp.RowDeltas[0].Y != 2 || resp.RowDeltas[0].Frame != "delta-braw\x1b[0m" {
		t.Fatalf("delta rows = %+v, want row 2 delta-braw", resp.RowDeltas)
	}

	if resp.Frame != "" {
		t.Fatalf("delta response frame = %q, want empty", resp.Frame)
	}
}

func TestScreenSnapshotDeltaRequestFallsBackToFull(t *testing.T) {
	h := newTestHarness(t)

	driver := &fullSnapshotDriver{
		full: grpty.ScreenCapture{
			Frame:         "full-croft",
			SnapshotID:    3,
			CursorVisible: true,
			Cols:          80,
			Rows:          24,
		},
	}

	h.sm.mu.Lock()
	h.sm.state.Sessions["croft-full"] = &SessionState{
		ID:        "croft-full",
		Name:      "croft-full",
		Agent:     "codex",
		Status:    StatusRunning,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.sessions["croft-full"] = driver
	h.sm.mu.Unlock()

	h.sendControl(t, "screen_snapshot", protocol.ScreenSnapshotMsg{SessionID: "croft-full", DeltaFrom: 2})

	env := h.expectType(t, "screen_snapshot_response")

	var resp protocol.ScreenSnapshotResponseMsg
	if err := protocol.DecodePayload(env, &resp); err != nil {
		t.Fatal(err)
	}

	if resp.Delta || len(resp.RowDeltas) != 0 {
		t.Fatalf("fallback response = %+v, want full snapshot", resp)
	}

	if resp.Frame != "full-croft" || resp.SnapshotID != 3 {
		t.Fatalf("fallback response = %+v, want full-croft snapshot 3", resp)
	}
}

func TestScreenSnapshotResponseCarriesInputModes(t *testing.T) {
	resp := screenSnapshotResponse("braw-modes", grpty.ScreenCapture{
		Frame: "braw",
		Cols:  80,
		Rows:  24,
		InputModes: grpty.TerminalInputModes{
			MouseTracking:         grpty.TerminalMouseTrackingAny,
			MouseFormat:           grpty.TerminalMouseFormatSGR,
			Focus:                 true,
			BracketedPaste:        true,
			KeyboardLocked:        true,
			ApplicationCursorKeys: true,
			ApplicationKeypad:     true,
			AlternateScreen:       true,
			AlternateScroll:       true,
		},
	})

	if resp.InputModes == nil {
		t.Fatal("input modes missing from snapshot response")
	}

	if resp.InputModes.MouseTracking != protocol.TerminalMouseTrackingAny ||
		resp.InputModes.MouseFormat != protocol.TerminalMouseFormatSGR ||
		!resp.InputModes.Focus ||
		!resp.InputModes.BracketedPaste ||
		!resp.InputModes.KeyboardLocked ||
		!resp.InputModes.ApplicationCursorKeys ||
		!resp.InputModes.ApplicationKeypad ||
		!resp.InputModes.AlternateScreen ||
		!resp.InputModes.AlternateScroll {
		t.Fatalf("input modes = %+v", resp.InputModes)
	}
}

func TestScreenSnapshotNotFound(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "screen_snapshot", protocol.ScreenSnapshotMsg{SessionID: "haar"})

	h.expectType(t, "error")
}

func TestScreenSnapshotInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"screen_snapshot","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestUpgrade(t *testing.T) {
	h := newTestHarness(t)
	msg := protocol.UpgradeMsg{ExecPath: "/tmp/braw-gr", ClientVersion: version.Version}

	go func() {
		request := <-h.sm.upgradeCh
		request.ready <- nil

		<-request.proceed
	}()

	h.sendControl(t, "upgrade_preflight", msg)
	h.expectType(t, "upgrade_preflight_ok")
	h.sendControl(t, "upgrade", msg)

	h.expectType(t, "upgrading")

	// Handler returns after upgrade, so the done channel should close.
	select {
	case <-h.done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return after upgrade")
	}
}

func TestUpgradeSameVersion(t *testing.T) {
	h := newTestHarness(t)
	msg := protocol.UpgradeMsg{ExecPath: "/tmp/test-gr", ClientVersion: version.Version}
	requestSeen := make(chan *upgradeRequest, 1)

	go func() {
		request := <-h.sm.upgradeCh
		requestSeen <- request

		request.ready <- nil

		<-request.proceed
	}()

	h.sendControl(t, "upgrade_preflight", msg)
	h.expectType(t, "upgrade_preflight_ok")
	h.sendControl(t, "upgrade", msg)

	h.expectType(t, "upgrading")

	select {
	case request := <-requestSeen:
		if request.execPath != "/tmp/test-gr" {
			t.Errorf("upgradeCh received %q, want /tmp/test-gr", request.execPath)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("upgradeCh did not receive exec path")
	}
}

func TestUpgradePreparationRefusalKeepsHandlerServing(t *testing.T) {
	h := newTestHarness(t)
	msg := protocol.UpgradeMsg{ExecPath: "/tmp/canny-gr", ClientVersion: version.Version}

	go func() {
		request := <-h.sm.upgradeCh
		request.ready <- refuseUpgrade("upgrade target terminal backend is unavailable")
	}()

	h.sendControl(t, "upgrade_preflight", msg)
	h.expectType(t, "upgrade_preflight_ok")
	h.sendControl(t, "upgrade", msg)
	env := h.expectType(t, "error")

	var errMsg protocol.ErrorMsg
	if err := protocol.DecodePayload(env, &errMsg); err != nil {
		t.Fatal(err)
	}

	if errMsg.Message != "upgrade target terminal backend is unavailable" {
		t.Errorf("error = %q", errMsg.Message)
	}

	select {
	case <-h.done:
		t.Fatal("handler returned after upgrade preparation refusal")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestUpgradeAlreadyInProgress(t *testing.T) {
	h := newTestHarness(t)
	msg := protocol.UpgradeMsg{ExecPath: "/tmp/dreich-gr", ClientVersion: version.Version}

	// Fill the channel so the next send hits default case
	h.sm.upgradeCh <- newUpgradeRequest("")

	h.sendControl(t, "upgrade_preflight", msg)
	h.expectType(t, "upgrade_preflight_ok")
	h.sendControl(t, "upgrade", msg)

	env := h.expectType(t, "error")

	var errMsg protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &errMsg)

	if errMsg.Message != "upgrade already in progress" {
		t.Errorf("error message = %q", errMsg.Message)
	}

	// A refusal leaves the connection and old daemon serving.
	select {
	case <-h.done:
		t.Fatal("handler returned after refused upgrade")
	case <-time.After(50 * time.Millisecond):
	}
}

func TestUpgradeRequiresExactSingleUseSameConnectionPreflight(t *testing.T) {
	t.Run("direct", func(t *testing.T) {
		h := newTestHarness(t)
		h.sendControl(t, "upgrade", protocol.UpgradeMsg{ExecPath: "/tmp/braw-gr", ClientVersion: version.Version})
		h.expectType(t, "error")

		select {
		case request := <-h.sm.upgradeCh:
			t.Fatalf("direct upgrade reached control loop: %+v", request)
		default:
		}
	})

	t.Run("mismatch_consumes_ticket", func(t *testing.T) {
		h := newTestHarness(t)
		preflight := protocol.UpgradeMsg{ExecPath: "/tmp/canny-gr", ClientVersion: version.Version}
		h.sendControl(t, "upgrade_preflight", preflight)
		h.expectType(t, "upgrade_preflight_ok")
		h.sendControl(t, "upgrade", protocol.UpgradeMsg{ExecPath: "/tmp/thrawn-gr", ClientVersion: version.Version})
		h.expectType(t, "error")
		h.sendControl(t, "upgrade", preflight)
		h.expectType(t, "error")

		select {
		case request := <-h.sm.upgradeCh:
			t.Fatalf("mismatched or replayed upgrade reached control loop: %+v", request)
		default:
		}
	})

	t.Run("malformed_preflight", func(t *testing.T) {
		h := newTestHarness(t)

		raw := []byte(`{"type":"upgrade_preflight","payload":{"exec_path":7,"client_version":"braw"}}`)
		if err := h.writer.WriteFrame(protocol.ChannelControl, raw); err != nil {
			t.Fatal(err)
		}

		h.expectType(t, "error")
		h.sendControl(t, "upgrade", protocol.UpgradeMsg{ExecPath: "/tmp/braw-gr", ClientVersion: version.Version})
		h.expectType(t, "error")
	})

	t.Run("malformed_upgrade_consumes_ticket", func(t *testing.T) {
		h := newTestHarness(t)
		preflight := protocol.UpgradeMsg{ExecPath: "/tmp/braw-gr", ClientVersion: version.Version}
		h.sendControl(t, "upgrade_preflight", preflight)
		h.expectType(t, "upgrade_preflight_ok")

		raw := []byte(`{"type":"upgrade","payload":{"exec_path":7,"client_version":"braw"}}`)
		if err := h.writer.WriteFrame(protocol.ChannelControl, raw); err != nil {
			t.Fatal(err)
		}

		h.expectType(t, "error")
		h.sendControl(t, "upgrade", preflight)
		h.expectType(t, "error")

		select {
		case request := <-h.sm.upgradeCh:
			t.Fatalf("malformed upgrade ticket replay reached control loop: %+v", request)
		default:
		}
	})

	t.Run("preparation_refusal_consumes_ticket", func(t *testing.T) {
		h := newTestHarness(t)
		msg := protocol.UpgradeMsg{ExecPath: "/tmp/strath-gr", ClientVersion: version.Version}

		go func() {
			request := <-h.sm.upgradeCh
			request.ready <- refuseUpgrade("canny refusal")
		}()

		h.sendControl(t, "upgrade_preflight", msg)
		h.expectType(t, "upgrade_preflight_ok")
		h.sendControl(t, "upgrade", msg)
		h.expectType(t, "error")
		h.sendControl(t, "upgrade", msg)
		h.expectType(t, "error")
	})
}

func TestUpgradeMutationGateDrainsCommittedResponseAndRejectsLaterAdmission(t *testing.T) {
	h := newTestHarness(t)
	h.sendControl(t, "msg_pub", protocol.MsgPubMsg{
		Stream: "topic:braw", SenderID: "canny", Body: "croft", Quiet: true,
	})

	deadline := time.Now().Add(time.Second)

	for {
		messages, err := h.sm.messages.Read("topic:braw", "", false, "")
		if err != nil {
			t.Fatal(err)
		}

		if len(messages) == 1 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("msg_pub did not commit before blocked response")
		}

		time.Sleep(time.Millisecond)
	}

	if err := h.sm.beginUpgradeReservation(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(h.sm.endUpgradeReservation)

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	waitErr := h.sm.waitMutationIdle(ctx)

	cancel()

	if !errors.Is(waitErr, context.DeadlineExceeded) {
		t.Fatalf("mutation drain before response = %v, want deadline", waitErr)
	}

	h.expectType(t, "msg_published")

	ctx, cancel = context.WithTimeout(context.Background(), time.Second)
	if err := h.sm.waitMutationIdle(ctx); err != nil {
		cancel()
		t.Fatalf("mutation did not drain after response: %v", err)
	}

	cancel()

	h.sendControl(t, "msg_pub", protocol.MsgPubMsg{
		Stream: "topic:braw", SenderID: "canny", Body: "bothy", Quiet: true,
	})
	h.expectType(t, "error")

	messages, err := h.sm.messages.Read("topic:braw", "", false, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(messages) != 1 || messages[0].Body != "croft" {
		t.Fatalf("post-reservation mutation changed durable messages: %+v", messages)
	}
}

func TestMutatingControlMessageTreatsAckReadsAsObservational(t *testing.T) {
	encode := func(msgType string, payload any) protocol.Envelope {
		t.Helper()

		data, err := protocol.EncodeControl(msgType, payload)
		if err != nil {
			t.Fatal(err)
		}

		env, err := protocol.DecodeControl(data)
		if err != nil {
			t.Fatal(err)
		}

		return env
	}
	if mutatingControlMessage(encode("msg_inbox", protocol.MsgInboxMsg{})) {
		t.Fatal("read-only inbox request was classified as mutation")
	}

	if mutatingControlMessage(encode("msg_inbox", protocol.MsgInboxMsg{Ack: true})) {
		t.Fatal("acknowledging inbox request was classified as mutation")
	}

	if mutatingControlMessage(encode("msg_sub", protocol.MsgSubMsg{Ack: true})) {
		t.Fatal("acknowledging subscription request was classified as mutation")
	}

	if mutatingControlMessage(encode("events_sub", protocol.EventsSubMsg{})) {
		t.Fatal("event subscription request was classified as mutation")
	}

	if !mutatingControlMessage(encode("todo_add", protocol.TodoAddMsg{})) {
		t.Fatal("todo mutation was classified as read-only")
	}

	if !mutatingControlMessage(encode("status_report", protocol.StatusReportMsg{})) {
		t.Fatal("hook status report was classified as read-only")
	}

	if !mutatingControlMessage(encode("attach", protocol.AttachMsg{})) {
		t.Fatal("stateful attach was classified as read-only")
	}
}

func TestEventsSubStreamsStatusAndPublicMessages(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "events_sub", protocol.EventsSubMsg{})
	h.expectType(t, "events_following")

	h.sm.onAgentStatusChange(context.Background(), "braw1", "braw-runner", "active", "ready")

	env := h.expectType(t, "event")

	statusEvent := decodeEventForTest(t, env)
	if statusEvent.Type != "status_change" ||
		statusEvent.SessionID != "braw1" ||
		statusEvent.Session != "braw-runner" ||
		statusEvent.StatusKind != "agent" ||
		statusEvent.From != "active" ||
		statusEvent.To != "ready" ||
		statusEvent.At == "" {
		t.Fatalf("status event = %+v", statusEvent)
	}

	if _, err := h.sm.publishMessage(PublishOpts{
		Stream:     "blether-topic",
		SenderID:   "canny1",
		SenderName: "canny",
		Body:       "braw news",
	}); err != nil {
		t.Fatal(err)
	}

	env = h.expectType(t, "event")

	messageEvent := decodeEventForTest(t, env)
	if messageEvent.Type != "message" ||
		messageEvent.Topic != "blether-topic" ||
		messageEvent.SenderID != "canny1" ||
		messageEvent.Sender != "canny" ||
		messageEvent.Body != "braw news" ||
		messageEvent.MessageID == "" ||
		messageEvent.Seq == 0 {
		t.Fatalf("message event = %+v", messageEvent)
	}

	if _, err := h.sm.publishMessage(PublishOpts{
		Stream:     "todo:blether",
		SenderID:   systemSenderID,
		SenderName: systemSenderName,
		Body:       "system news",
	}); err != nil {
		t.Fatal(err)
	}

	env = h.expectType(t, "event")

	systemMessageEvent := decodeEventForTest(t, env)
	if systemMessageEvent.Type != "message" ||
		systemMessageEvent.Topic != "todo:blether" ||
		systemMessageEvent.SenderID != systemSenderID ||
		!systemMessageEvent.System {
		t.Fatalf("system message event = %+v", systemMessageEvent)
	}

	h.sendControl(t, "detach", struct{}{})
	h.expectType(t, "events_done")
}

func TestEventsSubStreamsOrphanStopLifecycleEvent(t *testing.T) {
	h := newTestHarness(t)

	putSession(h.sm, &SessionState{
		ID:              "braw-stop",
		Name:            "braw-stop",
		Status:          StatusRunning,
		StatusChangedAt: time.Now().Add(-time.Minute),
		PID:             1 << 30,
		PIDStartTime:    123,
	})

	h.sendControl(t, "events_sub", protocol.EventsSubMsg{})
	h.expectType(t, "events_following")

	if err := h.sm.Stop("braw-stop"); err != nil {
		t.Fatal(err)
	}

	env := h.expectType(t, "event")

	event := decodeEventForTest(t, env)
	if event.Type != "status_change" ||
		event.SessionID != "braw-stop" ||
		event.Session != "braw-stop" ||
		event.StatusKind != "session" ||
		event.From != "running" ||
		event.To != "stopped" ||
		event.At == "" {
		t.Fatalf("lifecycle event = %+v", event)
	}
}

func TestEventsSubDoesNotStreamSyntheticExitAsAgentStatus(t *testing.T) {
	h := newTestHarness(t)

	sub, unsub := h.sm.events.Subscribe()
	defer unsub()

	h.sm.onAgentStatusChange(context.Background(), "braw-stop", "braw-stop", "running", "stopped")

	select {
	case event := <-sub:
		t.Fatalf("synthetic exit leaked as agent event: %+v", event)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestEventsSubDoesNotStreamPrivateInboxMessages(t *testing.T) {
	h := newTestHarness(t)

	sub, unsub := h.sm.events.Subscribe()
	defer unsub()

	if _, err := h.sm.publishMessage(PublishOpts{
		Stream:     "inbox:braw1",
		SenderID:   "canny1",
		SenderName: "canny",
		Body:       "private blether",
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case event := <-sub:
		t.Fatalf("private inbox message leaked as event: %+v", event)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestEventsSubDoesNotStreamSystemMessages(t *testing.T) {
	h := newTestHarness(t)

	sub, unsub := h.sm.events.Subscribe()
	defer unsub()

	if _, err := h.sm.publishMessage(PublishOpts{
		Stream:     "_system.status",
		SenderID:   "graith:system",
		SenderName: "graith notifications",
		Body:       "internal blether",
	}); err != nil {
		t.Fatal(err)
	}

	select {
	case event := <-sub:
		t.Fatalf("system message leaked as event: %+v", event)
	case <-time.After(50 * time.Millisecond):
	}
}

func decodeEventForTest(t *testing.T, env protocol.Envelope) protocol.EventMsg {
	t.Helper()

	var event protocol.EventMsg
	if err := protocol.DecodePayload(env, &event); err != nil {
		t.Fatalf("decode event: %v", err)
	}

	return event
}

func TestMsgPub(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "msg_pub", protocol.MsgPubMsg{
		Stream:     "blether-topic",
		SenderID:   "braw-sender",
		SenderName: "Bonnie Lass",
		Body:       "braw day",
	})

	env := h.expectType(t, "msg_published")

	var msg Message

	_ = protocol.DecodePayload(env, &msg)

	if msg.Body != "braw day" {
		t.Errorf("body = %q", msg.Body)
	}

	if msg.Stream != "blether-topic" {
		t.Errorf("stream = %q", msg.Stream)
	}
}

func TestMsgPubInboxNotifiesTarget(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "bonnie-target", "bonnie-session")

	h.sendControl(t, "msg_pub", protocol.MsgPubMsg{
		Stream:     "inbox:bonnie-target",
		SenderID:   "glen-sender",
		SenderName: "Ailsa",
		Body:       "braw news frae anither tree",
	})

	h.expectType(t, "msg_published")

	// The daemon injects the notification asynchronously. Give the goroutine
	// and PTY write a moment to propagate.
	time.Sleep(200 * time.Millisecond)

	ptySess, ok := h.sm.GetPTY("bonnie-target")
	if !ok {
		t.Fatal("target PTY session not found")
	}

	tail, err := ptySess.ScrollbackFile().Tail(500)
	if err != nil {
		t.Fatalf("scrollback tail: %v", err)
	}

	scrollback := string(tail)
	if !strings.Contains(scrollback, "New message from Ailsa") {
		t.Errorf("notification not found in scrollback; got:\n%s", scrollback)
	}

	if !strings.Contains(scrollback, "gr msg inbox --ack") {
		t.Errorf("notification should reference gr msg inbox command; got:\n%s", scrollback)
	}

	if !strings.Contains(scrollback, `Reply: gr msg send --reply Ailsa "<reply>"`) {
		t.Errorf("default session notification should offer a reply path; got:\n%s", scrollback)
	}

	// The hint must not carry the noisy --all flag: a fresh notification wants
	// unread-only, not a dump of the whole (already-read) inbox history.
	if strings.Contains(scrollback, "--all") {
		t.Errorf("notification should not include --all; got:\n%s", scrollback)
	}
}

// TestNotifyInboxSystemSenderOmitsReplyPath guards issue #887: an automated
// system notification must not dangle a reply path to a session that does not
// exist, and should use the terse "System notice" wording with the unread-only
// (no --all) read command.
func TestNotifyInboxSystemSenderOmitsReplyPath(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "kirk-target", "kirk-session")

	h.sm.notifyInbox("kirk-target", systemSenderID, systemSenderName, false)

	// The PTY write lands in scrollback via the async read loop.
	time.Sleep(200 * time.Millisecond)

	ptySess, ok := h.sm.GetPTY("kirk-target")
	if !ok {
		t.Fatal("target PTY session not found")
	}

	tail, err := ptySess.ScrollbackFile().Tail(500)
	if err != nil {
		t.Fatalf("scrollback tail: %v", err)
	}

	scrollback := string(tail)

	if !strings.Contains(scrollback, "System notice. Read: gr msg inbox --ack") {
		t.Errorf("system notification missing expected hint; got:\n%s", scrollback)
	}

	// No reply path: replying would fail with "no session named ...".
	if strings.Contains(scrollback, "Reply:") {
		t.Errorf("system notification should not offer a reply path; got:\n%s", scrollback)
	}

	// No --all: a fresh notice wants unread-only, not the whole inbox.
	if strings.Contains(scrollback, "--all") {
		t.Errorf("system notification should not include --all; got:\n%s", scrollback)
	}
}

func TestMsgPubInboxNoReplyOmitsReplyPath(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "canny-target", "canny-session")

	h.sendControl(t, "msg_pub", protocol.MsgPubMsg{
		Stream:     "inbox:canny-target",
		SenderID:   "glen-sender",
		SenderName: "Morag",
		Body:       "morning briefing complete",
		NoReply:    true,
	})

	env := h.expectType(t, "msg_published")

	var published Message
	if err := protocol.DecodePayload(env, &published); err != nil {
		t.Fatalf("decode msg_published: %v", err)
	}

	if !published.NoReply {
		t.Error("published no_reply = false, want true")
	}

	time.Sleep(200 * time.Millisecond)

	ptySess, ok := h.sm.GetPTY("canny-target")
	if !ok {
		t.Fatal("target PTY session not found")
	}

	tail, err := ptySess.ScrollbackFile().Tail(500)
	if err != nil {
		t.Fatalf("scrollback tail: %v", err)
	}

	scrollback := string(tail)
	if !strings.Contains(scrollback, "No reply expected") {
		t.Errorf("no-reply notification missing expectation; got:\n%s", scrollback)
	}

	if strings.Contains(scrollback, "Reply: gr msg send") {
		t.Errorf("no-reply notification should not offer a reply path; got:\n%s", scrollback)
	}
}

func TestMsgPubInboxQuietSuppressesNotification(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "wheesht1", "wheesht-session")

	h.sendControl(t, "msg_pub", protocol.MsgPubMsg{
		Stream:     "inbox:wheesht1",
		SenderID:   "sender",
		SenderName: "Hamish",
		Body:       "wheesht message",
		NoReply:    true,
		Quiet:      true,
	})

	env := h.expectType(t, "msg_published")

	var published Message
	if err := protocol.DecodePayload(env, &published); err != nil {
		t.Fatalf("decode msg_published: %v", err)
	}

	if !published.NoReply {
		t.Error("quiet message should retain no_reply metadata")
	}

	time.Sleep(100 * time.Millisecond)

	ptySess, ok := h.sm.GetPTY("wheesht1")
	if !ok {
		t.Fatal("target PTY session not found")
	}

	tail, err := ptySess.ScrollbackFile().Tail(500)
	if err != nil {
		t.Fatalf("scrollback tail: %v", err)
	}

	if strings.Contains(string(tail), "New message from Hamish") {
		t.Error("notification should not appear when Quiet=true")
	}
}

func TestMsgPubInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"msg_pub","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestMsgSubReadAll(t *testing.T) {
	h := newTestHarness(t)

	// Publish a message first
	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "blether1", SenderID: "braw1", SenderName: "Braw", Body: "neep1"})
	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "blether1", SenderID: "canny1", SenderName: "Canny", Body: "neep2"})

	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream: "blether1",
	})

	env := h.expectType(t, "msg_message")

	var m1 Message

	_ = protocol.DecodePayload(env, &m1)

	if m1.Body != "neep1" {
		t.Errorf("first message body = %q", m1.Body)
	}

	h.expectType(t, "msg_message")

	h.expectType(t, "msg_done")
}

func TestMsgSubWithAck(t *testing.T) {
	h := newTestHarness(t)

	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "blether-ack", SenderID: "braw1", SenderName: "Braw", Body: "neep1"})

	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream:     "blether-ack",
		Subscriber: "kirk1",
		Ack:        true,
	})

	h.readControlMsg(t) // msg_message
	h.readControlMsg(t) // msg_done
	h.sm.mu.RLock()
	leaseCount, nextLeaseID := len(h.sm.mutationLeases), h.sm.mutationNextID
	h.sm.mu.RUnlock()

	if leaseCount != 0 || nextLeaseID != 1 {
		t.Fatalf("immediate ACK leases = active %d, allocated %d; want active 0, allocated 1", leaseCount, nextLeaseID)
	}

	// Subscribe again with only_unread — should get nothing
	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream:     "blether-ack",
		Subscriber: "kirk1",
		OnlyUnread: true,
	})

	h.expectType(t, "msg_done")
}

func TestMsgSubOnlyUnreadWithAck(t *testing.T) {
	h := newTestHarness(t)

	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "inbox:braw-sess", SenderID: "braw-sender", SenderName: "Ailsa", Body: "braw-hello"})
	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "inbox:braw-sess", SenderID: "canny-sender", SenderName: "Hamish", Body: "bonnie-world"})

	// First read: OnlyUnread + Ack (mimics check-inbox hook)
	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream:     "inbox:braw-sess",
		Subscriber: "braw-sess",
		OnlyUnread: true,
		Ack:        true,
	})

	h.expectType(t, "msg_message")

	h.expectType(t, "msg_message")

	h.expectType(t, "msg_done")

	// Second read: same subscriber, OnlyUnread — should see nothing
	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream:     "inbox:braw-sess",
		Subscriber: "braw-sess",
		OnlyUnread: true,
	})

	h.expectType(t, "msg_done")
}

func TestMsgSubInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"msg_sub","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestMsgSubWaitWithExistingMessages(t *testing.T) {
	h := newTestHarness(t)

	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "blether-wait", SenderID: "braw1", SenderName: "Braw", Body: "bide-msg"})

	// --wait with existing messages should return immediately
	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream: "blether-wait",
		Wait:   true,
	})

	h.expectType(t, "msg_message")

	h.expectType(t, "msg_done")
}

func TestMsgSubWaitForNewMessage(t *testing.T) {
	h := newTestHarness(t)

	// --wait with no existing messages should block until a message arrives
	go func() {
		time.Sleep(50 * time.Millisecond)

		_, _ = h.sm.messages.Publish(PublishOpts{Stream: "blether-new", SenderID: "braw1", SenderName: "Braw", Body: "braw-new"})
	}()

	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream: "blether-new",
		Wait:   true,
	})

	h.expectType(t, "msg_following")

	env, ok := h.readControlMsgTimeout(t, 2*time.Second)
	if !ok {
		t.Fatal("timed out waiting for msg_message")
	}

	if env.Type != "msg_message" {
		t.Fatalf("expected msg_message, got %q", env.Type)
	}

	env, ok = h.readControlMsgTimeout(t, 2*time.Second)
	if !ok {
		t.Fatal("timed out waiting for msg_done")
	}

	if env.Type != "msg_done" {
		t.Fatalf("expected msg_done, got %q", env.Type)
	}
}

//nolint:dupl // Wait and follow cover distinct modes with intentionally parallel setup.
func TestMsgSubAckWaitDoesNotHoldMutationLease(t *testing.T) {
	h := newTestHarness(t)
	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream: "blether-idle", Subscriber: "braw-reader", Wait: true, Ack: true,
	})
	h.expectType(t, "msg_following")

	if err := h.sm.beginUpgradeReservation(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(h.sm.endUpgradeReservation)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := h.sm.waitMutationIdle(ctx); err != nil {
		t.Fatalf("idle wait retained mutation lease: %v", err)
	}
}

//nolint:dupl // Wait and follow cover distinct modes with intentionally parallel setup.
func TestMsgSubAckFollowDoesNotHoldMutationLease(t *testing.T) {
	h := newTestHarness(t)
	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream: "blether-follow-idle", Subscriber: "braw-reader", Follow: true, Ack: true,
	})
	h.expectType(t, "msg_following")

	if err := h.sm.beginUpgradeReservation(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(h.sm.endUpgradeReservation)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := h.sm.waitMutationIdle(ctx); err != nil {
		t.Fatalf("idle follow retained mutation lease: %v", err)
	}
}

func TestMsgInboxAckFollowDoesNotHoldMutationLease(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "inbox-follow-idle", "inbox-reader", "tok-inbox-follow")
	h.sendControlWithToken(t, "msg_inbox", protocol.MsgInboxMsg{Follow: true, Ack: true}, "tok-inbox-follow")
	h.expectType(t, "msg_following")

	if err := h.sm.beginUpgradeReservation(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(h.sm.endUpgradeReservation)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := h.sm.waitMutationIdle(ctx); err != nil {
		t.Fatalf("idle inbox follow retained mutation lease: %v", err)
	}
}

func TestMsgSubAckFollowDeliveryUsesOneScopedLease(t *testing.T) {
	h := newTestHarness(t)
	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream: "blether-follow-ack", Subscriber: "braw-reader", Follow: true, Ack: true,
	})
	h.expectType(t, "msg_following")

	_, err := h.sm.messages.Publish(PublishOpts{Stream: "blether-follow-ack", SenderID: "sender", Body: "live follow blether"})
	if err != nil {
		t.Fatal(err)
	}

	if env, ok := h.readControlMsgTimeout(t, time.Second); !ok || env.Type != "msg_message" {
		t.Fatalf("delivery = %#v, ok=%v; want msg_message", env, ok)
	}

	deadline := time.Now().Add(time.Second)

	for {
		h.sm.mu.RLock()
		leaseCount, nextLeaseID := len(h.sm.mutationLeases), h.sm.mutationNextID
		h.sm.mu.RUnlock()

		if leaseCount == 0 && nextLeaseID == 1 {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("live follow ACK leases = active %d, allocated %d; want active 0, allocated 1", leaseCount, nextLeaseID)
		}

		time.Sleep(time.Millisecond)
	}
}

func TestMsgSubAckRejectedByUpgradeRemainsPending(t *testing.T) {
	h := newTestHarness(t)
	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream: "blether-race", Subscriber: "canny-reader", Wait: true, Ack: true,
	})
	h.expectType(t, "msg_following")

	if err := h.sm.beginUpgradeReservation(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(h.sm.endUpgradeReservation)

	_, err := h.sm.messages.Publish(PublishOpts{Stream: "blether-race", SenderID: "sender", Body: "pending blether"})
	if err != nil {
		t.Fatal(err)
	}

	if env, ok := h.readControlMsgTimeout(t, time.Second); !ok || env.Type != "msg_message" {
		t.Fatalf("delivery = %#v, ok=%v; want msg_message", env, ok)
	}

	env, ok := h.readControlMsgTimeout(t, time.Second)
	if !ok || env.Type != "error" {
		t.Fatalf("ack result = %#v, ok=%v; want retryable error", env, ok)
	}

	var ackErr protocol.ErrorMsg
	if err := protocol.DecodePayload(env, &ackErr); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(ackErr.Message, "retry") {
		t.Fatalf("ack error = %q, want explicit retry guidance", ackErr.Message)
	}

	messages, err := h.sm.messages.Read("blether-race", "canny-reader", true, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(messages) != 1 || messages[0].Body != "pending blether" {
		t.Fatalf("pending messages = %+v, want delivered message to remain unread", messages)
	}
}

func TestMsgInboxAckRejectedByUpgradeRemainsPending(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "inbox-race", "inbox-reader", "tok-inbox-race")
	h.sendControlWithToken(t, "msg_inbox", protocol.MsgInboxMsg{Wait: true, Ack: true}, "tok-inbox-race")
	h.expectType(t, "msg_following")

	if err := h.sm.beginUpgradeReservation(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(h.sm.endUpgradeReservation)

	_, err := h.sm.messages.Publish(PublishOpts{Stream: "inbox:inbox-race", SenderID: "sender", Body: "pending inbox blether"})
	if err != nil {
		t.Fatal(err)
	}

	if env, ok := h.readControlMsgTimeout(t, time.Second); !ok || env.Type != "msg_message" {
		t.Fatalf("delivery = %#v, ok=%v; want msg_message", env, ok)
	}

	env, ok := h.readControlMsgTimeout(t, time.Second)
	if !ok || env.Type != "error" {
		t.Fatalf("ack result = %#v, ok=%v; want retryable error", env, ok)
	}

	var ackErr protocol.ErrorMsg
	if err := protocol.DecodePayload(env, &ackErr); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(ackErr.Message, "retry") {
		t.Fatalf("ack error = %q, want explicit retry guidance", ackErr.Message)
	}

	messages, err := h.sm.messages.Read("inbox:inbox-race", "inbox-race", true, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(messages) != 1 || messages[0].Body != "pending inbox blether" {
		t.Fatalf("pending messages = %+v, want delivered message to remain unread", messages)
	}
}

func TestMsgInboxAckWaitCancellationReleasesLease(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "idle-inbox", "idle", "tok-idle")
	h.sendControlWithToken(t, "msg_inbox", protocol.MsgInboxMsg{Wait: true, Ack: true}, "tok-idle")
	h.expectType(t, "msg_following")

	h.cancel()

	select {
	case <-h.done:
	case <-time.After(time.Second):
		t.Fatal("inbox wait did not stop after cancellation")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := h.sm.waitMutationIdle(ctx); err != nil {
		t.Fatalf("cancelled inbox wait retained mutation lease: %v", err)
	}
}

func TestMsgAckDoesNotPersistAfterDeliveryWriteFailure(t *testing.T) {
	h := newTestHarness(t)

	_, err := h.sm.messages.Publish(PublishOpts{Stream: "blether-write-failure", SenderID: "sender", Body: "pending blether"})
	if err != nil {
		t.Fatal(err)
	}

	var sent []string

	writeErr := errors.New("connection closed")

	h.sm.handleMsgStreamRead(
		context.Background(),
		func(msgType string, _ any) { sent = append(sent, msgType) },
		func(string, any) error { return writeErr },
		nil,
		"blether-write-failure", "canny-reader", "test", false, "", false, false, true,
	)

	messages, err := h.sm.messages.Read("blether-write-failure", "canny-reader", true, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(messages) != 1 || messages[0].Body != "pending blether" {
		t.Fatalf("delivery write failure acknowledged message: sent=%v messages=%+v", sent, messages)
	}

	if len(h.sm.mutationLeases) != 0 {
		t.Fatalf("delivery write failure leaked mutation lease: %d", len(h.sm.mutationLeases))
	}
}

func TestMsgFollowAckDoesNotPersistAfterDeliveryWriteFailure(t *testing.T) {
	h := newTestHarness(t)
	clientConn, serverConn := net.Pipe()

	t.Cleanup(func() { _ = clientConn.Close(); _ = serverConn.Close() })

	ready := make(chan struct{})

	done := make(chan struct{})
	go func() {
		defer close(done)

		h.sm.handleMsgStreamRead(
			context.Background(),
			func(msgType string, _ any) {
				if msgType == "msg_following" {
					close(ready)
				}
			},
			func(string, any) error { return errors.New("connection closed") },
			protocol.NewFrameReader(serverConn),
			"blether-follow-write-failure", "canny-reader", "test", false, "", false, true, true,
		)
	}()

	<-ready

	if _, err := h.sm.messages.Publish(PublishOpts{Stream: "blether-follow-write-failure", SenderID: "sender", Body: "pending follow blether"}); err != nil {
		t.Fatal(err)
	}

	<-done

	messages, err := h.sm.messages.Read("blether-follow-write-failure", "canny-reader", true, "")
	if err != nil {
		t.Fatal(err)
	}

	if len(messages) != 1 || messages[0].Body != "pending follow blether" {
		t.Fatalf("follow delivery write failure acknowledged message: messages=%+v", messages)
	}

	if len(h.sm.mutationLeases) != 0 || h.sm.mutationNextID != 0 {
		t.Fatalf("follow delivery write failure changed mutation leases: leases=%d next=%d", len(h.sm.mutationLeases), h.sm.mutationNextID)
	}
}

func TestMsgAck(t *testing.T) {
	h := newTestHarness(t)

	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "blether-ack-stream", SenderID: "braw1", SenderName: "Braw", Body: "neep1"})

	h.sendControl(t, "msg_ack", protocol.MsgAckMsg{
		Stream:     "blether-ack-stream",
		Subscriber: "kirk1",
	})

	h.expectType(t, "msg_acked")
}

func TestMsgAckInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"msg_ack","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestMsgTopics(t *testing.T) {
	h := newTestHarness(t)

	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "blether-a", SenderID: "braw1", SenderName: "Braw", Body: "neep1"})
	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "blether-b", SenderID: "canny1", SenderName: "Canny", Body: "neep2"})

	h.sendControl(t, "msg_topics", protocol.MsgTopicsMsg{Subscriber: "kirk1"})

	env := h.expectType(t, "msg_topics_list")

	var resp struct {
		Streams []StreamInfo `json:"streams"`
	}

	_ = protocol.DecodePayload(env, &resp)

	if len(resp.Streams) != 2 {
		t.Errorf("expected 2 streams, got %d", len(resp.Streams))
	}
}

func TestMsgTopicsInvalidPayload(t *testing.T) {
	h := newTestHarness(t)

	raw := []byte(`{"type":"msg_topics","payload":{bad}`)
	_ = h.writer.WriteFrame(protocol.ChannelControl, raw)

	h.expectType(t, "error")
}

func TestAttachReplacesExistingClient(t *testing.T) {
	h1 := newTestHarness(t)
	h1.addPTYSession(t, "braw-repl", "bonnie-replace")

	// First client attaches
	h1.sendControl(t, "attach", protocol.AttachMsg{SessionID: "braw-repl"})

	env := h1.readControlMsg(t)
	if env.Type != "attached" {
		t.Fatalf("expected attached, got %q", env.Type)
	}

	// Start reading from h1 in the background before second client attaches.
	// net.Pipe is synchronous, so the kick write blocks until we read.
	detachedCh := make(chan protocol.Envelope, 1)

	go func() {
		for {
			frame, err := h1.reader.ReadFrame()
			if err != nil {
				return
			}

			if frame.Channel == protocol.ChannelControl {
				env, _ := protocol.DecodeControl(frame.Payload)
				if env.Type == "detached" {
					detachedCh <- env
					return
				}
			}
		}
	}()

	// Second client connects and attaches to the same session
	clientConn2, serverConn2 := net.Pipe()
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	go func() {
		defer close(done2)

		HandleConnection(ctx2, serverConn2, ConnOrigin{}, h1.sm, log)
	}()

	writer2 := protocol.NewFrameWriter(clientConn2)
	reader2 := protocol.NewFrameReader(clientConn2)

	data, _ := protocol.EncodeControl("attach", protocol.AttachMsg{SessionID: "braw-repl"})
	_ = writer2.WriteFrame(protocol.ChannelControl, data)

	// Read attached on second client
	for {
		frame, err := reader2.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}

		if frame.Channel == protocol.ChannelControl {
			env2, _ := protocol.DecodeControl(frame.Payload)
			if env2.Type == "attached" {
				break
			}
		}
	}

	// First client should receive a detached message
	select {
	case env := <-detachedCh:
		var detached protocol.DetachedMsg

		_ = protocol.DecodePayload(env, &detached)

		if detached.Reason != "replaced" {
			t.Errorf("reason = %q, want %q", detached.Reason, "replaced")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("first client did not receive detached message")
	}

	cancel2()

	_ = clientConn2.Close()
	_ = serverConn2.Close()

	<-done2
}

func TestConcurrentAttachDetach(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-conc", "bonnie-conc")

	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()

			clientConn, serverConn := net.Pipe()
			ctx, cancel := context.WithCancel(context.Background())
			log := slog.New(slog.NewTextHandler(io.Discard, nil))

			done := make(chan struct{})
			go func() {
				defer close(done)

				HandleConnection(ctx, serverConn, ConnOrigin{}, h.sm, log)
			}()

			writer := protocol.NewFrameWriter(clientConn)
			reader := protocol.NewFrameReader(clientConn)

			data, _ := protocol.EncodeControl("attach", protocol.AttachMsg{SessionID: "braw-conc"})
			_ = writer.WriteFrame(protocol.ChannelControl, data)

			// Read until we get an attached or detached response
			for {
				frame, err := reader.ReadFrame()
				if err != nil {
					break
				}

				if frame.Channel == protocol.ChannelControl {
					env, _ := protocol.DecodeControl(frame.Payload)
					if env.Type == "attached" || env.Type == "detached" {
						break
					}
				}
			}

			cancel()

			_ = clientConn.Close()
			_ = serverConn.Close()

			<-done
		}()
	}

	wg.Wait()
}

func TestConnectionCloseWhileAttached(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-close", "bonnie-close")

	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	done := make(chan struct{})
	go func() {
		defer close(done)

		HandleConnection(ctx, serverConn, ConnOrigin{}, h.sm, log)
	}()

	writer := protocol.NewFrameWriter(clientConn)
	reader := protocol.NewFrameReader(clientConn)

	data, _ := protocol.EncodeControl("attach", protocol.AttachMsg{SessionID: "braw-close"})
	_ = writer.WriteFrame(protocol.ChannelControl, data)

	// Wait for attached
	for {
		frame, err := reader.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}

		if frame.Channel == protocol.ChannelControl {
			env, _ := protocol.DecodeControl(frame.Payload)
			if env.Type == "attached" {
				break
			}
		}
	}

	// Close the connection abruptly
	_ = clientConn.Close()

	// Handler should clean up and exit
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return after client disconnected")
	}

	cancel()

	_ = serverConn.Close()
}

func TestContextCancellation(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.Default()
	paths := config.Paths{
		StateFile:  filepath.Join(tmpDir, "state.json"),
		LogDir:     filepath.Join(tmpDir, "logs"),
		MessagesDB: filepath.Join(tmpDir, "messages.db"),
	}
	_ = os.MkdirAll(paths.LogDir, 0o700)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sm := NewSessionManager(cfg, paths, log)
	sm.upgradeCh = make(chan *upgradeRequest, 1)

	msgStore, _ := NewMsgStore(paths.MessagesDB)
	defer func() { _ = msgStore.Close() }()

	sm.messages = msgStore

	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())

	done := make(chan struct{})
	go func() {
		defer close(done)

		HandleConnection(ctx, serverConn, ConnOrigin{}, sm, log)
	}()

	// Cancel the context
	cancel()

	// The handler should eventually return. We also close the conn
	// so ReadFrame unblocks.
	_ = clientConn.Close()
	_ = serverConn.Close()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("handler did not return after context cancellation")
	}
}

func TestSafeFrameWriter(t *testing.T) {
	var buf bytes.Buffer

	inner := protocol.NewFrameWriter(&buf)
	safe := &safeFrameWriter{writer: inner}

	if err := safe.WriteFrame(protocol.ChannelData, []byte("hello")); err != nil {
		t.Fatal(err)
	}

	reader := protocol.NewFrameReader(&buf)

	frame, err := reader.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}

	if frame.Channel != protocol.ChannelData || string(frame.Payload) != "hello" {
		t.Errorf("got channel=%d payload=%q", frame.Channel, frame.Payload)
	}
}

func TestSafeFrameWriterConcurrent(t *testing.T) {
	var buf bytes.Buffer

	inner := protocol.NewFrameWriter(&buf)
	safe := &safeFrameWriter{writer: inner}

	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()

			_ = safe.WriteFrame(protocol.ChannelData, []byte("concurrent"))
		}()
	}

	wg.Wait()
}

func TestFrameDataWriter(t *testing.T) {
	var buf bytes.Buffer

	inner := protocol.NewFrameWriter(&buf)
	safe := &safeFrameWriter{writer: inner}
	fdw := &frameDataWriter{writer: safe}

	n, err := fdw.Write([]byte("test data"))
	if err != nil {
		t.Fatal(err)
	}

	if n != 9 {
		t.Errorf("Write returned %d, want 9", n)
	}

	reader := protocol.NewFrameReader(&buf)

	frame, err := reader.ReadFrame()
	if err != nil {
		t.Fatal(err)
	}

	if frame.Channel != protocol.ChannelData || string(frame.Payload) != "test data" {
		t.Errorf("got channel=%d payload=%q", frame.Channel, frame.Payload)
	}
}

func TestAttachDataWriterOverflowDisconnectsSlowClient(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	closed := make(chan struct{})
	closeOnce := sync.Once{}

	writer := newAttachDataWriter(attachDataWriterConfig{
		SessionID: "braw-slow",
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Mode:      attachOutputRaw,
		MaxBytes:  8,
		MaxChunks: 2,
		writeFrame: func([]byte) error {
			closeOnce.Do(func() { close(started) })
			<-release

			return nil
		},
		closeConn: func() error {
			close(closed)

			return nil
		},
	})

	defer func() {
		close(release)
		writer.Close()
		writer.wait()
	}()

	if _, err := writer.Write([]byte("braw")); err != nil {
		t.Fatal(err)
	}

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("writer did not start first blocked write")
	}

	if _, err := writer.Write([]byte("cany")); err != nil {
		t.Fatal(err)
	}

	if _, err := writer.Write([]byte("drei")); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)

		_, _ = writer.Write([]byte("overflow"))
	}()

	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("overflow write blocked behind slow client")
	}

	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("overflow did not close slow client")
	}

	stats := writer.snapshotStats()

	wantDroppedBytes := int64(len("cany") + len("drei") + len("overflow"))
	if stats.droppedFrames != 2 || stats.droppedBytes != wantDroppedBytes {
		t.Fatalf("stats dropped = (%d, %d), want queued overflow backlog", stats.droppedFrames, stats.droppedBytes)
	}
}

func TestAttachDataWriterPreservesRawBytesAcrossAsyncBoundary(t *testing.T) {
	frames := make(chan []byte, 2)

	writer := newAttachDataWriter(attachDataWriterConfig{
		SessionID: "braw-raw",
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Mode:      attachOutputRaw,
		writeFrame: func(payload []byte) error {
			frames <- append([]byte(nil), payload...)

			return nil
		},
	})

	defer func() {
		writer.Close()
		writer.wait()
	}()

	first := []byte("braw")
	if _, err := writer.Write(first); err != nil {
		t.Fatal(err)
	}

	copy(first, []byte("xxxx"))

	if _, err := writer.Write([]byte("canny")); err != nil {
		t.Fatal(err)
	}

	want := "brawcanny"

	var got []byte
	for len(got) < len(want) {
		select {
		case frame := <-frames:
			got = append(got, frame...)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for raw bytes %q", want)
		}
	}

	if string(got) != want {
		t.Fatalf("raw bytes = %q, want %q", got, want)
	}
}

func TestAttachDataWriterFiltersTerminalAuthority(t *testing.T) {
	frames := make(chan []byte, 2)

	writer := newAttachDataWriter(attachDataWriterConfig{
		SessionID: "braw-filtered",
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Mode:      attachOutputRaw,
		writeFrame: func(payload []byte) error {
			frames <- append([]byte(nil), payload...)

			return nil
		},
	})

	defer func() {
		writer.Close()
		writer.wait()
	}()

	inputs := [][]byte{
		[]byte("tail\x1b[6n-braw"),
		[]byte("\x1b]52;c;Ym9ubmll"),
		[]byte("\x1b\\-croft"),
	}

	for _, input := range inputs {
		if _, err := writer.Write(input); err != nil {
			t.Fatal(err)
		}
	}

	want := "tail-braw-croft"

	var got []byte
	for len(got) < len(want) {
		select {
		case frame := <-frames:
			got = append(got, frame...)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for filtered bytes %q", want)
		}
	}

	if string(got) != want {
		t.Fatalf("filtered bytes = %q, want %q", got, want)
	}
}

func TestAttachDataWriterCoalescesTerminalOwnedHints(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	closeOnce := sync.Once{}
	releaseOnce := sync.Once{}

	writer := newAttachDataWriter(attachDataWriterConfig{
		SessionID: "canny-owned",
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Mode:      attachOutputCoalesced,
		writeFrame: func(payload []byte) error {
			if len(payload) != 0 {
				t.Errorf("coalesced attach payload length = %d, want 0", len(payload))
			}

			closeOnce.Do(func() { close(started) })
			<-release

			return nil
		},
	})

	defer func() {
		releaseOnce.Do(func() { close(release) })
		writer.Close()
		writer.wait()
	}()

	if _, err := writer.Write([]byte("first output chunk")); err != nil {
		t.Fatal(err)
	}

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("coalesced writer did not start first notification")
	}

	for i := 0; i < 10; i++ {
		if _, err := writer.Write([]byte("dreich output chunk")); err != nil {
			t.Fatal(err)
		}
	}

	stats := writer.snapshotStats()
	if stats.enqueuedFrames != 2 {
		t.Fatalf("enqueued frames = %d, want first in-flight plus one pending hint", stats.enqueuedFrames)
	}

	if stats.coalesced != 9 {
		t.Fatalf("coalesced frames = %d, want 9", stats.coalesced)
	}
}

func TestAttachDataWriterObservesQueueDelayAndWriteDuration(t *testing.T) {
	type writeObservation struct {
		mode     attachOutputMode
		duration time.Duration
		err      error
	}

	queueDelays := make(chan time.Duration, 1)
	writes := make(chan writeObservation, 1)
	started := make(chan struct{})
	release := make(chan struct{})
	closeOnce := sync.Once{}
	releaseOnce := sync.Once{}

	writer := newAttachDataWriter(attachDataWriterConfig{
		SessionID: "braw-observed",
		Log:       slog.New(slog.NewTextHandler(io.Discard, nil)),
		Mode:      attachOutputRaw,
		Telemetry: attachOutputTelemetry{
			observeQueueDelay: func(mode attachOutputMode, duration time.Duration) {
				if mode != attachOutputRaw {
					t.Errorf("queue delay mode = %q, want raw", mode)
				}

				queueDelays <- duration
			},
			observeWrite: func(mode attachOutputMode, duration time.Duration, err error) {
				writes <- writeObservation{mode: mode, duration: duration, err: err}
			},
		},
		writeFrame: func(payload []byte) error {
			if string(payload) != "braw" {
				t.Errorf("payload = %q, want braw", payload)
			}

			closeOnce.Do(func() { close(started) })
			<-release

			return nil
		},
	})

	defer func() {
		releaseOnce.Do(func() { close(release) })
		writer.Close()
		writer.wait()
	}()

	if _, err := writer.Write([]byte("braw")); err != nil {
		t.Fatal(err)
	}

	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("writer did not start observed write")
	}

	select {
	case delay := <-queueDelays:
		if delay < 0 {
			t.Fatalf("queue delay = %v, want non-negative", delay)
		}
	case <-time.After(time.Second):
		t.Fatal("queue delay was not observed")
	}

	releaseOnce.Do(func() { close(release) })

	select {
	case got := <-writes:
		if got.mode != attachOutputRaw {
			t.Fatalf("write mode = %q, want raw", got.mode)
		}

		if got.duration < 0 {
			t.Fatalf("write duration = %v, want non-negative", got.duration)
		}

		if got.err != nil {
			t.Fatalf("write err = %v, want nil", got.err)
		}
	case <-time.After(time.Second):
		t.Fatal("write duration was not observed")
	}
}

type countingWriter struct {
	mu     sync.Mutex
	writes int
	bytes  int
}

func (w *countingWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.writes++
	w.bytes += len(p)

	return len(p), nil
}

func (w *countingWriter) counts() (int, int) {
	w.mu.Lock()
	defer w.mu.Unlock()

	return w.writes, w.bytes
}

func TestGatedDataWriterCoalescesBeforeRelease(t *testing.T) {
	target := &countingWriter{}

	gate := newGatedDataWriter(target)

	chunks := [][]byte{
		[]byte("braw"),
		bytes.Repeat([]byte("c"), 1024*1024),
		[]byte("dreich"),
	}
	for _, chunk := range chunks {
		if _, err := gate.Write(chunk); err != nil {
			t.Fatal(err)
		}
	}

	if writes, bytesWritten := target.counts(); writes != 0 || bytesWritten != 0 {
		t.Fatalf("target before release = (%d writes, %d bytes), want empty", writes, bytesWritten)
	}

	if err := gate.Release(); err != nil {
		t.Fatal(err)
	}

	if writes, bytesWritten := target.counts(); writes != 1 || bytesWritten != 0 {
		t.Fatalf("target after release = (%d writes, %d bytes), want one zero-byte repaint hint", writes, bytesWritten)
	}

	if _, err := gate.Write([]byte("efter release")); err != nil {
		t.Fatal(err)
	}

	if writes, bytesWritten := target.counts(); writes != 2 || bytesWritten != len("efter release") {
		t.Fatalf("target after live write = (%d writes, %d bytes), want delegated live write", writes, bytesWritten)
	}
}

func TestMsgSubFollowThreadFilter(t *testing.T) {
	h := newTestHarness(t)

	// Publish messages in different threads
	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "thread-topic", SenderID: "s1", SenderName: "Agent", Body: "thread-msg", ThreadID: "thread-1"})
	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "thread-topic", SenderID: "s1", SenderName: "Agent", Body: "other-msg", ThreadID: "thread-2"})

	h.sendControl(t, "msg_sub", protocol.MsgSubMsg{
		Stream:   "thread-topic",
		ThreadID: "thread-1",
	})

	env := h.expectType(t, "msg_message")

	var msg Message

	_ = protocol.DecodePayload(env, &msg)

	if msg.ThreadID != "thread-1" {
		t.Errorf("thread_id = %q, want %q", msg.ThreadID, "thread-1")
	}

	h.expectType(t, "msg_done")
}

func TestMsgPubWithThread(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "msg_pub", protocol.MsgPubMsg{
		Stream:   "thread-pub",
		SenderID: "s1",
		Body:     "reply",
		ThreadID: "thread-1",
		ReplyTo:  "msg_abc",
	})

	env := h.expectType(t, "msg_published")

	var msg Message

	_ = protocol.DecodePayload(env, &msg)

	if msg.ThreadID != "thread-1" {
		t.Errorf("thread_id = %q", msg.ThreadID)
	}

	if msg.ReplyTo != "msg_abc" {
		t.Errorf("reply_to = %q", msg.ReplyTo)
	}
}

func TestMsgPubUsesCurrentNameAfterUpdate(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["s1"] = &SessionState{
		ID: "s1", Name: "old-name", Status: StatusRunning,
		Agent: "claude", CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	newName := "new-name"
	if _, err := h.sm.Update("s1", &newName, nil, nil); err != nil {
		t.Fatalf("Update() error = %v", err)
	}

	h.sendControl(t, "msg_pub", protocol.MsgPubMsg{
		Stream:     "test-topic",
		SenderID:   "s1",
		SenderName: "old-name",
		Body:       "hello after name update",
	})

	env := h.expectType(t, "msg_published")

	var msg Message

	_ = protocol.DecodePayload(env, &msg)

	if msg.SenderName != "new-name" {
		t.Errorf("sender_name = %q, want %q", msg.SenderName, "new-name")
	}
}

func TestKickedClientConnectionClosed(t *testing.T) {
	h1 := newTestHarness(t)
	h1.addPTYSession(t, "scunner1", "scunner-kick")

	// First client attaches
	h1.sendControl(t, "attach", protocol.AttachMsg{SessionID: "scunner1"})

	env := h1.readControlMsg(t)
	if env.Type != "attached" {
		t.Fatalf("expected attached, got %q", env.Type)
	}

	// Read from h1 in background so the synchronous net.Pipe doesn't block
	// the kick callback's WriteFrame.
	h1ReadErr := make(chan error, 1)

	go func() {
		for {
			_, err := h1.reader.ReadFrame()
			if err != nil {
				h1ReadErr <- err
				return
			}
		}
	}()

	// Second client connects and attaches to the same session, kicking h1.
	clientConn2, serverConn2 := net.Pipe()
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	go func() {
		defer close(done2)

		HandleConnection(ctx2, serverConn2, ConnOrigin{}, h1.sm, log)
	}()

	writer2 := protocol.NewFrameWriter(clientConn2)
	reader2 := protocol.NewFrameReader(clientConn2)

	data, _ := protocol.EncodeControl("attach", protocol.AttachMsg{SessionID: "scunner1"})
	_ = writer2.WriteFrame(protocol.ChannelControl, data)

	for {
		frame, err := reader2.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}

		if frame.Channel == protocol.ChannelControl {
			env2, _ := protocol.DecodeControl(frame.Payload)
			if env2.Type == "attached" {
				break
			}
		}
	}

	// The kicked client's connection should be closed, causing its reader to
	// return an error. This means the handler exits and stops accepting PTY input.
	select {
	case err := <-h1ReadErr:
		if err == nil {
			t.Fatal("kicked client reader exited without a connection error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("kicked client connection was not closed")
	}

	// The first client's handler should have exited.
	select {
	case <-h1.done:
	case <-time.After(2 * time.Second):
		t.Fatal("kicked client handler did not exit")
	}

	cancel2()

	_ = clientConn2.Close()
	_ = serverConn2.Close()

	<-done2
}

func TestKickedClientInputRejected(t *testing.T) {
	h1 := newTestHarness(t)
	h1.addPTYSession(t, "thrawn1", "thrawn-reject")

	log := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Client A attaches
	h1.sendControl(t, "attach", protocol.AttachMsg{SessionID: "thrawn1"})

	env := h1.readControlMsg(t)
	if env.Type != "attached" {
		t.Fatalf("expected attached, got %q", env.Type)
	}

	// Verify A is the attached client
	if !h1.sm.IsAttachedClient("thrawn1", h1.serverConn) {
		t.Fatal("client A should be the attached client")
	}

	// Drain client A reads in background so kick callback can write.
	go func() {
		for {
			if _, err := h1.reader.ReadFrame(); err != nil {
				return
			}
		}
	}()

	// Client B attaches, kicking client A.
	clientB, serverB := net.Pipe()
	ctxB, cancelB := context.WithCancel(context.Background())

	doneB := make(chan struct{})
	go func() { defer close(doneB); HandleConnection(ctxB, serverB, ConnOrigin{}, h1.sm, log) }()

	writerB := protocol.NewFrameWriter(clientB)
	readerB := protocol.NewFrameReader(clientB)

	data, _ := protocol.EncodeControl("attach", protocol.AttachMsg{SessionID: "thrawn1"})
	_ = writerB.WriteFrame(protocol.ChannelControl, data)

	for {
		frame, err := readerB.ReadFrame()
		if err != nil {
			t.Fatal(err)
		}

		if frame.Channel == protocol.ChannelControl {
			env2, _ := protocol.DecodeControl(frame.Payload)
			if env2.Type == "attached" {
				break
			}
		}
	}

	// Wait for client A's handler to exit.
	select {
	case <-h1.done:
	case <-time.After(2 * time.Second):
		t.Fatal("client A handler did not exit after kick")
	}

	// Client A is no longer the attached client; B is.
	if h1.sm.IsAttachedClient("thrawn1", h1.serverConn) {
		t.Error("client A should no longer be the attached client")
	}

	if !h1.sm.IsAttachedClient("thrawn1", serverB) {
		t.Error("client B should be the attached client")
	}

	cancelB()

	_ = clientB.Close()
	_ = serverB.Close()

	<-doneB
}

func TestAttachSetsLastAttachedAt(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-ts", "bonnie-timestamp")

	before := time.Now().UTC()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "braw-ts"})

	h.expectType(t, "attached")

	h.sm.mu.RLock()
	s := h.sm.state.Sessions["braw-ts"]
	lastAttached := s.LastAttachedAt

	h.sm.mu.RUnlock()

	if lastAttached == nil {
		t.Fatal("LastAttachedAt should be set after attach")
	}

	if lastAttached.Before(before) {
		t.Error("LastAttachedAt is before the attach call")
	}
}

func TestAttachPersistsLastAttachedAt(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "bide-ts", "bide-timestamp")

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "bide-ts"})

	h.expectType(t, "attached")

	h.sm.mu.RLock()
	inMemory := h.sm.state.Sessions["bide-ts"].LastAttachedAt
	h.sm.mu.RUnlock()

	if inMemory == nil {
		t.Fatal("LastAttachedAt should be set after attach")
	}

	reloaded, err := LoadState(h.sm.paths.StateFile)
	if err != nil {
		t.Fatalf("LoadState: %v", err)
	}

	s, ok := reloaded.Sessions["bide-ts"]
	if !ok {
		t.Fatal("session not found in reloaded state")
	}

	if s.LastAttachedAt == nil {
		t.Fatal("LastAttachedAt not persisted to disk")
	}

	if !s.LastAttachedAt.Equal(*inMemory) {
		t.Errorf("persisted LastAttachedAt %v != in-memory %v", s.LastAttachedAt, inMemory)
	}
}

func TestNullPayloadRejected(t *testing.T) {
	types := []struct {
		msgType string
		errText string
	}{
		{"create", "invalid create message"},
		{"attach", "invalid attach message"},
		{"delete", "invalid delete message"},
		{"stop", "invalid stop message"},
		{"update", "invalid update message"},
		{"update_with_model", "invalid update message"},
		{"resume", "invalid resume message"},
		{"logs", "invalid logs message"},
		{"type", "invalid type message"},
		{"msg_pub", "invalid msg_pub message"},
		{"msg_sub", "invalid msg_sub message"},
		{"msg_ack", "invalid msg_ack message"},
		{"msg_topics", "invalid msg_topics message"},
		{"fork", "invalid fork message"},
		{"screen_preview", "invalid screen_preview message"},
		{"screen_snapshot", "invalid screen_snapshot message"},
		{"status", "invalid status message"},
		{"status_report", "invalid status_report"},
		{"command_policy_check", "unsupported control message: command_policy_check"},
	}

	for _, tt := range types {
		t.Run(tt.msgType, func(t *testing.T) {
			h := newTestHarness(t)

			h.sendControl(t, "handshake", protocol.HandshakeMsg{
				Version:      "3.0",
				ClientID:     "test",
				TerminalSize: [2]uint16{80, 24},
				Cwd:          "/tmp",
			})

			h.expectType(t, "handshake_ok")

			nullEnvelope, err := json.Marshal(protocol.Envelope{
				Type:    tt.msgType,
				Payload: json.RawMessage("null"),
			})
			if err != nil {
				t.Fatalf("marshal null envelope: %v", err)
			}

			_ = h.writer.WriteFrame(protocol.ChannelControl, nullEnvelope)

			env := h.expectType(t, "error")

			var errMsg protocol.ErrorMsg

			_ = protocol.DecodePayload(env, &errMsg)

			if errMsg.Message != tt.errText {
				t.Errorf("error message = %q, want %q", errMsg.Message, tt.errText)
			}
		})
	}
}

func TestAttachSwitchSession(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-sw1", "bonnie-one")
	h.addPTYSession(t, "braw-sw2", "bonnie-two")

	// Attach to first session
	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "braw-sw1"})

	h.expectType(t, "attached")

	// Attach to second session (should detach from first)
	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "braw-sw2"})

	env := h.expectType(t, "attached")

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(env, &info)

	if info.ID != "braw-sw2" {
		t.Errorf("attached to %q, want %q", info.ID, "braw-sw2")
	}
}

func TestDiagnostics(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["braw1"] = &SessionState{
		ID: "braw1", Name: "ken-session", Status: StatusRunning,
		Agent: "claude", CreatedAt: time.Now().UTC(),
		WorktreePath: t.TempDir(),
	}
	h.sm.state.Sessions["canny1"] = &SessionState{
		ID: "canny1", Name: "bide-session", Status: StatusStopped,
		Agent: "claude", CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	h.sendControl(t, "diagnostics", struct{}{})

	env := h.expectType(t, "diagnostics")

	var diag protocol.DiagnosticsMsg
	if err := protocol.DecodePayload(env, &diag); err != nil {
		t.Fatal(err)
	}

	if diag.DaemonPID == 0 {
		t.Error("expected non-zero daemon PID")
	}

	if diag.DaemonUptime == "" {
		t.Error("expected non-empty uptime")
	}

	// The handler must stamp the daemon's own version so gr doctor can detect a
	// CLI/daemon mismatch authoritatively (issue #945). Assert it's populated so
	// the population can't silently regress.
	if diag.DaemonVersion == "" {
		t.Error("expected non-empty daemon version")
	}

	if diag.DaemonCommit == "" {
		t.Error("expected non-empty daemon commit")
	}

	if diag.TerminalBackend != grpty.TerminalBackend() {
		t.Errorf("terminal backend = %q, want %q", diag.TerminalBackend, grpty.TerminalBackend())
	}

	if diag.Fleet.Total != 2 {
		t.Errorf("fleet total = %d, want 2", diag.Fleet.Total)
	}

	if len(diag.Sessions) != 2 {
		t.Errorf("session diagnostics = %d, want 2", len(diag.Sessions))
	}

	for _, sd := range diag.Sessions {
		if sd.ID == "braw1" {
			if !sd.WorktreeExists {
				t.Error("expected worktree to exist for braw1")
			}
		}
	}
}

func TestDiagnosticsEmpty(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "diagnostics", struct{}{})

	env := h.expectType(t, "diagnostics")

	var diag protocol.DiagnosticsMsg
	if err := protocol.DecodePayload(env, &diag); err != nil {
		t.Fatal(err)
	}

	if diag.Fleet.Total != 0 {
		t.Errorf("fleet total = %d, want 0", diag.Fleet.Total)
	}

	if len(diag.Sessions) != 0 {
		t.Errorf("session diagnostics = %d, want 0", len(diag.Sessions))
	}
}

func newTestHarnessWithConfig(t *testing.T, cfg *config.Config) *testHarness {
	t.Helper()

	tmpDir := os.TempDir()

	dir, err := os.MkdirTemp(tmpDir, t.Name())
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		for range 5 {
			if err := os.RemoveAll(dir); err == nil {
				return
			}

			time.Sleep(50 * time.Millisecond)
		}
	})

	paths := config.Paths{
		StateFile:  filepath.Join(dir, "state.json"),
		LogDir:     filepath.Join(dir, "logs"),
		DataDir:    filepath.Join(dir, "data"),
		MessagesDB: filepath.Join(dir, "messages.db"),
	}
	_ = os.MkdirAll(paths.LogDir, 0o700)
	_ = os.MkdirAll(paths.DataDir, 0o700)

	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	sm := NewSessionManager(cfg, paths, log)
	sm.upgradeCh = make(chan *upgradeRequest, 1)

	msgStore, err := NewMsgStore(paths.MessagesDB)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = msgStore.Close() })

	sm.messages = msgStore

	clientConn, serverConn := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())

	h := &testHarness{
		sm:         sm,
		conn:       clientConn,
		serverConn: serverConn,
		reader:     protocol.NewFrameReader(clientConn),
		writer:     protocol.NewFrameWriter(clientConn),
		cancel:     cancel,
		done:       make(chan struct{}),
	}

	go func() {
		defer close(h.done)

		HandleConnection(ctx, serverConn, ConnOrigin{}, sm, log)
	}()

	t.Cleanup(func() {
		cancel()

		_ = clientConn.Close()
		_ = serverConn.Close()

		<-h.done
	})

	return h
}

// assertAttachAutoResumes verifies that attaching to a session in the given
// non-running status auto-resumes it: the daemon returns an "attached" message
// with running status and a live PTY.
func assertAttachAutoResumes(t *testing.T, name string, status SessionStatus) {
	t.Helper()

	cfg := config.Default()
	cfg.Agents["test"] = config.Agent{
		NonInteractiveArgs: []string{},
		Command:            "sleep",
		Args:               []string{"300"},
		ResumeArgs:         []string{"300"},
	}

	h := newTestHarnessWithConfig(t, cfg)
	h.sm.sandboxResolver = func(string) (bool, error) { return false, nil }
	workDir := t.TempDir()

	h.sm.mu.Lock()
	h.sm.state.Sessions["s1"] = &SessionState{
		ID:           "s1",
		Name:         name,
		Agent:        "test",
		Status:       status,
		WorktreePath: workDir,
		CreatedAt:    time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "s1"})

	env := h.expectType(t, "attached")

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(env, &info)

	if info.Status != "running" {
		t.Errorf("status = %q, want running", info.Status)
	}

	if ptySess, ok := h.sm.GetPTY("s1"); ok {
		t.Cleanup(func() {
			_ = ptySess.Kill()
			<-ptySess.Done()
			ptySess.Close()
		})
	} else {
		t.Error("expected PTY to exist after auto-resume attach")
	}
}

func TestAttachAutoResumesStoppedSession(t *testing.T) {
	assertAttachAutoResumes(t, "stopped-test", StatusStopped)
}

func TestAttachAutoResumesErroredSession(t *testing.T) {
	assertAttachAutoResumes(t, "errored-test", StatusErrored)
}

// assertAttachStatusError seeds a session in the given transient status and
// asserts that attaching to it is rejected with an error mentioning wantMsg.
func assertAttachStatusError(t *testing.T, name string, status SessionStatus, wantMsg string) {
	t.Helper()

	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["s1"] = &SessionState{
		ID:        "s1",
		Name:      name,
		Agent:     "claude",
		Status:    status,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "s1"})

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, wantMsg) {
		t.Errorf("error = %q, want it to mention %q", e.Message, wantMsg)
	}
}

func TestAttachCreatingSessionReturnsStatusError(t *testing.T) {
	assertAttachStatusError(t, "creating-test", StatusCreating, "being created")
}

func TestAttachDeletingSessionReturnsStatusError(t *testing.T) {
	assertAttachStatusError(t, "deleting-test", StatusDeleting, "being deleted")
}

func TestResumeForInbox_SkipsNonStoppedSession(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "braw-running", "braw-session")

	h.sm.notifyInbox("braw-running", "sender", "Sender", false)

	sess, ok := h.sm.Get("braw-running")
	if !ok {
		t.Fatal("session should still exist")
	}

	if sess.Status != StatusRunning {
		t.Errorf("status = %q, want %q — running sessions should not be affected", sess.Status, StatusRunning)
	}
}

func TestResumeForInbox_SkipsMissingSession(t *testing.T) {
	h := newTestHarness(t)

	// Should not panic when session doesn't exist
	h.sm.resumeForInbox("nonexistent", "sender", "Sender", false)
}

func TestResumeForInbox_AttemptsResumeForStoppedSession(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["bide-stopped"] = &SessionState{
		ID:     "bide-stopped",
		Name:   "bide",
		Agent:  "claude",
		Status: StatusStopped,
	}
	h.sm.mu.Unlock()

	h.sm.resumeForInbox("bide-stopped", "sender", "Sender", false)

	sess, ok := h.sm.Get("bide-stopped")
	if !ok {
		t.Fatal("session should still exist")
	}
	// Resume may succeed or fail depending on agent binary availability.
	// Either way it should not panic or leave the session in a bad state.
	if sess.Status != StatusRunning && sess.Status != StatusStopped {
		t.Errorf("status = %q, want running or stopped", sess.Status)
	}
}

func (h *testHarness) sendControlWithToken(t *testing.T, msgType string, payload any, token string) {
	t.Helper()

	data, err := protocol.EncodeControlWithToken(msgType, payload, token)
	if err != nil {
		t.Fatal(err)
	}

	if err := h.writer.WriteFrame(protocol.ChannelControl, data); err != nil {
		t.Fatal(err)
	}
}

func (h *testHarness) addAuthenticatedSession(t *testing.T, id, name, token string) {
	t.Helper()
	h.sm.mu.Lock()
	h.sm.state.Sessions[id] = &SessionState{
		ID:        id,
		Name:      name,
		Agent:     "claude",
		Status:    StatusRunning,
		Token:     token,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.tokenIndex[token] = id
	h.sm.mu.Unlock()
}

func TestMsgInboxReadUnread(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "bonnie-inbox", "bonnie", "tok-bonnie")

	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "inbox:bonnie-inbox", SenderID: "glen-sender", SenderName: "Glen", Body: "braw tidings"})

	h.sendControlWithToken(t, "msg_inbox", protocol.MsgInboxMsg{
		OnlyUnread: true,
	}, "tok-bonnie")

	env := h.expectType(t, "msg_message")

	var m Message

	_ = protocol.DecodePayload(env, &m)

	if m.Body != "braw tidings" {
		t.Errorf("body = %q, want %q", m.Body, "braw tidings")
	}

	h.expectType(t, "msg_done")
}

func TestMsgInboxRequiresAuth(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "msg_inbox", protocol.MsgInboxMsg{})

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, "authenticated") {
		t.Errorf("error = %q, want mention of 'authenticated'", e.Message)
	}
}

func TestMsgInboxWithAck(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "canny-inbox", "canny", "tok-canny")

	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "inbox:canny-inbox", SenderID: "sender", SenderName: "Sender", Body: "first blether"})

	h.sendControlWithToken(t, "msg_inbox", protocol.MsgInboxMsg{
		OnlyUnread: true,
		Ack:        true,
	}, "tok-canny")

	h.readControlMsg(t) // msg_message
	h.readControlMsg(t) // msg_done
	h.sm.mu.RLock()
	leaseCount, nextLeaseID := len(h.sm.mutationLeases), h.sm.mutationNextID
	h.sm.mu.RUnlock()

	if leaseCount != 0 || nextLeaseID != 1 {
		t.Fatalf("immediate inbox ACK leases = active %d, allocated %d; want active 0, allocated 1", leaseCount, nextLeaseID)
	}

	h.sendControlWithToken(t, "msg_inbox", protocol.MsgInboxMsg{
		OnlyUnread: true,
	}, "tok-canny")

	h.expectType(t, "msg_done")
}

func TestMsgSubRejectsInboxForAuthenticatedAgent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "thrawn-sub", "thrawn", "tok-thrawn")

	h.sendControlWithToken(t, "msg_sub", protocol.MsgSubMsg{
		Stream: "inbox:thrawn-sub",
	}, "tok-thrawn")

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, "msg inbox") {
		t.Errorf("error = %q, want mention of 'msg inbox'", e.Message)
	}
}

func TestMsgAckRejectsInboxForAuthenticatedAgent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "fash-ack", "fash", "tok-fash")

	h.sendControlWithToken(t, "msg_ack", protocol.MsgAckMsg{
		Stream:     "inbox:fash-ack",
		Subscriber: "fash-ack",
	}, "tok-fash")

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, "msg inbox") {
		t.Errorf("error = %q, want mention of 'msg inbox'", e.Message)
	}
}

func TestMsgTopicsFiltersInboxForAuthenticatedAgent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "ken-topics", "ken", "tok-ken")

	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "inbox:ken-topics", SenderID: "sender", SenderName: "Sender", Body: "private"})
	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "blether-public", SenderID: "sender", SenderName: "Sender", Body: "public"})

	h.sendControlWithToken(t, "msg_topics", protocol.MsgTopicsMsg{}, "tok-ken")

	env := h.expectType(t, "msg_topics_list")

	var resp struct {
		Streams []StreamInfo `json:"streams"`
	}

	_ = protocol.DecodePayload(env, &resp)

	for _, s := range resp.Streams {
		if strings.HasPrefix(s.Name, "inbox:") {
			t.Errorf("inbox stream %q should be filtered from topics for authenticated agents", s.Name)
		}
	}

	found := false

	for _, s := range resp.Streams {
		if s.Name == "blether-public" {
			found = true
		}
	}

	if !found {
		names := make([]string, len(resp.Streams))
		for i, s := range resp.Streams {
			names[i] = s.Name
		}

		t.Errorf("expected blether-public in topics, got %v", names)
	}
}

// setParent sets a session's ParentID under lock (test helper for #568 auth tests).
func (h *testHarness) setParent(t *testing.T, id, parentID string) {
	t.Helper()
	h.sm.mu.Lock()
	defer h.sm.mu.Unlock()

	s, ok := h.sm.state.Sessions[id]
	if !ok {
		t.Fatalf("session %q not in state", id)
	}

	s.ParentID = parentID
}

func (h *testHarness) parentOf(t *testing.T, id string) string {
	t.Helper()

	h.sm.mu.RLock()
	defer h.sm.mu.RUnlock()

	s, ok := h.sm.state.Sessions[id]
	if !ok {
		t.Fatalf("session %q not in state", id)
	}

	return s.ParentID
}

// #568: an authenticated session must not be able to adopt an unrelated session
// as its child via update — doing so would manufacture a descendant
// relationship and bypass the descendant-based auth model.
func TestUpdateRejectsUnauthorizedReparent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "thrawn", "thrawn", "tok-thrawn")
	h.addAuthenticatedSession(t, "scunner", "scunner", "tok-scunner")

	// thrawn tries to adopt the unrelated scunner as its own child.
	parent := "thrawn"
	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "scunner",
		ParentID:  &parent,
	}, "tok-thrawn")

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, "not authorized") {
		t.Errorf("error = %q, want 'not authorized'", e.Message)
	}

	if got := h.parentOf(t, "scunner"); got != "" {
		t.Errorf("scunner ParentID = %q, want unchanged (empty)", got)
	}
}

// #568: a session may rearrange sessions within its own subtree.
func TestUpdateAllowsReparentingWithinOwnSubtree(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "ben", "ben", "tok-ben")
	h.addAuthenticatedSession(t, "bairn", "bairn", "tok-bairn")
	h.addAuthenticatedSession(t, "wee-bairn", "wee-bairn", "tok-wee")
	h.setParent(t, "bairn", "ben")
	h.setParent(t, "wee-bairn", "ben")

	// ben moves wee-bairn under bairn — both are within ben's subtree.
	parent := "bairn"
	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "wee-bairn",
		ParentID:  &parent,
	}, "tok-ben")

	env := h.readControlMsg(t)
	if env.Type != "updated" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(env, &e)
		t.Fatalf("expected updated, got %q (%s)", env.Type, e.Message)
	}

	if got := h.parentOf(t, "wee-bairn"); got != "bairn" {
		t.Errorf("wee-bairn ParentID = %q, want bairn", got)
	}
}

// #568: a session must not be able to graft one of its own sessions under an
// unrelated parent it has no authority over.
func TestUpdateRejectsAdoptingUnrelatedParent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "ben", "ben", "tok-ben")
	h.addAuthenticatedSession(t, "bairn", "bairn", "tok-bairn")
	h.addAuthenticatedSession(t, "scunner", "scunner", "tok-scunner")
	h.setParent(t, "bairn", "ben")

	// ben owns bairn (target ok) but tries to set its parent to the unrelated
	// scunner (new parent not authorized).
	parent := "scunner"
	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "bairn",
		ParentID:  &parent,
	}, "tok-ben")

	h.expectType(t, "error")

	if got := h.parentOf(t, "bairn"); got != "ben" {
		t.Errorf("bairn ParentID = %q, want unchanged (ben)", got)
	}
}

// #568: the orchestrator is the fleet control plane and may reparent any
// session under any parent.
func TestUpdateAllowsOrchestratorReparent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "orch", "orchestrator", "tok-orch")
	h.addAuthenticatedSession(t, "thrawn", "thrawn", "tok-thrawn")
	h.addAuthenticatedSession(t, "scunner", "scunner", "tok-scunner")
	h.sm.mu.Lock()
	h.sm.state.Sessions["orch"].SystemKind = SystemKindOrchestrator
	h.sm.mu.Unlock()

	// The orchestrator grafts one unrelated session under another unrelated
	// session — neither the target nor the new parent is the caller, so this
	// only succeeds via the orchestrator's new-parent exemption.
	parent := "scunner"
	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "thrawn",
		ParentID:  &parent,
	}, "tok-orch")

	env := h.readControlMsg(t)
	if env.Type != "updated" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(env, &e)
		t.Fatalf("expected updated, got %q (%s)", env.Type, e.Message)
	}

	if got := h.parentOf(t, "thrawn"); got != "scunner" {
		t.Errorf("thrawn ParentID = %q, want scunner", got)
	}
}

// #568: clearing a parent removes the session from its ancestors' authority, so
// a regular authenticated session must not be able to orphan itself (or a
// descendant) to escape its parent's control.
func TestUpdateRejectsSelfOrphan(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "ben", "ben", "tok-ben")
	h.addAuthenticatedSession(t, "bairn", "bairn", "tok-bairn")
	h.setParent(t, "bairn", "ben")

	// bairn tries to orphan itself out of ben's subtree.
	empty := ""
	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "bairn",
		ParentID:  &empty,
	}, "tok-bairn")

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, "not authorized") {
		t.Errorf("error = %q, want 'not authorized'", e.Message)
	}

	if got := h.parentOf(t, "bairn"); got != "ben" {
		t.Errorf("bairn ParentID = %q, want unchanged (ben)", got)
	}
}

// #568: the orchestrator may orphan any session.
func TestUpdateAllowsOrchestratorOrphan(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "orch", "orchestrator", "tok-orch")
	h.addAuthenticatedSession(t, "bairn", "bairn", "tok-bairn")
	h.addAuthenticatedSession(t, "ben", "ben", "tok-ben")
	h.setParent(t, "bairn", "ben")
	h.sm.mu.Lock()
	h.sm.state.Sessions["orch"].SystemKind = SystemKindOrchestrator
	h.sm.mu.Unlock()

	empty := ""
	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "bairn",
		ParentID:  &empty,
	}, "tok-orch")

	env := h.readControlMsg(t)
	if env.Type != "updated" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(env, &e)
		t.Fatalf("expected updated, got %q (%s)", env.Type, e.Message)
	}

	if got := h.parentOf(t, "bairn"); got != "" {
		t.Errorf("bairn ParentID = %q, want cleared", got)
	}
}

// #568: the user CLI (unauthenticated) may orphan any session.
func TestUpdateAllowsHumanOrphan(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "bairn", "bairn", "tok-bairn")
	h.addAuthenticatedSession(t, "ben", "ben", "tok-ben")
	h.setParent(t, "bairn", "ben")

	empty := ""
	h.sendControl(t, "update", protocol.UpdateMsg{
		SessionID: "bairn",
		ParentID:  &empty,
	})

	env := h.readControlMsg(t)
	if env.Type != "updated" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(env, &e)
		t.Fatalf("expected updated, got %q (%s)", env.Type, e.Message)
	}

	if got := h.parentOf(t, "bairn"); got != "" {
		t.Errorf("bairn ParentID = %q, want cleared", got)
	}
}

func TestUpdateOrphanRejectsHumanCaller(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "ben", "ben", "tok-ben")
	h.addAuthenticatedSession(t, "bairn", "bairn", "tok-bairn")
	h.setParent(t, "bairn", "ben")

	h.sendControl(t, "update", protocol.UpdateMsg{
		SessionID: "bairn",
		Orphan:    true,
	})

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, "direct parent") {
		t.Errorf("error = %q, want direct-parent guidance", e.Message)
	}

	if got := h.parentOf(t, "bairn"); got != "ben" {
		t.Errorf("bairn ParentID = %q, want unchanged (ben)", got)
	}
}

func TestUpdateOrphanAllowsDirectParent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "ben", "ben", "tok-ben")
	h.addAuthenticatedSession(t, "bairn", "bairn", "tok-bairn")
	h.setParent(t, "bairn", "ben")

	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "bairn",
		Orphan:    true,
	}, "tok-ben")

	env := h.readControlMsg(t)
	if env.Type != "updated" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(env, &e)
		t.Fatalf("expected updated, got %q (%s)", env.Type, e.Message)
	}

	if got := h.parentOf(t, "bairn"); got != "" {
		t.Errorf("bairn ParentID = %q, want cleared", got)
	}
}

func TestUpdateOrphanRejectsNonParent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "ben", "ben", "tok-ben")
	h.addAuthenticatedSession(t, "bairn", "bairn", "tok-bairn")
	h.addAuthenticatedSession(t, "scunner", "scunner", "tok-scunner")
	h.setParent(t, "bairn", "ben")

	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "bairn",
		Orphan:    true,
	}, "tok-scunner")

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, "not authorized") {
		t.Errorf("error = %q, want 'not authorized'", e.Message)
	}

	if got := h.parentOf(t, "bairn"); got != "ben" {
		t.Errorf("bairn ParentID = %q, want unchanged (ben)", got)
	}
}

func TestUpdateOrphanRejectsAncestorThatIsNotDirectParent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "ben", "ben", "tok-ben")
	h.addAuthenticatedSession(t, "bairn", "bairn", "tok-bairn")
	h.addAuthenticatedSession(t, "wee-bairn", "wee-bairn", "tok-wee")
	h.setParent(t, "bairn", "ben")
	h.setParent(t, "wee-bairn", "bairn")

	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "wee-bairn",
		Orphan:    true,
	}, "tok-ben")

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, "direct parent") {
		t.Errorf("error = %q, want direct-parent guidance", e.Message)
	}

	if got := h.parentOf(t, "wee-bairn"); got != "bairn" {
		t.Errorf("wee-bairn ParentID = %q, want unchanged (bairn)", got)
	}
}

func TestUpdateOrphanRejectsParentIDCombination(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "ben", "ben", "tok-ben")
	h.addAuthenticatedSession(t, "bairn", "bairn", "tok-bairn")
	h.setParent(t, "bairn", "ben")

	empty := ""
	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "bairn",
		ParentID:  &empty,
		Orphan:    true,
	}, "tok-ben")

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, "cannot be combined") {
		t.Errorf("error = %q, want mutual exclusion guidance", e.Message)
	}

	if got := h.parentOf(t, "bairn"); got != "ben" {
		t.Errorf("bairn ParentID = %q, want unchanged (ben)", got)
	}
}

// #568: rename-only updates (no ParentID) are still gated by the target check —
// a session cannot rename an unrelated session.
func TestUpdateRejectsRenameOnlyUnrelated(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "thrawn", "thrawn", "tok-thrawn")
	h.addAuthenticatedSession(t, "scunner", "scunner", "tok-scunner")

	newName := "bonnie"
	h.sendControlWithToken(t, "update", protocol.UpdateMsg{
		SessionID: "scunner",
		Name:      &newName,
	}, "tok-thrawn")

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, "not authorized") {
		t.Errorf("error = %q, want 'not authorized'", e.Message)
	}
}

// #568: the user CLI (unauthenticated connection) retains unrestricted access.
func TestUpdateAllowsHumanReparent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "thrawn", "thrawn", "tok-thrawn")
	h.addAuthenticatedSession(t, "scunner", "scunner", "tok-scunner")

	// No token = user CLI.
	parent := "scunner"
	h.sendControl(t, "update", protocol.UpdateMsg{
		SessionID: "thrawn",
		ParentID:  &parent,
	})

	env := h.readControlMsg(t)
	if env.Type != "updated" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(env, &e)
		t.Fatalf("expected updated, got %q (%s)", env.Type, e.Message)
	}

	if got := h.parentOf(t, "thrawn"); got != "scunner" {
		t.Errorf("thrawn ParentID = %q, want scunner", got)
	}
}

// This file adds handler-dispatch tests for control messages that were not
// otherwise exercised: repo listing, status summaries, session metadata, session
// status queries, hook reports, restart/interrupt, conversation reads, fork /
// migrate payload validation, config reload, the scenario
// lifecycle messages, and the unsupported-message fallthrough. Each test drives
// HandleConnection through the net.Pipe harness with a constructed protocol
// message and asserts the reply type, so it protects the real success and
// error paths rather than padding line counts.

// sendWrongShapePayload sends a control message whose payload is syntactically
// valid JSON but cannot decode into the handler's target struct (a bare JSON
// string). This forces the *per-case* DecodePayload branch (e.g. "invalid star
// message") to fire, rather than the global malformed-frame gate that an
// unparseable frame would hit. A raw `{bad` payload cannot be used here because
// json.Marshal rejects it and yields an empty frame, which never reaches the
// per-case branch.
func (h *testHarness) sendWrongShapePayload(t *testing.T, msgType string) {
	t.Helper()

	raw, err := json.Marshal(protocol.Envelope{Type: msgType, Payload: json.RawMessage(`"scunner"`)})
	if err != nil {
		t.Fatalf("marshal envelope for %q: %v", msgType, err)
	}

	if err := h.writer.WriteFrame(protocol.ChannelControl, raw); err != nil {
		t.Fatal(err)
	}
}

// expectError reads the next control message, asserts it is an error, and
// checks the message contains wantSubstr — so a test can't pass by tripping a
// different error path than the one it targets.
func (h *testHarness) expectError(t *testing.T, wantSubstr string) {
	t.Helper()

	env := h.expectType(t, "error")

	var e protocol.ErrorMsg

	_ = protocol.DecodePayload(env, &e)

	if !strings.Contains(e.Message, wantSubstr) {
		t.Fatalf("error message = %q, want substring %q", e.Message, wantSubstr)
	}
}

// expectType reads the next control message, asserts its type matches want, and
// returns the envelope so callers can decode the payload further.
func (h *testHarness) expectType(t *testing.T, want string) protocol.Envelope {
	t.Helper()

	env := h.readControlMsg(t)
	if env.Type != want {
		t.Fatalf("expected %q, got %q", want, env.Type)
	}

	return env
}

// --- unsupported / fallthrough -------------------------------------------

func TestCoverUnsupportedMessage(t *testing.T) {
	for _, msgType := range []string{
		"wheesht_unknown", "star", "unstar",
		"mcp_connect", "mcp_list", "mcp_restart", "mcp_logs",
	} {
		t.Run(msgType, func(t *testing.T) {
			h := newTestHarness(t)
			h.sendControl(t, msgType, struct{}{})
			h.expectError(t, "unsupported control message")
		})
	}
}

// --- repo_list ------------------------------------------------------------

func TestCoverRepoList(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "repo_list", struct{}{})

	h.expectType(t, "repo_list")
}

// --- diagnostics ----------------------------------------------------------

func TestCoverDiagnostics(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "diagnostics", struct{}{})

	env := h.expectType(t, "diagnostics")

	var d protocol.DiagnosticsMsg

	_ = protocol.DecodePayload(env, &d)

	if d.DaemonPID == 0 {
		t.Error("expected a non-zero daemon PID in diagnostics")
	}
}

func TestInvalidPayloads(t *testing.T) {
	cases := []struct {
		msgType string
		wantErr string
	}{
		{"command_policy_check", "unsupported control message: command_policy_check"},
		{"set_status", "invalid set_status message"},
		{"status", "invalid status message"},
		{"status_report", "invalid status_report"},
		{"update", "invalid update message"},
		{"interrupt", "invalid interrupt message"},
		{"restart", "invalid restart message"},
		{"msg_conversation", "invalid msg_conversation message"},
		{"fork", "invalid fork message"},
		{"migrate", "invalid migrate message"},
		{"scenario_start", "invalid scenario_start message"},
		{"scenario_status", "invalid scenario_status message"},
		{"scenario_stop", "invalid scenario_stop message"},
		{"scenario_delete", "invalid scenario_delete message"},
		{"scenario_resume", "invalid scenario_resume message"},
		{"scenario_add", "invalid scenario_add message"},
		{"todo_add", "invalid todo_add message"},
		{"todo_list", "invalid todo_list message"},
		{"todo_claim", "invalid todo_claim message"},
		{"todo_transition", "invalid todo_transition message"},
		{"todo_update", "invalid todo_update message"},
		{"todo_assign", "invalid todo_assign message"},
		{"todo_remove", "invalid todo_remove message"},
		{"todo_export", "invalid todo_export message"},
	}

	for _, tc := range cases {
		t.Run(tc.msgType, func(t *testing.T) {
			h := newTestHarness(t)

			h.sendWrongShapePayload(t, tc.msgType)

			h.expectError(t, tc.wantErr)
		})
	}
}

// TestNotFounds exercises the not-found error path for control messages that
// target a nonexistent session or scenario. Each row is sent by the local
// human (no token), which passes any authorization gate and reaches the
// operation lookup, which then fails because the target does not exist.
func TestNotFounds(t *testing.T) {
	cases := []struct {
		name    string
		msgType string
		payload any
		wantErr string
	}{
		{"set_status", "set_status", protocol.SetStatusMsg{SessionID: "haar", Text: "nae session"}, "not found"},
		{"set_status_clear", "set_status", protocol.SetStatusMsg{SessionID: "haar", Clear: true}, "not found"},
		{"status", "status", protocol.StatusRequestMsg{SessionID: "haar"}, "not found"},
		{"update", "update", protocol.UpdateMsg{SessionID: "haar"}, "not found"},
		{"interrupt", "interrupt", protocol.InterruptMsg{SessionID: "haar"}, "no live process to interrupt"},
		{"restart", "restart", protocol.RestartMsg{SessionID: "haar"}, "not found"},
		{"restart_children", "restart", protocol.RestartMsg{SessionID: "haar", Children: true}, "not found"},
		{"scenario_status", "scenario_status", protocol.ScenarioStatusMsg{Name: "haar-strath"}, "not found"},
		{"scenario_stop", "scenario_stop", protocol.ScenarioStopMsg{Name: "haar-strath"}, "not found"},
		{"scenario_delete", "scenario_delete", protocol.ScenarioDeleteMsg{Name: "haar-strath"}, "not found"},
		{"scenario_resume", "scenario_resume", protocol.ScenarioResumeMsg{Name: "haar-strath"}, "not found"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHarness(t)

			h.sendControl(t, tc.msgType, tc.payload)

			h.expectError(t, tc.wantErr)
		})
	}
}

// --- set_status -----------------------------------------------------------

func TestCoverSetStatusSetAndClear(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["ken1"] = &SessionState{
		ID: "ken1", Name: "ken-lad", Status: StatusRunning,
		Agent: "claude", CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	// Set a summary.
	h.sendControl(t, "set_status", protocol.SetStatusMsg{SessionID: "ken1", Text: "workin awa"})

	h.expectType(t, "status_set")

	h.sm.mu.RLock()
	got := h.sm.state.Sessions["ken1"].SummaryText
	h.sm.mu.RUnlock()

	if got != "workin awa" {
		t.Errorf("summary text = %q, want %q", got, "workin awa")
	}

	// Clear it.
	h.sendControl(t, "set_status", protocol.SetStatusMsg{SessionID: "ken1", Clear: true})

	h.expectType(t, "status_set")

	h.sm.mu.RLock()
	got = h.sm.state.Sessions["ken1"].SummaryText
	h.sm.mu.RUnlock()

	if got != "" {
		t.Errorf("summary text after clear = %q, want empty", got)
	}
}

func TestCoverSetStatusForcedToOwnSession(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "canny-own", "canny", "tok-canny")

	// An authenticated session's set_status is forced onto its own session ID,
	// even if it names a different target.
	h.sendControlWithToken(t, "set_status", protocol.SetStatusMsg{
		SessionID: "some-other", Text: "mine",
	}, "tok-canny")

	h.expectType(t, "status_set")

	h.sm.mu.RLock()
	got := h.sm.state.Sessions["canny-own"].SummaryText
	h.sm.mu.RUnlock()

	if got != "mine" {
		t.Errorf("summary applied to wrong session; own session text = %q", got)
	}
}

// --- status (session status query) ---------------------------------------

func TestCoverStatusResponse(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.cfg.DependencyHealth.Enabled = true
	h.sm.cfg.DependencyHealth.Services = []dependencyhealth.Service{{Name: "github", Global: true}}
	h.sm.state.DependencyHealth.Services["github"] = dependencyhealth.ServiceState{
		ObservedState: dependencyhealth.Down, SourceHealth: dependencyhealth.Fresh,
	}
	h.sm.mu.Unlock()

	h.sm.mu.Lock()
	h.sm.state.Sessions["ken2"] = &SessionState{
		ID: "ken2", Name: "ken-status", Status: StatusRunning,
		Agent: "claude", CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "inbox:ken2", SenderID: "brae-sender", SenderName: "Brae", Body: "unread bide"})

	h.sendControl(t, "status", protocol.StatusRequestMsg{SessionID: "ken2"})

	env := h.expectType(t, "status_response")

	var resp protocol.StatusResponseMsg

	_ = protocol.DecodePayload(env, &resp)

	if resp.Session.ID != "ken2" {
		t.Errorf("session id = %q, want ken2", resp.Session.ID)
	}

	if resp.UnreadCount != 1 {
		t.Errorf("unread count = %d, want 1", resp.UnreadCount)
	}

	if len(resp.Fleet.DependencyHealth) != 1 || resp.Fleet.DependencyHealth[0].Name != "github" {
		t.Fatalf("status dependency health = %+v, want github", resp.Fleet.DependencyHealth)
	}
}

// --- status_report --------------------------------------------------------

func TestCoverStatusReport(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "kirk-rep", "kirk", "tok-kirk")

	// A real hook event drives the session's agent status and tool name, not
	// just the ack — so the test would catch HandleHookReport being skipped.
	h.sendControlWithToken(t, "status_report", protocol.StatusReportMsg{
		SessionID: "kirk-rep",
		Event:     "PreToolUse",
		ToolName:  "Edit",
	}, "tok-kirk")

	h.expectType(t, "status_reported")

	h.sm.mu.RLock()
	sess := h.sm.state.Sessions["kirk-rep"]
	agentStatus, toolName := sess.AgentStatus, sess.HookToolName

	h.sm.mu.RUnlock()

	if agentStatus != "active" {
		t.Errorf("agent status = %q, want active", agentStatus)
	}

	if toolName != "Edit" {
		t.Errorf("hook tool name = %q, want Edit", toolName)
	}
}

// --- starred update -------------------------------------------------------

func TestCoverUpdateStarred(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["bonnie-star"] = &SessionState{
		ID: "bonnie-star", Name: "bonnie", Status: StatusRunning,
		Agent: "claude", CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	for _, starred := range []bool{true, false} {
		h.sendControl(t, "update", protocol.UpdateMsg{SessionID: "bonnie-star", Starred: &starred})

		env := h.expectType(t, "updated")

		var result protocol.UpdateResultMsg
		if err := protocol.DecodePayload(env, &result); err != nil {
			t.Fatalf("DecodePayload() error = %v", err)
		}

		if result.SessionID != "bonnie-star" || result.Name != "bonnie" || result.ParentID != "" || result.Starred != starred {
			t.Errorf("result = %+v, want persisted starred=%t state", result, starred)
		}
	}
}

// --- interrupt ------------------------------------------------------------

// --- restart --------------------------------------------------------------

// --- msg_conversation -----------------------------------------------------

func TestCoverMsgConversation(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["blether-sess"] = &SessionState{
		ID: "blether-sess", Name: "blether", Status: StatusRunning,
		Agent: "claude", CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	// A message in the session's inbox should appear in its conversation.
	_, _ = h.sm.messages.Publish(PublishOpts{Stream: "inbox:blether-sess", SenderID: "glen-sender", SenderName: "Glen", Body: "haud on", NoReply: true})

	h.sendControl(t, "msg_conversation", protocol.MsgConversationMsg{SessionID: "blether-sess"})

	env := h.expectType(t, "msg_conversation_list")

	var resp protocol.MsgConversationListMsg

	_ = protocol.DecodePayload(env, &resp)

	if len(resp.Messages) == 0 {
		t.Fatal("expected at least one conversation message")
	}

	if !resp.Messages[0].NoReply {
		t.Error("conversation response dropped no_reply metadata")
	}
}

func TestCoverMsgConversationOversizedLimit(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["skelf-sess"] = &SessionState{
		ID: "skelf-sess", Name: "skelf", Status: StatusRunning,
		Agent: "claude", CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	// Exercises the oversized-limit clamp branch (limit > maxConversationLimit):
	// the request must still succeed rather than be rejected for asking too much.
	h.sendControl(t, "msg_conversation", protocol.MsgConversationMsg{
		SessionID: "skelf-sess", Limit: 999999,
	})

	h.expectType(t, "msg_conversation_list")
}

// --- fork / migrate payload validation ------------------------------------

// --- reload ---------------------------------------------------------------

func TestCoverReloadLocalHuman(t *testing.T) {
	h := newTestHarness(t)

	// Point at a nonexistent config file so the reload deterministically falls
	// back to defaults (which match the harness config) instead of reading the
	// developer's real ~/.config/graith/config.toml.
	h.sm.configFile = filepath.Join(t.TempDir(), "nae.toml")

	h.sendControl(t, "reload", struct{}{})

	h.expectType(t, "reloaded")
}

func TestCoverReloadReportsInterfaceTailscaleUnavailableAsDegraded(t *testing.T) {
	h := newTestHarness(t)
	factory := &fakeRemoteFactory{
		failMode: "interface",
		failErr:  errors.New("tailscale status (is tailscaled running?): dial unix /var/run/tailscaled.socket: connect: no such file or directory"),
	}

	h.sm.configReloadMu.Lock()
	h.sm.remote = newRemoteController(t.Context(), h.sm, h.sm.paths.DataDir)
	h.sm.remote.newListener = factory.new
	h.sm.configReloadMu.Unlock()

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	h.sm.configFile = cfgPath

	const cfg = `
branch_prefix = "canny/"

[remote]
enabled = true
mode = "interface"
port = 4823
`
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	h.sendControl(t, "reload", struct{}{})

	env := h.expectType(t, "reloaded")

	var result protocol.ReloadedMsg
	if err := protocol.DecodePayload(env, &result); err != nil {
		t.Fatalf("DecodePayload() error = %v", err)
	}

	if !result.Applied || !result.RemoteDegraded || result.RemoteState != "closed" {
		t.Fatalf("reload result = %+v, want applied with closed remote degradation", result)
	}

	if !strings.Contains(result.RemoteDegradedReason, "tailscale status") {
		t.Fatalf("RemoteDegradedReason = %q, want tailscale status failure", result.RemoteDegradedReason)
	}

	if got := h.sm.Config().BranchPrefix; got != "canny/" {
		t.Fatalf("BranchPrefix = %q, want unrelated config to apply", got)
	}
}

func TestCoverReloadRejectsAgent(t *testing.T) {
	h := newTestHarness(t)
	h.addAuthenticatedSession(t, "thrawn-reload", "thrawn", "tok-rl")

	h.sendControlWithToken(t, "reload", struct{}{}, "tok-rl")

	h.expectError(t, "not permitted for agent sessions")
}

// --- scenario lifecycle ---------------------------------------------------

func TestCoverScenarioStartRequiresAuth(t *testing.T) {
	h := newTestHarness(t)

	// Local human (unauthenticated) may not start a scenario.
	h.sendControl(t, "scenario_start", protocol.ScenarioStartMsg{Name: "strath"})

	h.expectError(t, "requires authentication")
}

func TestCoverScenarioList(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "scenario_list", struct{}{})

	env := h.expectType(t, "scenario_list")

	var resp protocol.ScenarioListResponse

	_ = protocol.DecodePayload(env, &resp)

	if len(resp.Scenarios) != 0 {
		t.Errorf("expected no scenarios, got %d", len(resp.Scenarios))
	}
}

func TestOversizedControlResponseClosesConnection(t *testing.T) {
	h := newTestHarness(t)
	prompt := strings.Repeat("p", protocol.MaxScenarioPromptBytes)
	memberCount := protocol.MaxPayload/protocol.MaxScenarioPromptBytes + 1

	sessions := make([]ScenarioSession, memberCount)
	for i := range sessions {
		sessions[i] = ScenarioSession{Name: fmt.Sprintf("canny-%d", i), Prompt: prompt}
	}

	h.sm.mu.Lock()
	h.sm.state.Scenarios["sc-oversized"] = &ScenarioState{
		ID: "sc-oversized", Name: "strath-oversized", Sessions: sessions,
	}
	h.sm.mu.Unlock()

	h.sendControl(t, "scenario_status", protocol.ScenarioStatusMsg{Name: "strath-oversized"})

	errCh := make(chan error, 1)

	go func() {
		_, err := h.reader.ReadFrame()
		errCh <- err
	}()

	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("oversized response unexpectedly produced a frame")
		}
	case <-time.After(time.Second):
		t.Fatal("client remained blocked after oversized response write failed")
	}
}

func TestCoverScenarioAddIncompleteSession(t *testing.T) {
	h := newTestHarness(t)

	// The local user passes the scenario-op check; AddToScenario then validates
	// the session input and rejects it (a valid name but no repo). This exercises
	// the scenario_add dispatch surfacing the operation error to the client.
	h.sendControl(t, "scenario_add", protocol.ScenarioAddMsg{
		Name:    "haar-strath",
		Session: protocol.ScenarioSessionInput{Name: "bairn"},
	})

	h.expectError(t, "repo is required")
}

func TestCoverTodoAddRequiresScope(t *testing.T) {
	h := newTestHarness(t)
	h.sm.todos = newTestTodoStore(t)

	// A local user with no session and no scope hint cannot resolve a target
	// list.
	h.sendControl(t, "todo_add", protocol.TodoAddMsg{Title: "orphan"})

	h.expectError(t, "specify --session or --scenario")
}

// --- session lifecycle with children -------------------------------------

func TestCoverStopWithChildren(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "ben-root", "ben-parent")

	// Stop the session (and any descendants) — exercises the batch branch of
	// handleSessionLifecycle and its multi-session response shape.
	h.sendControl(t, "stop", protocol.StopMsg{SessionID: "ben-root", Children: true})

	env := h.expectType(t, "stopped")

	var resp struct {
		SessionID string   `json:"session_id"`
		Stopped   []string `json:"stopped"`
	}

	_ = protocol.DecodePayload(env, &resp)

	if resp.SessionID != "ben-root" {
		t.Errorf("session_id = %q, want ben-root", resp.SessionID)
	}

	// The root must actually appear in the affected list — a test that only
	// checked the event type would pass even on an empty result. (The PTY is
	// killed here; the state transition to StatusStopped happens asynchronously
	// once process death is observed, so it is not asserted synchronously.)
	if !containsString(resp.Stopped, "ben-root") {
		t.Errorf("stopped list %v does not include ben-root", resp.Stopped)
	}
}

func TestCoverDeleteWithChildren(t *testing.T) {
	h := newTestHarness(t)
	h.addPTYSession(t, "brae-root", "brae-parent")

	// With the default retention, `gr delete --children` soft-deletes: the
	// subtree is hidden but preserved, not removed from state.
	h.sendControl(t, "delete", protocol.DeleteMsg{SessionID: "brae-root", Children: true})

	env := h.expectType(t, "deleted")

	var resp protocol.DeleteResultMsg

	_ = protocol.DecodePayload(env, &resp)

	if resp.SessionID != "brae-root" {
		t.Errorf("session_id = %q, want brae-root", resp.SessionID)
	}

	if !resp.Soft {
		t.Error("expected soft delete with default retention")
	}

	found := false

	for _, a := range resp.Affected {
		if a.SessionID == "brae-root" {
			found = true
		}
	}

	if !found {
		t.Errorf("affected list %v does not include brae-root", resp.Affected)
	}

	// The session must still be present in state, marked soft-deleted.
	s, ok := h.sm.Get("brae-root")
	if !ok {
		t.Fatal("expected brae-root to remain in state after soft delete")
	}

	if !s.IsSoftDeleted() {
		t.Error("expected brae-root to be marked soft-deleted")
	}
}

func TestCoverTodoAddAndListRoundTrip(t *testing.T) {
	h := newTestHarness(t)
	h.sm.todos = newTestTodoStore(t)
	h.addAuthenticatedSession(t, "strath-sess", "strath", "tok-strath")

	// An authenticated session adds an item to its own subtree scope, then lists.
	h.sendControlWithToken(t, "todo_add", protocol.TodoAddMsg{Title: "forge the brig"}, "tok-strath")
	h.expectType(t, "todo")

	h.sendControlWithToken(t, "todo_list", protocol.TodoListMsg{}, "tok-strath")

	env := h.expectType(t, "todo_list")

	var resp protocol.TodoListResponse
	if err := protocol.DecodePayload(env, &resp); err != nil {
		t.Fatalf("decode todo_list: %v", err)
	}

	if len(resp.Items) != 1 || resp.Items[0].Title != "forge the brig" {
		t.Fatalf("unexpected list: %+v", resp.Items)
	}
}

func containsString(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}

	return false
}

// This file covers handler-dispatch branches round 1 did not reach: the
// attach guards for transient session states, the handshake profile-mismatch
// rejection, the per-case authorization checks that stop a session from acting
// on a target it doesn't own, and the two pure helpers that format a session's
// exit for logs/errors.

// --- attach transient-state guards --------------------------------------

func TestCoverAttachSessionCreating(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["haar-creating"] = &SessionState{
		ID: "haar-creating", Name: "haar-creating", Status: StatusCreating,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "haar-creating"})
	h.expectError(t, "is being created")
}

func TestCoverAttachSessionDeleting(t *testing.T) {
	h := newTestHarness(t)

	h.sm.mu.Lock()
	h.sm.state.Sessions["haar-deleting"] = &SessionState{
		ID: "haar-deleting", Name: "haar-deleting", Status: StatusDeleting,
		CreatedAt: time.Now().UTC(),
	}
	h.sm.mu.Unlock()

	h.sendControl(t, "attach", protocol.AttachMsg{SessionID: "haar-deleting"})
	h.expectError(t, "is being deleted")
}

// --- handshake profile mismatch -----------------------------------------

// TestCoverHandshakeProfileMismatch asserts a client whose profile differs from
// the daemon's is rejected with a handshake_err, not silently accepted. The
// test harness daemon runs with an empty profile, so any non-empty client
// profile trips the guard.
func TestCoverHandshakeProfileMismatch(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "handshake", protocol.HandshakeMsg{
		Version:      protocol.Version,
		Profile:      "thrawn",
		TerminalSize: [2]uint16{80, 24},
	})

	env := h.expectType(t, "handshake_err")

	var he protocol.HandshakeErrMsg
	if err := protocol.DecodePayload(env, &he); err != nil {
		t.Fatal(err)
	}

	if he.Reason == "" {
		t.Fatal("handshake_err reason should explain the profile mismatch")
	}
}

// TestCoverHandshakeVersionOkThenAuthOk is a positive control confirming the
// harness handshake itself succeeds with matching version/profile, so the
// mismatch test above is isolating the profile check rather than a broken
// handshake.
func TestCoverHandshakeOkBaseline(t *testing.T) {
	h := newTestHarness(t)

	h.sendControl(t, "handshake", protocol.HandshakeMsg{
		Version:      protocol.Version,
		TerminalSize: [2]uint16{80, 24},
	})

	env := h.expectType(t, "handshake_ok")

	var ok protocol.HandshakeOkMsg
	if err := protocol.DecodePayload(env, &ok); err != nil {
		t.Fatal(err)
	}

	if ok.DaemonVersion != version.Version {
		t.Errorf("daemon version = %q, want %q", ok.DaemonVersion, version.Version)
	}
}

// --- per-case authorization: session targeting a foreign session --------

// TestCoverSessionCannotTargetForeignSession drives each session-scoped control
// message from an authenticated session whose target is an unrelated session
// (not self, not a descendant). Every case must reject with "not authorized",
// proving the per-case checkTarget gate — the descendant-based authority model
// — holds across the dispatch table rather than only on the paths round 1
// happened to exercise.
func TestCoverSessionCannotTargetForeignSession(t *testing.T) {
	const callerToken = "tok-bairn"

	msgTypes := []string{
		"update", "resume", "restart",
		"logs", "wait", "stop", "delete",
	}

	for _, mt := range msgTypes {
		t.Run(mt, func(t *testing.T) {
			h := newTestHarness(t)
			h.addAuthenticatedSession(t, "bairn-caller", "bairn-caller", callerToken)

			// An unrelated session the caller has no authority over.
			h.sm.mu.Lock()
			h.sm.state.Sessions["ben-foreign"] = &SessionState{
				ID: "ben-foreign", Name: "ben-foreign", Status: StatusRunning,
				CreatedAt: time.Now().UTC(),
			}
			h.sm.mu.Unlock()

			// A generic payload carrying only session_id; every targeted message
			// type decodes this into its SessionID field.
			payload := map[string]any{"session_id": "ben-foreign"}
			h.sendControlWithToken(t, mt, payload, callerToken)
			h.expectError(t, "not authorized")
		})
	}
}

// --- exit-description helpers -------------------------------------------

func TestCoverDescribeSessionExit(t *testing.T) {
	code := 137

	cases := []struct {
		name  string
		state SessionState
		want  string
	}{
		{"signal", SessionState{ExitSignal: "SIGKILL"}, "killed by signal SIGKILL"},
		{"exit code", SessionState{ExitCode: &code}, "exited with code 137"},
		{"status fallback", SessionState{Status: StatusStopped}, "status: stopped"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := describeSessionExit(tc.state); got != tc.want {
				t.Errorf("describeSessionExit() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestCoverSessionLabel(t *testing.T) {
	if got := sessionLabel(SessionState{ID: "abc123", Name: "bonnie"}); got != "bonnie" {
		t.Errorf("sessionLabel with name = %q, want bonnie", got)
	}

	if got := sessionLabel(SessionState{ID: "abc123"}); got != "abc123" {
		t.Errorf("sessionLabel without name = %q, want id abc123", got)
	}
}

// TestCoverExitDescriptionSignalPrecedence pins that ExitSignal wins over
// ExitCode when both are set — the order the switch relies on.
func TestCoverExitDescriptionSignalPrecedence(t *testing.T) {
	code := 1
	got := describeSessionExit(SessionState{ExitSignal: "SIGTERM", ExitCode: &code, Status: StatusStopped})

	if got != "killed by signal SIGTERM" {
		t.Errorf("describeSessionExit precedence = %q, want signal to win", got)
	}
}

func TestUpdateSessionModel(t *testing.T) {
	for name, tc := range map[string]struct {
		agent   string
		model   string
		wantErr string
		gate    *string
		denied  bool
	}{
		"unrelated session":                        {agent: "codex", model: "braw", denied: true, wantErr: "not authorized"},
		"explicit selection":                       {agent: "codex", model: "braw"},
		"clear selection":                          {agent: "codex"},
		"invalid selection":                        {agent: "codex", model: "dreich", wantErr: "invalid model \"dreich\"; valid models:"},
		"unsupported agent":                        {agent: "claude", model: "braw", wantErr: "agents.claude.option_args"},
		"inactive model group":                     {agent: "codex", model: "braw", gate: new("profile"), wantErr: "does not support model updates for this session"},
		"unconditional group with empty selection": {agent: "codex", gate: new(""), wantErr: "passes an empty model"},
		"missing agent":                            {agent: "bothy", model: "braw", wantErr: "missing from the daemon configuration"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			cfg := config.Default()
			validator := writeScript(t, "#!/bin/sh\necho 'braw - Braw model'\n")

			agent := cfg.Agents["codex"]
			agent.ValidateModel = validator
			agent.Info = nil

			if tc.gate != nil {
				agent.OptionArgs = []config.AgentOptionArg{{When: *tc.gate, Args: []string{"--model", "{model}"}}}
			}

			cfg.Agents["codex"] = agent
			h := newTestHarness(t)
			h.sm.mu.Lock()
			h.sm.cfg = cfg
			h.sm.mu.Unlock()
			putSession(h.sm, &SessionState{ID: "canny", Name: "canny", Agent: tc.agent, Model: "auld", Status: StatusStopped})

			newName := "bonnie"
			request := protocol.UpdateMsg{SessionID: "canny", Name: &newName, Model: &tc.model}

			if tc.denied {
				h.addAuthenticatedSession(t, "thrawn", "thrawn", "tok-thrawn")
				h.sendControlWithToken(t, "update_with_model", request, "tok-thrawn")
			} else {
				h.sendControl(t, "update_with_model", request)
			}

			if tc.wantErr != "" {
				env := h.expectType(t, "error")

				var reply protocol.ErrorMsg
				if err := protocol.DecodePayload(env, &reply); err != nil {
					t.Fatal(err)
				}

				if !strings.Contains(reply.Message, tc.wantErr) {
					t.Fatalf("error = %q, want %q", reply.Message, tc.wantErr)
				}

				got, _ := h.sm.Get("canny")
				if got.Name != "canny" || got.Model != "auld" {
					t.Fatalf("failed update changed session: %+v", got)
				}

				return
			}

			env := h.expectType(t, "updated")

			var reply protocol.UpdateResultMsg
			if err := protocol.DecodePayload(env, &reply); err != nil {
				t.Fatal(err)
			}

			if reply.Model == nil || *reply.Model != tc.model || reply.Name != newName {
				t.Fatalf("unexpected update reply: %+v", reply)
			}

			h.sendControl(t, "list", struct{}{})
			env = h.expectType(t, "session_list")

			var list protocol.SessionListMsg
			if err := protocol.DecodePayload(env, &list); err != nil {
				t.Fatal(err)
			}

			if len(list.Sessions) != 1 || list.Sessions[0].Model != tc.model {
				t.Fatalf("unexpected session list: %+v", list)
			}
		})
	}
}
