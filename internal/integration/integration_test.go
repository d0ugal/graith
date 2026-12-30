//go:build integration

package integration

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/d0ugal/graith/internal/client"
	"github.com/d0ugal/graith/internal/config"
	"github.com/d0ugal/graith/internal/daemon"
	"github.com/d0ugal/graith/internal/protocol"
	"github.com/d0ugal/graith/internal/store"
	"github.com/d0ugal/graith/internal/testutil"
)

type testEnv struct {
	sm     *daemon.SessionManager
	srv    *daemon.Server
	cancel context.CancelFunc
	socket string
	tmpDir string
	repo   string
	conns  []net.Conn
}

func setup(t *testing.T, mutators ...func(*config.Config)) *testEnv {
	return setupWithState(t, nil, mutators...)
}

func setupWithState(t *testing.T, initialState *daemon.State, mutators ...func(*config.Config)) *testEnv {
	t.Helper()

	return setupAtWithState(t, t.TempDir(), initialState, mutators...)
}

func setupAt(t *testing.T, tmpDir string, mutators ...func(*config.Config)) *testEnv {
	t.Helper()

	return setupAtWithState(t, tmpDir, nil, mutators...)
}

func setupAtWithState(t *testing.T, tmpDir string, initialState *daemon.State, mutators ...func(*config.Config)) *testEnv {
	t.Helper()
	testutil.IsolateGit(t)

	repo := filepath.Join(tmpDir, "repo")
	_ = os.MkdirAll(repo, 0o750)
	gitRun(t, repo, "init", "-b", "main")
	gitRun(t, repo, "commit", "--allow-empty", "-m", "init")

	// Use /tmp for the socket to stay under macOS 104-byte path limit.
	socketDir, _ := os.MkdirTemp("/tmp", "graith-test-*")

	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })

	socketPath := filepath.Join(socketDir, "gr.sock")
	paths := config.Paths{
		SocketPath: socketPath,
		ConfigFile: filepath.Join(tmpDir, "config.toml"),
		StateFile:  filepath.Join(tmpDir, "state.json"),
		LogDir:     filepath.Join(tmpDir, "logs"),
		DataDir:    filepath.Join(tmpDir, "data"),
		RuntimeDir: tmpDir,
		MessagesDB: filepath.Join(tmpDir, "messages.db"),

		HumanTokenFile: filepath.Join(tmpDir, "data", "human.token"),
	}
	_ = os.MkdirAll(paths.LogDir, 0o750)
	_ = os.MkdirAll(paths.DataDir, 0o750)

	cfg := config.Default()
	cfg.FetchOnCreate = false
	// Synthetic integration agents run without a sandbox backend. Individual
	// sandbox tests opt back in with their purpose-built fake backend.
	cfg.Sandbox.Enabled = false
	cfg.Agents["echo"] = config.Agent{
		Command:    "sh",
		Args:       []string{"-c", "echo 'ready'; exec cat"},
		ResumeArgs: []string{"-c", "echo 'resumed'; exec cat"},
	}
	cfg.Agents["sleeper"] = config.Agent{
		Command: "bash",
		Args:    []string{"-c", "trap 'read line; echo got:$line; exit' WINCH; echo ready; sleep 600 & wait"},
	}

	for _, m := range mutators {
		m(cfg)
	}

	configData, err := config.EffectiveTOML(cfg)
	if err != nil {
		t.Fatalf("render test config: %v", err)
	}

	if err := os.WriteFile(paths.ConfigFile, configData, 0o600); err != nil {
		t.Fatalf("write test config: %v", err)
	}

	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))

	sm := daemon.NewSessionManager(cfg, paths, log)
	if initialState != nil {
		if err := daemon.SaveState(paths.StateFile, initialState); err != nil {
			t.Fatalf("seed state: %v", err)
		}

		if err := sm.LoadState(); err != nil {
			t.Fatalf("load seeded state: %v", err)
		}
	}

	// Mirror what daemon.Run does at startup: provision the local human
	// credential and remember it so the harness authenticates as the human
	// (the real CLI reads this token and sends it on every control message).
	if err := sm.EnsureHumanToken(); err != nil {
		t.Fatalf("ensure human token: %v", err)
	}

	tokenBytes, err := os.ReadFile(paths.HumanTokenFile)
	if err != nil {
		t.Fatalf("read human token: %v", err)
	}

	integHumanToken = strings.TrimSpace(string(tokenBytes))

	msgStore, err := daemon.NewMsgStore(paths.MessagesDB)
	if err != nil {
		t.Fatalf("open message store: %v", err)
	}

	t.Cleanup(func() { _ = msgStore.Close() })
	sm.SetMsgStore(msgStore)

	l, err := net.Listen("unix", socketPath)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())

	srv := daemon.NewServer(l, func(ctx context.Context, conn net.Conn) {
		daemon.HandleConnection(ctx, conn, daemon.ConnOrigin{}, sm, log)
	}, log)
	go func() { _ = srv.Serve(ctx) }()
	go sm.RunDetectionLoop(ctx)
	go sm.RunTriggerLoop(ctx)
	go sm.RunFileWatchLoop(ctx)

	return &testEnv{sm: sm, srv: srv, cancel: cancel, socket: socketPath, tmpDir: tmpDir, repo: repo}
}

func (e *testEnv) teardown() {
	e.cancel()

	for _, c := range e.conns {
		_ = c.Close()
	}

	e.srv.Shutdown()
	// Stop all sessions and wait for their exit watchers to finish. Without
	// this, a watcher launched on session exit can still be writing state or
	// publishing a status change when the t.Cleanup hooks close the message
	// store and remove the temp dir, causing "database is closed" errors and
	// "directory not empty" cleanup failures.
	e.sm.StopAll(context.Background())
}

func (e *testEnv) connect(t *testing.T) (*protocol.FrameReader, *protocol.FrameWriter) {
	t.Helper()

	conn, err := net.Dial("unix", e.socket)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}

	e.conns = append(e.conns, conn)

	return protocol.NewFrameReader(conn), protocol.NewFrameWriter(conn)
}

