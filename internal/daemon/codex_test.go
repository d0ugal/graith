package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/d0ugal/graith/internal/config"
	"github.com/d0ugal/graith/internal/protocol"
)

// TestOptionArgs locks the #1186 fix as re-expressed through config-driven
// option_args (#1236): a codex session's model (and typed options) must be
// turned into real CLI flags by the built-in [agents.codex] option_args groups.
// The regression is the first case — before #1186 a model set on a codex session
// produced no `--model` flag and the session silently ran on Codex's default
// model. The default codex/claude agents are loaded from the embedded config so
// this test also proves default_config.toml carries the right groups.
func TestOptionArgs(t *testing.T) {
	def := config.Default()
	codex := def.Agents["codex"]
	claude := def.Agents["claude"]

	tests := []struct {
		name  string
		agent config.Agent
		model string
		opts  *config.CodexOptions
		want  []string
	}{
		{
			name:  "codex model becomes --model (regression #1186)",
			agent: codex,
			model: "gpt-5.1-codex",
			want:  []string{"--model", "gpt-5.1-codex"},
		},
		{
			name:  "codex with no model or options yields nil",
			agent: codex,
			want:  nil,
		},
		{
			name:  "non-codex agent (claude) has no option_args, so no flags",
			agent: claude,
			model: "opus",
			opts:  &config.CodexOptions{Profile: "braw", WebSearch: true},
			want:  nil,
		},
		{
			name:  "all options in stable order",
			agent: codex,
			model: "gpt-5.1-codex",
			opts: &config.CodexOptions{
				Profile:         "braw",
				ReasoningEffort: "high",
				ServiceTier:     "flex",
				WebSearch:       true,
			},
			want: []string{
				"--model", "gpt-5.1-codex",
				"--profile", "braw",
				"-c", "model_reasoning_effort=high",
				"-c", "service_tier=flex",
				"--search",
			},
		},
		{
			name:  "options without a model omit --model",
			agent: codex,
			opts:  &config.CodexOptions{ReasoningEffort: "low"},
			want:  []string{"-c", "model_reasoning_effort=low"},
		},
		{
			name:  "web search false emits no --search",
			agent: codex,
			opts:  &config.CodexOptions{WebSearch: false, Profile: "canny"},
			want:  []string{"--profile", "canny"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vars := config.TemplateVars{Model: tt.model}

			got, err := optionArgs(tt.agent, vars, tt.opts)
			if err != nil {
				t.Fatalf("optionArgs: %v", err)
			}

			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("optionArgs(model=%q, %+v) = %v, want %v", tt.model, tt.opts, got, tt.want)
			}
		})
	}
}

func TestCodexStatePtr(t *testing.T) {
	if got := codexStatePtr(config.CodexOptions{}); got != nil {
		t.Errorf("codexStatePtr(zero) = %v, want nil", got)
	}

	in := config.CodexOptions{Profile: "braw"}

	got := codexStatePtr(in)
	if got == nil || *got != in {
		t.Fatalf("codexStatePtr(%+v) = %v, want pointer to equal value", in, got)
	}

	// Must be an independent copy, not an alias of the caller's value.
	got.Profile = "thrawn"
	if in.Profile != "braw" {
		t.Error("codexStatePtr aliased the caller's struct")
	}
}

func TestCloneCodexOptions(t *testing.T) {
	if got := cloneCodexOptions(nil); got != nil {
		t.Errorf("cloneCodexOptions(nil) = %v, want nil", got)
	}

	src := &config.CodexOptions{Profile: "braw", WebSearch: true}

	got := cloneCodexOptions(src)
	if got == src {
		t.Fatal("cloneCodexOptions returned the same pointer (aliased)")
	}

	if *got != *src {
		t.Fatalf("cloneCodexOptions(%+v) = %+v, want equal value", *src, *got)
	}

	got.Profile = "thrawn"
	if src.Profile != "braw" {
		t.Error("cloneCodexOptions aliased the source struct's data")
	}
}