// integHumanToken is the local human credential of the most recently created
// test daemon. The harness runs sequentially (no t.Parallel), one daemon per
// test, so a package-level value is safe and lets the pervasive free-function
// sendControl authenticate as the human without threading a token everywhere.
var integHumanToken string

func sendControl(t *testing.T, w *protocol.FrameWriter, msgType string, payload any) {
	t.Helper()

	data, err := protocol.EncodeControlWithToken(msgType, payload, integHumanToken)
	if err != nil {
		t.Fatalf("encode %s: %v", msgType, err)
	}

	if err := w.WriteFrame(protocol.ChannelControl, data); err != nil {
		t.Fatalf("write %s: %v", msgType, err)
	}
}

func sendControlWithToken(t *testing.T, w *protocol.FrameWriter, msgType string, payload any, token string) {
	t.Helper()

	data, err := protocol.EncodeControlWithToken(msgType, payload, token)
	if err != nil {
		t.Fatalf("encode %s: %v", msgType, err)
	}

	if err := w.WriteFrame(protocol.ChannelControl, data); err != nil {
		t.Fatalf("write %s: %v", msgType, err)
	}
}

func readControl(t *testing.T, r *protocol.FrameReader) protocol.Envelope {
	t.Helper()

	for {
		frame, err := r.ReadFrame()
		if err != nil {
			t.Fatalf("read frame: %v", err)
		}

		if frame.Channel == protocol.ChannelControl {
			env, err := protocol.DecodeControl(frame.Payload)
			if err != nil {
				t.Fatalf("decode control: %v", err)
			}

			return env
		}
	}
}

func handshake(t *testing.T, r *protocol.FrameReader, w *protocol.FrameWriter) {
	t.Helper()
	sendControl(t, w, "handshake", protocol.HandshakeMsg{
		Version: "3.0", ClientID: "test", TerminalSize: [2]uint16{80, 24},
	})

	resp := readControl(t, r)
	if resp.Type != "handshake_ok" {
		t.Fatalf("expected handshake_ok, got %s", resp.Type)
	}
}

func gitRun(t *testing.T, dir string, args ...string) {
	t.Helper()

	cmd := testutil.GitCommand(args...)
	cmd.Dir = dir

	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestCreateAndList(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "braw", Agent: "echo", RepoPath: env.repo, Base: "main",
	})

	resp := readControl(t, r)
	if resp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(resp, &e)
		t.Fatalf("create error: %s", e.Message)
	}

	if resp.Type != "created" {
		t.Fatalf("expected created, got %s", resp.Type)
	}

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(resp, &info)

	if info.Name != "braw" {
		t.Errorf("name = %q, want %q", info.Name, "braw")
	}

	if info.Agent != "echo" {
		t.Errorf("agent = %q, want %q", info.Agent, "echo")
	}

	if info.Status != "running" {
		t.Errorf("status = %q, want %q", info.Status, "running")
	}

	sendControl(t, w, "list", struct{}{})
	listResp := readControl(t, r)

	var list protocol.SessionListMsg

	_ = protocol.DecodePayload(listResp, &list)

	if len(list.Sessions) != 1 {
		t.Fatalf("expected 1 session, got %d", len(list.Sessions))
	}

	if list.Sessions[0].Name != "braw" {
		t.Errorf("list name = %q, want %q", list.Sessions[0].Name, "braw")
	}
}

func TestScenarioResultPublicationAuthorizationStoreAndStatus(t *testing.T) {
	const (
		workerID    = "canny-worker-id"
		workerToken = "tok-canny-worker"
		peerID      = "dreich-peer-id"
		peerToken   = "tok-dreich-peer" //nolint:gosec // Test-only authentication fixture.
	)

	state := daemon.NewState()
	state.Sessions[workerID] = &daemon.SessionState{
		ID: workerID, Name: "canny-worker", Status: daemon.StatusStopped,
		Token: workerToken, CreatedAt: time.Now().UTC(),
	}
	state.Sessions[peerID] = &daemon.SessionState{
		ID: peerID, Name: "dreich-peer", Status: daemon.StatusStopped,
		Token: peerToken, CreatedAt: time.Now().UTC(),
	}
	state.Scenarios["sc-braw"] = &daemon.ScenarioState{
		ID: "sc-braw", Name: "braw-fanout", CreatedAt: time.Now().UTC(),
		SessionIDs: []string{workerID, peerID},
		Sessions: []daemon.ScenarioSession{
			{Name: "canny-worker", Results: []daemon.ScenarioResultState{{
				Name: "review", Format: "markdown", StoreTemplate: "{session_name}/review.md",
				Destination: "scenarios/sc-braw/results/canny-worker/review.md",
				Required:    true, Status: daemon.ScenarioResultPending,
			}}},
			{Name: "dreich-peer"},
		},
	}

	env := setupWithState(t, state)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	// A peer has a valid session identity but no target-member field exists; the
	// daemon resolves its own empty declaration set and rejects the forgery.
	sendControlWithToken(t, w, "scenario_result_publish", protocol.ScenarioResultPublishMsg{
		Scenario: "braw-fanout", Name: "review", Body: "peer forgery",
	}, peerToken)

	peerResp := readControl(t, r)
	if peerResp.Type != "error" {
		t.Fatalf("peer response = %s, want error", peerResp.Type)
	}

	sendControlWithToken(t, w, "scenario_result_publish", protocol.ScenarioResultPublishMsg{
		Scenario: "braw-fanout", Name: "review", Body: "# Canny review",
	}, workerToken)

	publishResp := readControl(t, r)
	if publishResp.Type != "scenario_result_published" {
		t.Fatalf("publish response = %s", publishResp.Type)
	}

	var published protocol.ScenarioResultPublishResponse
	if err := protocol.DecodePayload(publishResp, &published); err != nil {
		t.Fatal(err)
	}

	if published.Result.Status != "available" || published.Member != "canny-worker" {
		t.Fatalf("published = %+v", published)
	}

	body, err := store.Get(store.SharedStorePath(filepath.Join(env.tmpDir, "data")), published.Result.Destination)
	if err != nil {
		t.Fatalf("get result: %v", err)
	}

	if body != "# Canny review" {
		t.Fatalf("stored body = %q", body)
	}

	sendControl(t, w, "scenario_status", protocol.ScenarioStatusMsg{Name: "braw-fanout"})

	statusResp := readControl(t, r)
	if statusResp.Type != "scenario_status" {
		t.Fatalf("status response = %s", statusResp.Type)
	}

	var status protocol.ScenarioStatusResponse
	if err := protocol.DecodePayload(statusResp, &status); err != nil {
		t.Fatal(err)
	}

	result := status.Scenario.Sessions[0].Results[0]
	if result.Status != "available" || result.Destination != published.Result.Destination {
		t.Fatalf("status result = %+v", result)
	}
}

func TestCreateNoRepo(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "kirk", Agent: "echo", NoRepo: true,
	})

	resp := readControl(t, r)
	if resp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(resp, &e)
		t.Fatalf("create error: %s", e.Message)
	}

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(resp, &info)

	if info.Name != "kirk" {
		t.Errorf("name = %q, want %q", info.Name, "kirk")
	}

	if info.RepoName != "" {
		t.Errorf("repo_name = %q, want empty", info.RepoName)
	}

	if info.Branch != "" {
		t.Errorf("branch = %q, want empty", info.Branch)
	}
}

func TestCreateWithoutRepoFails(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "fash", Agent: "echo", RepoPath: env.tmpDir,
	})

	resp := readControl(t, r)
	if resp.Type != "error" {
		t.Fatalf("expected error for non-git dir, got %s", resp.Type)
	}
}

func TestStopAndResume(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "bide", Agent: "echo", RepoPath: env.repo, Base: "main",
	})
	createResp := readControl(t, r)

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)
	sessionID := info.ID

	sendControl(t, w, "stop", protocol.StopMsg{SessionID: sessionID})

	stopResp := readControl(t, r)
	if stopResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(stopResp, &e)
		t.Fatalf("stop error: %s", e.Message)
	}

	time.Sleep(200 * time.Millisecond)

	sendControl(t, w, "list", struct{}{})
	listResp := readControl(t, r)

	var list protocol.SessionListMsg

	_ = protocol.DecodePayload(listResp, &list)

	for _, s := range list.Sessions {
		if s.ID == sessionID && s.Status != "stopped" {
			t.Errorf("expected stopped, got %s", s.Status)
		}
	}

	sendControl(t, w, "resume", protocol.ResumeMsg{SessionID: sessionID})

	resumeResp := readControl(t, r)
	if resumeResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(resumeResp, &e)
		t.Fatalf("resume error: %s", e.Message)
	}

	var resumed protocol.SessionInfo

	_ = protocol.DecodePayload(resumeResp, &resumed)

	if resumed.Status != "running" {
		t.Errorf("resumed status = %q, want %q", resumed.Status, "running")
	}
}

func TestResumeInvalidatesPreviousSessionToken(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "bide-token", Agent: "echo", RepoPath: env.repo, Base: "main",
	})
	createResp := readControl(t, r)

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)

	created, ok := env.sm.Get(info.ID)
	if !ok {
		t.Fatalf("created session %q not found", info.ID)
	}

	oldToken := created.Token

	sendControl(t, w, "stop", protocol.StopMsg{SessionID: info.ID})

	if resp := readControl(t, r); resp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(resp, &e)
		t.Fatalf("stop error: %s", e.Message)
	}

	sendControl(t, w, "resume", protocol.ResumeMsg{SessionID: info.ID})

	if resp := readControl(t, r); resp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(resp, &e)
		t.Fatalf("resume error: %s", e.Message)
	}

	resumed, ok := env.sm.Get(info.ID)
	if !ok {
		t.Fatalf("resumed session %q not found", info.ID)
	}

	if resumed.Token == "" || resumed.Token == oldToken {
		t.Fatalf("token was not rotated: old=%q new=%q", oldToken, resumed.Token)
	}

	if got := env.sm.SessionForToken(oldToken); got != "" {
		t.Errorf("pre-resume token resolves to %q, want rejected", got)
	}

	if got := env.sm.SessionForToken(resumed.Token); got != info.ID {
		t.Errorf("new token resolves to %q, want %q", got, info.ID)
	}
}

func TestUpdateName(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "auld", Agent: "echo", RepoPath: env.repo, Base: "main",
	})
	createResp := readControl(t, r)

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)

	newName := "bonnie"
	sendControl(t, w, "update", protocol.UpdateMsg{SessionID: info.ID, Name: &newName})

	updateResp := readControl(t, r)
	if updateResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(updateResp, &e)
		t.Fatalf("update error: %s", e.Message)
	}

	sendControl(t, w, "list", struct{}{})
	listResp := readControl(t, r)

	var list protocol.SessionListMsg

	_ = protocol.DecodePayload(listResp, &list)

	found := false

	for _, s := range list.Sessions {
		if s.ID == info.ID {
			found = true

			if s.Name != "bonnie" {
				t.Errorf("name = %q, want %q", s.Name, "bonnie")
			}
		}
	}

	if !found {
		t.Error("session not found after name update")
	}
}