func TestCodexOptsFromMsg(t *testing.T) {
	if got := codexOptsFromMsg(nil); !got.IsZero() {
		t.Errorf("codexOptsFromMsg(nil) = %+v, want zero", got)
	}

	in := &protocol.CodexOptions{
		Profile: "canny", ReasoningEffort: "high", ServiceTier: "fast", WebSearch: true,
	}

	want := config.CodexOptions{
		Profile: "canny", ReasoningEffort: "high", ServiceTier: "fast", WebSearch: true,
	}
	if got := codexOptsFromMsg(in); got != want {
		t.Errorf("codexOptsFromMsg(%+v) = %+v, want %+v", in, got, want)
	}
}

// TestCreateRejectsCodexOptionsForNonCodexAgent locks the guard that Codex-only
// options can't be silently dropped against another agent.
func TestCreateRejectsCodexOptionsForNonCodexAgent(t *testing.T) {
	sm := newTestSessionManager(t)

	_, err := sm.Create(CreateOpts{
		Name:      "thrawn-mix",
		AgentName: "claude",
		Codex:     config.CodexOptions{Profile: "braw"},
		Rows:      24,
		Cols:      80,
	})
	assertErrContains(t, err, "require --agent codex")
}

// TestCodexOptsForAgent locks the codex-only invariant used by fork/migrate:
// options survive only when the target agent is codex, so a non-codex session
// never persists an orphan codex block.
func TestCodexOptsForAgent(t *testing.T) {
	opts := &config.CodexOptions{Profile: "braw"}

	if got := codexOptsForAgent("codex", opts); got != opts {
		t.Errorf("codexOptsForAgent(codex, …) = %v, want the same options", got)
	}

	if got := codexOptsForAgent("claude", opts); got != nil {
		t.Errorf("codexOptsForAgent(claude, …) = %v, want nil", got)
	}

	if got := codexOptsForAgent("codex", nil); got != nil {
		t.Errorf("codexOptsForAgent(codex, nil) = %v, want nil", got)
	}
}

// TestCloneSessionStateCopiesCodex locks that a session snapshot doesn't alias
// the daemon-owned Codex pointer — mutating the clone must not touch the live
// state (the same discipline as Includes / CI.FailingChecks).
func TestCloneSessionStateCopiesCodex(t *testing.T) {
	live := &SessionState{
		ID:    "braw",
		Codex: &config.CodexOptions{Profile: "canny"},
	}

	clone := cloneSessionState(live)
	if clone.Codex == live.Codex {
		t.Fatal("cloneSessionState aliased the Codex pointer")
	}

	clone.Codex.Profile = "thrawn"
	if live.Codex.Profile != "canny" {
		t.Error("mutating the clone's Codex changed the live session state")
	}
}