func TestLabelsCreateUpdateListAndRestore(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	labels := []string{" Urgent ", "urgent", "release"}
	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "canny", Agent: "echo", NoRepo: true,
		Labels: &labels,
	})

	var created protocol.SessionInfo

	createResp := readControl(t, r)
	if createResp.Type != "created" {
		t.Fatalf("create response = %q, want created", createResp.Type)
	}

	if err := protocol.DecodePayload(createResp, &created); err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(created.Labels, ","); got != "Urgent,release" {
		t.Fatalf("created labels = %q, want %q", got, "Urgent,release")
	}

	sendControl(t, w, "update", protocol.UpdateMsg{
		SessionID: created.ID, AddLabels: []string{"urgent", "customer:Brae"}, RemoveLabels: []string{"RELEASE"},
	})

	var updated protocol.UpdateResultMsg

	updateResp := readControl(t, r)
	if updateResp.Type != "updated" {
		t.Fatalf("update response = %q, want updated", updateResp.Type)
	}

	if err := protocol.DecodePayload(updateResp, &updated); err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(updated.Labels, ","); got != "Urgent,customer:Brae" {
		t.Fatalf("updated labels = %q, want %q", got, "Urgent,customer:Brae")
	}

	loaded, err := daemon.LoadState(filepath.Join(env.tmpDir, "state.json"))
	if err != nil {
		t.Fatal(err)
	}

	if got := strings.Join(loaded.Sessions[created.ID].Labels, ","); got != "Urgent,customer:Brae" {
		t.Fatalf("persisted labels = %q, want %q", got, "Urgent,customer:Brae")
	}

	sendControl(t, w, "delete", protocol.DeleteMsg{SessionID: created.ID})

	if resp := readControl(t, r); resp.Type != "deleted" {
		t.Fatalf("delete response = %q, want deleted", resp.Type)
	}

	sendControl(t, w, "list", protocol.ListMsg{Deleted: true})

	var deleted protocol.SessionListMsg
	if err := protocol.DecodePayload(readControl(t, r), &deleted); err != nil {
		t.Fatal(err)
	}

	if len(deleted.Sessions) != 1 || strings.Join(deleted.Sessions[0].Labels, ",") != "Urgent,customer:Brae" {
		t.Fatalf("deleted session labels = %+v", deleted.Sessions)
	}

	sendControl(t, w, "restore", protocol.RestoreMsg{SessionID: created.ID})

	if resp := readControl(t, r); resp.Type != "restored" {
		t.Fatalf("restore response = %q, want restored", resp.Type)
	}

	sendControl(t, w, "list", protocol.ListMsg{})

	var restored protocol.SessionListMsg
	if err := protocol.DecodePayload(readControl(t, r), &restored); err != nil {
		t.Fatal(err)
	}

	if len(restored.Sessions) != 1 || strings.Join(restored.Sessions[0].Labels, ",") != "Urgent,customer:Brae" {
		t.Fatalf("restored session labels = %+v", restored.Sessions)
	}
}

func TestUpdateStarredPersistsAndProtectsDeletion(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "auld", Agent: "echo", RepoPath: env.repo, Base: "main",
	})

	var created protocol.SessionInfo

	_ = protocol.DecodePayload(readControl(t, r), &created)

	name := "bonnie"
	starred := true
	sendControl(t, w, "update", protocol.UpdateMsg{
		SessionID: created.ID,
		Name:      &name,
		Starred:   &starred,
	})

	updatedEnv := readControl(t, r)
	if updatedEnv.Type != "updated" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(updatedEnv, &e)
		t.Fatalf("update error: %s", e.Message)
	}

	var updated protocol.UpdateResultMsg
	if err := protocol.DecodePayload(updatedEnv, &updated); err != nil {
		t.Fatalf("decode update result: %v", err)
	}

	if updated.SessionID != created.ID || updated.Name != "bonnie" || !updated.Starred {
		t.Fatalf("updated = %+v, want combined persisted state", updated)
	}

	loaded, err := daemon.LoadState(filepath.Join(env.tmpDir, "state.json"))
	if err != nil {
		t.Fatalf("load persisted state: %v", err)
	}

	if persisted := loaded.Sessions[created.ID]; persisted == nil || persisted.Name != "bonnie" || !persisted.Starred {
		t.Fatalf("persisted = %+v, want combined update", persisted)
	}

	sendControl(t, w, "list", protocol.ListMsg{})

	var list protocol.SessionListMsg

	_ = protocol.DecodePayload(readControl(t, r), &list)

	if len(list.Sessions) != 1 || list.Sessions[0].ID != created.ID || !list.Sessions[0].Starred {
		t.Fatalf("list = %+v, want starred session", list.Sessions)
	}

	sendControl(t, w, "delete", protocol.DeleteMsg{SessionID: created.ID})

	if resp := readControl(t, r); resp.Type != "error" {
		t.Fatalf("delete starred session response = %q, want error", resp.Type)
	}

	starred = false

	sendControl(t, w, "update", protocol.UpdateMsg{SessionID: created.ID, Starred: &starred})

	if resp := readControl(t, r); resp.Type != "updated" {
		t.Fatalf("clear starred response = %q, want updated", resp.Type)
	}

	sendControl(t, w, "delete", protocol.DeleteMsg{SessionID: created.ID})

	if resp := readControl(t, r); resp.Type != "deleted" {
		t.Fatalf("delete unstarred response = %q, want deleted", resp.Type)
	}
}

func TestDelete(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "dreich", Agent: "echo", RepoPath: env.repo, Base: "main",
	})
	createResp := readControl(t, r)

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)

	sendControl(t, w, "delete", protocol.DeleteMsg{SessionID: info.ID})

	delResp := readControl(t, r)
	if delResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(delResp, &e)
		t.Fatalf("delete error: %s", e.Message)
	}

	sendControl(t, w, "list", struct{}{})
	listResp := readControl(t, r)

	var list protocol.SessionListMsg

	_ = protocol.DecodePayload(listResp, &list)

	if len(list.Sessions) != 0 {
		t.Errorf("expected 0 sessions after delete, got %d", len(list.Sessions))
	}
}

func TestDeleteNoRepoCleansScratchDir(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "skelf", Agent: "echo", NoRepo: true,
	})
	createResp := readControl(t, r)

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)

	scratchDir := filepath.Join(env.tmpDir, "data", "scratch", info.ID)

	// A default (soft) delete preserves the scratch dir for the recovery window;
	// only a purge (hard delete) reclaims it. Purge here to assert teardown.
	sendControl(t, w, "delete", protocol.DeleteMsg{SessionID: info.ID, Purge: true})

	delResp := readControl(t, r)
	if delResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(delResp, &e)
		t.Fatalf("delete error: %s", e.Message)
	}

	if _, err := os.Stat(scratchDir); !os.IsNotExist(err) {
		t.Errorf("scratch dir %s should be removed after purge", scratchDir)
	}
}

// TestSoftDeletePreservesAndRestores exercises the recovery window end-to-end
// through a real daemon: delete hides the session but keeps its scratch dir,
// restore brings it back to the live list, and purge then reclaims it.
func TestSoftDeletePreservesAndRestores(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "bide", Agent: "echo", NoRepo: true,
	})

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(readControl(t, r), &info)

	scratchDir := filepath.Join(env.tmpDir, "data", "scratch", info.ID)

	// Soft delete: hidden from the live list, scratch preserved.
	sendControl(t, w, "delete", protocol.DeleteMsg{SessionID: info.ID})

	if resp := readControl(t, r); resp.Type == "error" {
		t.Fatalf("soft delete failed: %v", resp)
	}

	sendControl(t, w, "list", struct{}{})

	var live protocol.SessionListMsg

	_ = protocol.DecodePayload(readControl(t, r), &live)

	if len(live.Sessions) != 0 {
		t.Errorf("soft-deleted session should be hidden from live list, got %d", len(live.Sessions))
	}

	if _, err := os.Stat(scratchDir); err != nil {
		t.Errorf("scratch dir should be preserved after soft delete: %v", err)
	}

	// It shows up in the deleted list.
	sendControl(t, w, "list", protocol.ListMsg{Deleted: true})

	var deleted protocol.SessionListMsg

	_ = protocol.DecodePayload(readControl(t, r), &deleted)

	if len(deleted.Sessions) != 1 || deleted.Sessions[0].ID != info.ID {
		t.Fatalf("expected soft-deleted session in --deleted list, got %+v", deleted.Sessions)
	}

	// Restore: back in the live list.
	sendControl(t, w, "restore", protocol.RestoreMsg{SessionID: info.ID})

	if resp := readControl(t, r); resp.Type == "error" {
		t.Fatalf("restore failed: %v", resp)
	}

	sendControl(t, w, "list", struct{}{})

	var relive protocol.SessionListMsg

	_ = protocol.DecodePayload(readControl(t, r), &relive)

	if len(relive.Sessions) != 1 || relive.Sessions[0].ID != info.ID {
		t.Errorf("restored session should be back in the live list, got %+v", relive.Sessions)
	}

	// Purge: gone for good, scratch reclaimed.
	sendControl(t, w, "delete", protocol.DeleteMsg{SessionID: info.ID, Purge: true})

	if resp := readControl(t, r); resp.Type == "error" {
		t.Fatalf("purge failed: %v", resp)
	}

	if _, err := os.Stat(scratchDir); !os.IsNotExist(err) {
		t.Errorf("scratch dir %s should be removed after purge", scratchDir)
	}
}

func TestMessaging(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "msg_pub", protocol.MsgPubMsg{
		Stream: "blether", Body: "hello from test", SenderName: "test", NoReply: true,
	})

	pubResp := readControl(t, r)
	if pubResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(pubResp, &e)
		t.Fatalf("pub error: %s", e.Message)
	}

	sendControl(t, w, "msg_pub", protocol.MsgPubMsg{
		Stream: "blether", Body: "second message", SenderName: "test",
	})
	readControl(t, r)

	sendControl(t, w, "msg_sub", protocol.MsgSubMsg{
		Stream: "blether",
	})

	msg1 := readControl(t, r)
	if msg1.Type != "msg_message" {
		t.Fatalf("expected msg_message, got %s", msg1.Type)
	}

	var firstMessage daemon.Message
	if err := protocol.DecodePayload(msg1, &firstMessage); err != nil {
		t.Fatalf("decode first message: %v", err)
	}

	if !firstMessage.NoReply {
		t.Error("no_reply did not survive integration publish/read round trip")
	}

	msg2 := readControl(t, r)
	if msg2.Type != "msg_message" {
		t.Fatalf("expected msg_message, got %s", msg2.Type)
	}

	var secondMessage daemon.Message
	if err := protocol.DecodePayload(msg2, &secondMessage); err != nil {
		t.Fatalf("decode second message: %v", err)
	}

	if secondMessage.NoReply {
		t.Error("default message unexpectedly became no-reply")
	}

	done := readControl(t, r)
	if done.Type != "msg_done" {
		t.Fatalf("expected msg_done, got %s", done.Type)
	}

	sendControl(t, w, "msg_topics", protocol.MsgTopicsMsg{})

	topicsResp := readControl(t, r)
	if topicsResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(topicsResp, &e)
		t.Fatalf("topics error: %s", e.Message)
	}
}

func TestMultipleSessions(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	for i := range 3 {
		sendControl(t, w, "create", protocol.CreateMsg{
			Name: fmt.Sprintf("croft-%c", rune('a'+i)), Agent: "echo",
			RepoPath: env.repo, Base: "main",
		})

		resp := readControl(t, r)
		if resp.Type == "error" {
			var e protocol.ErrorMsg

			_ = protocol.DecodePayload(resp, &e)
			t.Fatalf("create %d error: %s", i, e.Message)
		}
	}

	sendControl(t, w, "list", struct{}{})
	listResp := readControl(t, r)

	var list protocol.SessionListMsg

	_ = protocol.DecodePayload(listResp, &list)

	if len(list.Sessions) != 3 {
		t.Errorf("expected 3 sessions, got %d", len(list.Sessions))
	}
}

func TestResumeAlreadyRunning(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "canny", Agent: "echo", RepoPath: env.repo, Base: "main",
	})
	createResp := readControl(t, r)

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)

	sendControl(t, w, "resume", protocol.ResumeMsg{SessionID: info.ID})

	resumeResp := readControl(t, r)
	if resumeResp.Type == "error" {
		t.Fatal("resume of running session should succeed (no-op)")
	}

	var resumed protocol.SessionInfo

	_ = protocol.DecodePayload(resumeResp, &resumed)

	if resumed.Status != "running" {
		t.Errorf("status = %q, want running", resumed.Status)
	}
}

func TestDeleteNonexistent(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "delete", protocol.DeleteMsg{SessionID: "nonexistent"})

	resp := readControl(t, r)
	if resp.Type != "error" {
		t.Errorf("expected error for nonexistent delete, got %s", resp.Type)
	}
}

func TestStopNonexistent(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "stop", protocol.StopMsg{SessionID: "nonexistent"})

	resp := readControl(t, r)
	if resp.Type != "error" {
		t.Errorf("expected error for nonexistent stop, got %s", resp.Type)
	}
}