// TestCodexModelPassedOnLaunchAndResume is the end-to-end regression lock for
// #1186: a codex session created with a model must have `--model <model>`
// appended to the launched argv — and, crucially, again on resume (restart),
// which is exactly the path that silently dropped the model before the fix.
func TestCodexModelPassedOnLaunchAndResume(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh not available")
	}

	repoDir := initTempGitRepo(t)
	sm, recordPath := newCodexRecorderManager(t, repoDir)

	const model = "gpt-5.1-codex"

	created, err := sm.Create(CreateOpts{
		Name: "canny", AgentName: "codex", RepoPath: repoDir, BaseBranch: "main",
		Model: model, Rows: 24, Cols: 80,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	id := created.ID

	t.Cleanup(func() { stopAndClosePTY(sm, id) })

	argv := waitForRecordedArgv(t, recordPath, "--model")
	assertContiguousPair(t, argv, "--model", model)

	// Resume (restart) is where the model was dropped before the fix.
	if err := os.Remove(recordPath); err != nil {
		t.Fatalf("remove record before resume: %v", err)
	}

	if err := sm.Stop(id); err != nil {
		t.Fatalf("Stop() error = %v", err)
	}

	waitForStatus(t, sm, id, StatusStopped)

	if _, err := sm.Restart(id, 24, 80); err != nil {
		t.Fatalf("Restart() error = %v", err)
	}

	argv = waitForRecordedArgv(t, recordPath, "--model")
	assertContiguousPair(t, argv, "--model", model)
}

// TestCodexDefaultModelAndOverridePassedExactlyOnce proves that agent defaults
// use the same option_args adapter as explicit values. It covers creation and
// restart, then verifies an explicit value replaces (rather than appends to)
// the configured default.
func TestCodexDefaultModelAndOverridePassedExactlyOnce(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("/bin/sh not available")
	}

	repoDir := initTempGitRepo(t)
	sm, recordPath := newCodexRecorderManager(t, repoDir)
	cfg := sm.Config()
	codex := cfg.Agents["codex"]
	codex.DefaultModel = "gpt-5.6-terra"
	cfg.Agents["codex"] = codex
	sm.cfg = cfg

	created, err := sm.Create(CreateOpts{Name: "canny", AgentName: "codex", RepoPath: repoDir, BaseBranch: "main", Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("Create(default) error = %v", err)
	}

	t.Cleanup(func() { stopAndClosePTY(sm, created.ID) })

	argv := waitForRecordedArgv(t, recordPath, "--model")
	assertModelArgOccursOnce(t, argv, "gpt-5.6-terra")

	if err := os.Remove(recordPath); err != nil {
		t.Fatalf("remove record before restart: %v", err)
	}

	if err := sm.Stop(created.ID); err != nil {
		t.Fatalf("Stop(default) error = %v", err)
	}

	waitForStatus(t, sm, created.ID, StatusStopped)
	sm.mu.Lock()
	sm.state.Sessions[created.ID].Model = "" // Simulate a session created before default_model existed.
	sm.mu.Unlock()

	restarted, err := sm.Restart(created.ID, 24, 80)
	if err != nil {
		t.Fatalf("Restart(default) error = %v", err)
	}

	if restarted.Model != "gpt-5.6-terra" {
		t.Errorf("Restart(default) Model = %q, want configured default", restarted.Model)
	}

	argv = waitForRecordedArgv(t, recordPath, "--model")
	assertModelArgOccursOnce(t, argv, "gpt-5.6-terra")

	if err := sm.Stop(created.ID); err != nil {
		t.Fatalf("Stop before override error = %v", err)
	}

	waitForStatus(t, sm, created.ID, StatusStopped)

	if err := os.Remove(recordPath); err != nil {
		t.Fatalf("remove record before override: %v", err)
	}

	override, err := sm.Create(CreateOpts{Name: "braw", AgentName: "codex", RepoPath: repoDir, BaseBranch: "main", Model: "gpt-5.6-sol", Rows: 24, Cols: 80})
	if err != nil {
		t.Fatalf("Create(override) error = %v", err)
	}

	t.Cleanup(func() { stopAndClosePTY(sm, override.ID) })

	argv = waitForRecordedArgv(t, recordPath, "--model")
	assertModelArgOccursOnce(t, argv, "gpt-5.6-sol")
}

func assertModelArgOccursOnce(t *testing.T, argv []string, want string) {
	t.Helper()

	count := 0

	for i := 0; i+1 < len(argv); i++ {
		if argv[i] == "--model" {
			count++

			if argv[i+1] != want {
				t.Fatalf("model value = %q, want %q; argv = %v", argv[i+1], want, argv)
			}
		}
	}

	if count != 1 {
		t.Fatalf("--model count = %d, want 1; argv = %v", count, argv)
	}
}

// newCodexRecorderManager builds a SessionManager whose "codex" agent is a shell
// script that records its launch argv to recordPath (mirrors newRecorderManager
// but keyed on codex). The option_args groups carry over from the embedded
// default so the model/typed-option adapter still fires (issue #1236); only the
// launch command is swapped for the recorder script.
func newCodexRecorderManager(t *testing.T, repoDir string) (*SessionManager, string) {
	t.Helper()

	dir := t.TempDir()
	recordPath := filepath.Join(dir, "argv.txt")

	// Bound codex's async id-capture scan to an empty dir so it never touches the
	// real ~/.codex.
	t.Setenv("CODEX_HOME", t.TempDir())

	script := `printf '%s\n' "$0" "$@" > "$GRAITH_ARGS_RECORD"; exec cat`

	cfg := config.Default()
	cfg.FetchOnCreate = false
	cfg.Agents["codex"] = config.Agent{
		NonInteractiveArgs: []string{},
		Command:            "sh",
		Args:               []string{"-c", script},
		ResumeArgs:         []string{"-c", script},
		ForkArgs:           []string{"-c", script},
		Env:                map[string]string{"GRAITH_ARGS_RECORD": recordPath},
		OptionArgs:         cfg.Agents["codex"].OptionArgs,
		AddDirArgs:         cfg.Agents["codex"].AddDirArgs,
	}
	cfg.Repos = []config.RepoConfig{{Path: repoDir}}

	sm := NewSessionManager(cfg, config.Paths{
		StateFile:  filepath.Join(dir, "state.json"),
		DataDir:    dir,
		LogDir:     dir,
		RuntimeDir: dir,
		TmpDir:     filepath.Join(dir, "tmp"),
	}, slog.Default())
	sm.sandboxResolver = func(string) (bool, error) { return false, nil }

	return sm, recordPath
}

func TestCodexUpdatedModelOnNextLaunch(t *testing.T) {
	repoDir := initTempGitRepo(t)
	sm, recordPath := newCodexRecorderManager(t, repoDir)
	agent := sm.cfg.Agents["codex"]
	agent.Args = append(agent.Args, "braw-recorder")
	sm.cfg.Agents["codex"] = agent

	created, err := sm.Create(CreateOpts{Name: "braw", AgentName: "codex", RepoPath: repoDir, BaseBranch: "main", Rows: 24, Cols: 80})
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { stopAndClosePTY(sm, created.ID) })
	waitForRecordedArgv(t, recordPath, "braw-recorder")

	if created.Model != "" {
		t.Fatalf("initial model = %q, want an unset model", created.Model)
	}

	model := "gpt-5.6-sol"

	updated, err := sm.UpdateMetadata(created.ID, SessionUpdate{Model: &model})
	if err != nil {
		t.Fatal(err)
	}

	if updated.Model != model || updated.Status != StatusRunning || updated.PID != created.PID || updated.LaunchGeneration != created.LaunchGeneration {
		t.Fatalf("update changed the live launch or lost the model: %+v", updated)
	}

	for _, arg := range waitForRecordedArgv(t, recordPath, "braw-recorder") {
		if arg == "--model" {
			t.Fatal("running process was launched with a model flag after update")
		}
	}

	for _, launch := range []struct {
		name string
		run  func(string, uint16, uint16) (SessionState, error)
	}{
		{name: "restart", run: sm.Restart},
		{name: "resume", run: sm.Resume},
	} {
		t.Run(launch.name, func(t *testing.T) {
			if err := sm.Stop(created.ID); err != nil {
				t.Fatal(err)
			}

			waitForStatus(t, sm, created.ID, StatusStopped)

			persisted, err := LoadState(sm.paths.StateFile)
			if err != nil {
				t.Fatal(err)
			}

			if got := persisted.Sessions[created.ID].Model; got != model {
				t.Fatalf("model on disk = %q, want %q", got, model)
			}

			if err := os.Remove(recordPath); err != nil {
				t.Fatal(err)
			}

			if _, err := launch.run(created.ID, 24, 80); err != nil {
				t.Fatal(err)
			}

			assertModelArgOccursOnce(t, waitForRecordedArgv(t, recordPath, model), model)
		})
	}
}