func TestAttachAndDetach(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "neep", Agent: "echo", RepoPath: env.repo, Base: "main",
	})
	createResp := readControl(t, r)

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)

	sendControl(t, w, "attach", protocol.AttachMsg{SessionID: info.ID, TerminalOwned: true})

	attachResp := readControl(t, r)
	if attachResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(attachResp, &e)
		t.Fatalf("attach error: %s", e.Message)
	}

	if attachResp.Type != "terminal_owned_attached" {
		t.Fatalf("expected terminal_owned_attached, got %s", attachResp.Type)
	}

	sendControl(t, w, "detach", struct{}{})

	detachResp := readControl(t, r)
	if detachResp.Type != "detached" {
		t.Fatalf("expected detached, got %s", detachResp.Type)
	}
}

func TestAttachKicksPreviousClient(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r1, w1 := env.connect(t)
	handshake(t, r1, w1)

	sendControl(t, w1, "create", protocol.CreateMsg{
		Name: "whin", Agent: "echo", RepoPath: env.repo, Base: "main",
	})
	createResp := readControl(t, r1)

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)

	sendControl(t, w1, "attach", protocol.AttachMsg{SessionID: info.ID, TerminalOwned: true})

	attachResp := readControl(t, r1)
	if attachResp.Type != "terminal_owned_attached" {
		t.Fatalf("expected terminal_owned_attached, got %s", attachResp.Type)
	}

	// The list reply proves that the first client's attach has been registered.
	sendControl(t, w1, "list", struct{}{})

	if listResp := readControl(t, r1); listResp.Type != "session_list" {
		t.Fatalf("expected session_list, got %s", listResp.Type)
	}

	r2, w2 := env.connect(t)
	handshake(t, r2, w2)
	sendControl(t, w2, "attach", protocol.AttachMsg{SessionID: info.ID, TerminalOwned: true})

	kickResp := readControl(t, r1)
	if kickResp.Type != "detached" {
		t.Fatalf("expected old client to get detached, got %s", kickResp.Type)
	}

	var d protocol.DetachedMsg

	_ = protocol.DecodePayload(kickResp, &d)

	if d.Reason != "replaced" {
		t.Errorf("detach reason = %q, want %q", d.Reason, "replaced")
	}

	newAttach := readControl(t, r2)
	if newAttach.Type != "terminal_owned_attached" {
		t.Fatalf("expected new client attached, got %s", newAttach.Type)
	}
}

func TestTypeDeliversInput(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "speir", Agent: "echo", RepoPath: env.repo, Base: "main",
	})

	createResp := readControl(t, r)
	if createResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(createResp, &e)
		t.Fatalf("create error: %s", e.Message)
	}

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)

	// Wait for the echo agent ("echo 'ready'; exec cat") to start.
	ptySess, ok := env.sm.GetPTY(info.ID)
	if !ok {
		t.Fatal("PTY session not found")
	}

	ready := false

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if tail, err := ptySess.ScrollbackFile().TailBytes(4096); err == nil {
			if strings.Contains(string(tail), "ready") {
				ready = true
				break
			}
		}

		time.Sleep(50 * time.Millisecond)
	}

	if !ready {
		t.Fatal("timed out waiting for echo agent to become ready")
	}

	// Send type command — cat should echo the text back.
	sendControl(t, w, "type", protocol.TypeMsg{
		SessionID: info.ID,
		Input:     "hello-from-speir",
	})

	typeResp := readControl(t, r)
	if typeResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(typeResp, &e)
		t.Fatalf("type error: %s", e.Message)
	}

	if typeResp.Type != "typed" {
		t.Fatalf("expected typed, got %s", typeResp.Type)
	}

	// Verify the text appears in the scrollback (echoed by cat).
	found := false

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if tail, err := ptySess.ScrollbackFile().TailBytes(4096); err == nil {
			if strings.Contains(string(tail), "hello-from-speir") {
				found = true
				break
			}
		}

		time.Sleep(50 * time.Millisecond)
	}

	if !found {
		t.Error("typed text not found in scrollback — input was not delivered to the session")
	}
}

func TestTypeWakesSleepingAgent(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	// The "sleeper" agent only reads stdin inside a SIGWINCH trap handler.
	// Without the Poke (SIGWINCH), typed input would never be consumed.
	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "bothy", Agent: "sleeper", NoRepo: true,
	})

	createResp := readControl(t, r)
	if createResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(createResp, &e)
		t.Fatalf("create error: %s", e.Message)
	}

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)

	ptySess, ok := env.sm.GetPTY(info.ID)
	if !ok {
		t.Fatal("PTY session not found")
	}

	ready := false

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if tail, err := ptySess.ScrollbackFile().TailBytes(4096); err == nil {
			if strings.Contains(string(tail), "ready") {
				ready = true
				break
			}
		}

		time.Sleep(50 * time.Millisecond)
	}

	if !ready {
		t.Fatal("timed out waiting for sleeper agent to become ready")
	}

	sendControl(t, w, "type", protocol.TypeMsg{
		SessionID: info.ID,
		Input:     "bothy-input",
	})

	typeResp := readControl(t, r)
	if typeResp.Type != "typed" {
		t.Fatalf("expected typed, got %s", typeResp.Type)
	}

	// The sleeper only reads stdin in its SIGWINCH trap. If the Poke
	// didn't send SIGWINCH, the input would never appear in output.
	found := false
	logPath := filepath.Join(env.tmpDir, "logs", info.ID+".log")

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tail, err := ptySess.ScrollbackFile().TailBytes(4096)
		if err != nil {
			// The exit watcher may close the live scrollback between prompt exit
			// and this observation. Its test-owned log remains authoritative.
			tail, err = os.ReadFile(logPath)
		}

		if err == nil && strings.Contains(string(tail), "got:bothy-input") {
			found = true
			break
		}

		time.Sleep(50 * time.Millisecond)
	}

	if !found {
		t.Error("sleeper agent did not read input — SIGWINCH poke failed to wake the process")
	}

	// Wait for the sleeper process to fully exit before teardown closes the
	// message store, avoiding a race where the exit handler publishes a
	// status change to a closed DB.
	select {
	case <-ptySess.Done():
	case <-time.After(5 * time.Second):
		t.Error("timed out waiting for sleeper to exit")
	}
}

func TestTypeExitedSessionFails(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "haar", Agent: "echo", RepoPath: env.repo, Base: "main",
	})
	createResp := readControl(t, r)

	var info protocol.SessionInfo

	_ = protocol.DecodePayload(createResp, &info)

	// Stop the session so the process exits.
	sendControl(t, w, "stop", protocol.StopMsg{SessionID: info.ID})

	stopResp := readControl(t, r)
	if stopResp.Type == "error" {
		var e protocol.ErrorMsg

		_ = protocol.DecodePayload(stopResp, &e)
		t.Fatalf("stop error: %s", e.Message)
	}

	// Wait for the process to actually exit. The echo agent exits almost
	// immediately, so the watcher may already have removed the PTY from the
	// live session map — that just means it has already exited, so only wait
	// on Done() while the PTY handle is still tracked.
	if ptySess, ok := env.sm.GetPTY(info.ID); ok {
		select {
		case <-ptySess.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for session to exit")
		}
	}

	// Type into the exited session — should get an error.
	sendControl(t, w, "type", protocol.TypeMsg{
		SessionID: info.ID,
		Input:     "fash",
	})

	typeResp := readControl(t, r)
	if typeResp.Type != "error" {
		t.Errorf("expected error for type into exited session, got %s", typeResp.Type)
	}
}

func TestUnknownAgent(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	r, w := env.connect(t)
	handshake(t, r, w)

	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "thrawn", Agent: "nonexistent-agent", RepoPath: env.repo, Base: "main",
	})

	resp := readControl(t, r)
	if resp.Type != "error" {
		t.Fatalf("expected error for unknown agent, got %s", resp.Type)
	}
}

func TestScenarioMirrorSharedSourceLifecycle(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	root, err := os.MkdirTemp(home, "graith-integration-mirror-*")
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(root) })

	backend := filepath.Join(root, "nono-stub")
	if err := os.WriteFile(backend, []byte("#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then\n  echo 'nono 0.66.0'\n  exit 0\nfi\nwhile [ \"$#\" -gt 0 ]; do\n  if [ \"$1\" = \"--\" ]; then\n    shift\n    exec \"$@\"\n  fi\n  shift\ndone\nexit 64\n"), 0o755); err != nil { //nolint:gosec // G306: test backend stub must be executable
		t.Fatal(err)
	}

	// resolveGrBin derives its lookup name from os.Args[0]. Give it a stable
	// executable outside /tmp: nono deliberately rejects read-only grants under
	// default-writable prefixes, including Go's temporary test-binary directory.
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}

	grBin := filepath.Join(binDir, filepath.Base(os.Args[0]))
	if err := os.WriteFile(grBin, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil { //nolint:gosec // G306: test binary stub must be executable
		t.Fatal(err)
	}

	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	env := setupAt(t, root, func(cfg *config.Config) {
		cfg.Sandbox = config.SandboxConfig{Enabled: true, Backend: "nono", Command: backend}
		cfg.Orchestrator.Enabled = true
		cfg.Orchestrator.Agent = "echo"
	})
	defer env.teardown()

	// Bootstrap the real authenticated orchestrator synchronously so the wire
	// lifecycle below does not depend on an unrelated config-reload goroutine.
	orchestrator, err := env.sm.CreateOrchestratorForIntegration(context.Background())
	if err != nil {
		t.Fatalf("create orchestrator: %v", err)
	}

	r, w := env.connect(t)
	handshake(t, r, w)
	sendControl(t, w, "create", protocol.CreateMsg{
		Name: "subject", Agent: "echo", RepoPath: env.repo, Base: "main",
	})

	created := readControl(t, r)
	if created.Type == "error" {
		var msg protocol.ErrorMsg

		_ = protocol.DecodePayload(created, &msg)
		t.Fatalf("create subject: %s", msg.Message)
	}

	var subject protocol.SessionInfo

	_ = protocol.DecodePayload(created, &subject)
	sentinel := filepath.Join(subject.WorktreePath, "dreich-uncommitted.txt")

	if err := os.WriteFile(sentinel, []byte("shared view\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Stop the source through the real control path and wait for its process
	// watcher to commit the stopped state. Its worktree must remain available to
	// the scenario without relaunching the source agent.
	sendControl(t, w, "stop", protocol.StopMsg{SessionID: subject.ID})

	if response := readControl(t, r); response.Type == "error" {
		var msg protocol.ErrorMsg

		_ = protocol.DecodePayload(response, &msg)
		t.Fatalf("stop subject: %s", msg.Message)
	}

	if ptySess, ok := env.sm.GetPTY(subject.ID); ok {
		select {
		case <-ptySess.Done():
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for subject to stop")
		}
	}

	deadline := time.Now().Add(5 * time.Second)

	for {
		stopped, ok := env.sm.Get(subject.ID)
		if ok && stopped.Status == daemon.StatusStopped {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("subject did not reach stopped state: %+v", stopped)
		}

		time.Sleep(25 * time.Millisecond)
	}

	assertSubjectPreserved := func(stage string) {
		t.Helper()

		preserved, ok := env.sm.Get(subject.ID)
		if !ok {
			t.Fatalf("%s: shared source was removed", stage)
		}

		if preserved.Status != daemon.StatusStopped || preserved.PID != 0 {
			t.Errorf("%s: shared source was resumed: status=%q pid=%d", stage, preserved.Status, preserved.PID)
		}

		if preserved.WorktreePath != subject.WorktreePath || preserved.ScenarioID != "" {
			t.Errorf("%s: shared source ownership changed: %+v", stage, preserved)
		}

		if body, readErr := os.ReadFile(sentinel); readErr != nil || string(body) != "shared view\n" {
			t.Errorf("%s: shared source worktree changed: body=%q err=%v", stage, body, readErr)
		}
	}

	assertSubjectPreserved("before scenario start")

	sendControlWithToken(t, w, "scenario_start", protocol.ScenarioStartMsg{
		ParentSessionID:    subject.ID, // direct handlers must ignore a spoofed owner
		InitiatorSessionID: subject.ID, // direct handlers must also ignore a spoofed initiator
		Name:               "strath-readers-{short_id}",
		Sessions: []protocol.ScenarioSessionInput{
			{Name: "subject", Repo: env.repo, Agent: "echo", Shared: true},
			{Name: "{scenario}-reader", Mirror: "subject", Agent: "echo", Role: "auditor"},
		},
	}, orchestrator.Token)

	started := readControl(t, r)
	if started.Type == "error" {
		var msg protocol.ErrorMsg

		_ = protocol.DecodePayload(started, &msg)
		t.Fatalf("scenario_start: %s", msg.Message)
	}

	var record protocol.ScenarioRecord

	_ = protocol.DecodePayload(started, &record)
	if len(record.Sessions) != 2 || record.Sessions[0].Name != "subject" ||
		record.Sessions[1].Name != record.Name+"-reader" || record.Sessions[1].Mirror != "subject" ||
		record.Render == nil || record.Render.AuthoredName != "strath-readers-{short_id}" ||
		record.Render.Parent.SessionID != orchestrator.ID || record.Render.Initiator.SessionID != orchestrator.ID {
		t.Fatalf("scenario record = %+v, want mirrored reader", record)
	}

	reader, ok := env.sm.Get(record.Sessions[1].SessionID)
	if !ok || !reader.Mirror || reader.MirrorSourceID != subject.ID || reader.WorktreePath != subject.WorktreePath {
		t.Fatalf("reader state = %+v, want exact subject mirror", reader)
	}

	if body, readErr := os.ReadFile(filepath.Join(reader.WorktreePath, "dreich-uncommitted.txt")); readErr != nil || string(body) != "shared view\n" {
		t.Fatalf("reader does not see uncommitted source file: body=%q err=%v", body, readErr)
	}

	assertSubjectPreserved("scenario start")

	sendControl(t, w, "scenario_status", protocol.ScenarioStatusMsg{Name: record.Name})

	var status protocol.ScenarioStatusResponse

	_ = protocol.DecodePayload(readControl(t, r), &status)
	if status.Scenario.Sessions[1].Mirror != "subject" {
		t.Errorf("status lost mirror relationship: %+v", status.Scenario.Sessions)
	}

	operations := []struct {
		msgType string
		payload any
	}{
		{"scenario_stop", protocol.ScenarioStopMsg{Name: record.Name}},
		{"scenario_resume", protocol.ScenarioResumeMsg{Name: record.Name}},
		{"scenario_delete", protocol.ScenarioDeleteMsg{Name: record.Name}},
	}
	for _, operation := range operations {
		sendControl(t, w, operation.msgType, operation.payload)

		if response := readControl(t, r); response.Type == "error" {
			var msg protocol.ErrorMsg

			_ = protocol.DecodePayload(response, &msg)
			t.Fatalf("%s: %s", operation.msgType, msg.Message)
		}

		if operation.msgType == "scenario_stop" {
			deadline = time.Now().Add(5 * time.Second)

			for {
				stoppedReader, exists := env.sm.Get(reader.ID)
				if exists && stoppedReader.Status == daemon.StatusStopped {
					break
				}

				if time.Now().After(deadline) {
					t.Fatalf("reader did not reach stopped state: %+v", stoppedReader)
				}

				time.Sleep(25 * time.Millisecond)
			}
		}

		assertSubjectPreserved(operation.msgType)
	}

	if _, ok := env.sm.Get(subject.ID); !ok {
		t.Error("scenario delete removed shared source")
	}
}

// TestEnsureDaemonReachesFailClosedDaemon is the composed end-to-end regression
// test for PR #1066: it drives the real client.EnsureDaemon against a real
// HandleConnection running behind a Unix listener with a human token provisioned
// — the exact cross-layer interaction the v0.67.1 regression wedged, which the
// per-layer unit tests only exercise in halves.
//
// It validates the combined post-fix behaviour: the probe recognises the live
// fail-closed daemon and returns its connection instead of trying (and, under
// go test, failing) to autostart a doomed second one. It does NOT isolate either
// half of the fix — the two protections are complementary, so with a human token
// present the probe still passes if only one is removed (handshake_ok covers the
// daemon exemption; error-as-alive covers the client side). Each half is locked
// independently by the unit tests (TestHandshakeTokenlessLocalAllowedWithHumanToken
// on the daemon, TestDaemonRespondsTrueOnAuthError on the client); this test
// guards their end-to-end composition.
func TestEnsureDaemonReachesFailClosedDaemon(t *testing.T) {
	env := setup(t)
	defer env.teardown()

	// Isolate from any ambient session token so resolveClientToken exercises the
	// human-token fallback (the human-CLI path).
	t.Setenv("GRAITH_TOKEN", "")

	// A served daemon always has a human token (setup provisions one), so this is
	// the production shape of the regression.
	t.Run("human token present", func(t *testing.T) {
		paths := config.Paths{
			SocketPath:     env.socket,
			HumanTokenFile: filepath.Join(env.tmpDir, "data", "human.token"),
		}

		conn, err := client.EnsureDaemonConfigured(config.Default(), paths, "")
		if err != nil {
			t.Fatalf("EnsureDaemon against a live fail-closed daemon: %v", err)
		}

		if conn == nil {
			t.Fatal("EnsureDaemon returned a nil connection for a live daemon")
		}

		_ = conn.Close()
	})

	// A sandboxed agent that can read neither GRAITH_TOKEN nor human.token probes
	// tokenless. Fix A (handshake exempt from the auth gate) means the daemon
	// still answers handshake_ok, so the probe reaches it rather than wedging.
	t.Run("tokenless probe", func(t *testing.T) {
		paths := config.Paths{
			SocketPath:     env.socket,
			HumanTokenFile: filepath.Join(env.tmpDir, "data", "absent.token"),
		}

		conn, err := client.EnsureDaemonConfigured(config.Default(), paths, "")
		if err != nil {
			t.Fatalf("tokenless EnsureDaemon against a live fail-closed daemon: %v", err)
		}

		if conn == nil {
			t.Fatal("EnsureDaemon returned a nil connection for a live daemon")
		}

		_ = conn.Close()
	})
}
