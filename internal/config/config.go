package config

import (
	_ "embed"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/adrg/xdg"
	"github.com/d0ugal/graith/internal/dependencyhealth"
	"github.com/d0ugal/graith/internal/tools"
	"github.com/pelletier/go-toml/v2"
)

//go:embed default_config.toml
var defaultConfigTOML []byte

type Config struct {
	DefaultAgent     string        `toml:"default_agent"`
	GitHubUsername   string        `toml:"github_username"`
	BranchPrefix     string        `toml:"branch_prefix"`
	DataDir          string        `toml:"data_dir"`
	FetchOnCreate    bool          `toml:"fetch_on_create"`
	AgentPrompt      string        `toml:"agent_prompt"`
	AllowedRepoPaths []string      `toml:"allowed_repo_paths"`
	Repos            []RepoConfig  `toml:"repos"`
	StatusBar        StatusBar     `toml:"status_bar"`
	Keybindings      Keybindings   `toml:"keybindings"`
	Notifications    Notifications `toml:"notifications"`

	NotificationRules []NotificationInstructionRule `toml:"notification_instruction"`

	Messages         Messages                `toml:"messages"`
	Delete           Delete                  `toml:"delete"`
	GC               GCConfig                `toml:"gc"`
	Todo             TodoConfig              `toml:"todo"`
	Sandbox          SandboxConfig           `toml:"sandbox"`
	Status           StatusConfig            `toml:"status"`
	AgentInfo        AgentInfoConfig         `toml:"agent_info"`
	GitPull          GitPullConfig           `toml:"git_pull"`
	Launch           LaunchConfig            `toml:"launch"`
	Logging          LoggingConfig           `toml:"logging"`
	Telemetry        TelemetryConfig         `toml:"telemetry"`
	PRWatch          PRWatchConfig           `toml:"pr_watch"`
	SessionNavigator SessionNavigatorConfig  `toml:"session_navigator"`
	Orchestrator     OrchestratorConfig      `toml:"orchestrator"`
	Remote           RemoteConfig            `toml:"remote"`
	Input            InputConfig             `toml:"input"`
	Agents           map[string]Agent        `toml:"agents"`
	Triggers         []TriggerConfig         `toml:"trigger"`           // [[trigger]] array
	TriggersRuntime  TriggersRuntime         `toml:"triggers"`          // [triggers] table (daemon-wide settings)
	Headless         HeadlessConfig          `toml:"headless"`          // [headless] table (issue #1075)
	Updates          UpdatesConfig           `toml:"updates"`           // [updates] table (issue #1253)
	Detection        DetectionConfig         `toml:"detection"`         // [detection] table (issue #1241)
	ConfigReload     ConfigReload            `toml:"config"`            // [config] table (issue #1237)
	Tools            ToolsConfig             `toml:"tools"`             // [tools] table (issue #1238)
	Git              GitConfig               `toml:"git"`               // [git] table (issue #1238)
	Connection       ConnectionConfig        `toml:"connection"`        // [connection] table (issue #1242)
	DaemonService    DaemonServiceConfig     `toml:"daemon_service"`    // [daemon_service] table (issue #1473)
	TokenAccounting  TokenAccounting         `toml:"token_accounting"`  // [token_accounting] table (issue #1244)
	ResourceMonitor  ResourceMonitor         `toml:"resource_monitor"`  // [resource_monitor] table (issue #1244)
	Migration        MigrationConfig         `toml:"migration"`         // [migration] table (issue #1250)
	Transcript       TranscriptConfig        `toml:"transcript"`        // [transcript] table (issue #1250)
	Search           SearchConfig            `toml:"search"`            // [search] table (issue #1455)
	Limits           LimitsConfig            `toml:"limits"`            // [limits] table (issue #1252)
	Lifecycle        LifecycleConfig         `toml:"lifecycle"`         // [lifecycle] table (issue #1243)
	Terminal         TerminalConfig          `toml:"terminal"`          // [terminal] table (issue #1254)
	DependencyHealth dependencyhealth.Config `toml:"dependency_health"` // [dependency_health] opt-in daemon health signals

	// Warnings collects non-fatal configuration problems detected at load time
	// (e.g. conflicting keybindings). They are surfaced to the user but do not
	// prevent startup. Not serialised. See issue #1233.
	Warnings []string `toml:"-"`

	// SourceDir is the absolute directory containing the config.toml this Config
	// was loaded from. It anchors relative paths in the config (currently the
	// [tools] executable overrides) so they mean the same file regardless of the
	// process working directory or a later exec.Cmd.Dir. Empty for an in-memory
	// Default() with no source file. Not serialised. See issue #1293.
	SourceDir string `toml:"-"`
}

// ConfigReloadDebounceDefault is the quiet period the config-file watcher waits
// after the last write before reloading, used when [config] reload_debounce is
// unset. It coalesces an editor's write-truncate-write burst into one reload.
const ConfigReloadDebounceDefault = 200 * time.Millisecond

// ConfigReload is the [config] block: settings governing how graith handles its
// own configuration file. Currently just the hot-reload debounce, moved out of a
// bare literal in the watcher so `gr config show` reflects it (issue #1237).
type ConfigReload struct {
	// ReloadDebounce is the quiet period the file watcher waits after the last
	// write before reloading. Empty, unparseable, or non-positive uses the
	// default (ConfigReloadDebounceDefault).
	ReloadDebounce string `toml:"reload_debounce"`
}

// DaemonLogMaxBytesDefault is the structured daemon log rotation threshold.
// Rotation keeps whole slog records and may exceed the threshold by one record
// when a single log line is larger than the cap.
const DaemonLogMaxBytesDefault int64 = 100 * 1024 * 1024

// DaemonLogMaxBackupsDefault is how many rotated daemon.log.N files are retained.
const DaemonLogMaxBackupsDefault = 3

// LoggingConfig is the [logging] block for process-level daemon logs. Session
// scrollback logs are controlled separately by [lifecycle] max_log_bytes.
type LoggingConfig struct {
	// DaemonMaxBytes caps daemon.log before it rotates. Values < 0 fall back to
	// DaemonLogMaxBytesDefault; "0" disables rotation.
	DaemonMaxBytes int64 `toml:"daemon_max_bytes"`
	// DaemonMaxBackups is the number of daemon.log.N files to retain. Values < 0
	// fall back to DaemonLogMaxBackupsDefault; "0" keeps no old daemon logs.
	DaemonMaxBackups int `toml:"daemon_max_backups"`
}

// DaemonMaxBytesOrDefault returns the daemon.log rotation cap. A value < 0 means
// "use the default"; "0" is honoured as unlimited.
func (l LoggingConfig) DaemonMaxBytesOrDefault() int64 {
	if l.DaemonMaxBytes < 0 {
		return DaemonLogMaxBytesDefault
	}

	return l.DaemonMaxBytes
}

// DaemonMaxBackupsOrDefault returns how many rotated daemon.log.N files to keep.
// A value < 0 means "use the default"; "0" is honoured as no retention.
func (l LoggingConfig) DaemonMaxBackupsOrDefault() int {
	if l.DaemonMaxBackups < 0 {
		return DaemonLogMaxBackupsDefault
	}

	return l.DaemonMaxBackups
}

// ReloadDebounceDuration resolves the config-reload debounce. Empty, unparseable,
// or non-positive falls back to the default so a typo never busy-loops the
// watcher (Validate rejects a set-but-invalid value at load; this is the runtime
// fail-safe).
func (c ConfigReload) ReloadDebounceDuration() time.Duration {
	if strings.TrimSpace(c.ReloadDebounce) == "" {
		return ConfigReloadDebounceDefault
	}

	d, err := ParseDurationWithDays(c.ReloadDebounce)
	if err != nil || d <= 0 {
		return ConfigReloadDebounceDefault
	}

	return d
}

// UpdatesConfig is the [updates] block controlling the GitHub release check
// (issue #1253). It makes the previously hard-coded checker configurable for
// downstream forks, packaged/offline deployments, and users who don't want
// network update checks. Enabled defaults to true (set in the embedded default
// config) to preserve the historical opt-out behaviour; the remaining fields
// fall back to the version package defaults when empty.
type UpdatesConfig struct {
	// Enabled turns the update check on. Defaults to true via the embedded
	// default config; set false to disable all update-check network I/O.
	Enabled bool `toml:"enabled"`
	// Repository is the "owner/repo" whose latest release is queried. Empty uses
	// the canonical d0ugal/graith repository.
	Repository string `toml:"repository"`
	// Interval is how often the check refreshes (cached between checks). Empty
	// uses the 1h default; must parse as a duration.
	Interval string `toml:"interval"`
	// Timeout bounds the release HTTP request. Empty uses the 5s default; must
	// parse as a duration.
	Timeout string `toml:"timeout"`
}

// IntervalDuration returns the configured cache cadence, or 0 when unset/invalid
// so the version package applies its own default.
func (u UpdatesConfig) IntervalDuration() time.Duration {
	if u.Interval == "" {
		return 0
	}

	d, err := ParseDurationWithDays(u.Interval)
	if err != nil || d <= 0 {
		return 0
	}

	return d
}

// TimeoutDuration returns the configured HTTP timeout, or 0 when unset/invalid
// so the version package applies its own default.
func (u UpdatesConfig) TimeoutDuration() time.Duration {
	if u.Timeout == "" {
		return 0
	}

	d, err := ParseDurationWithDays(u.Timeout)
	if err != nil || d <= 0 {
		return 0
	}

	return d
}

// ToolsConfig is the [tools] block overriding the external executables graith
// shells out to (issue #1238). Each field may be a bare command name resolved
// on PATH ("git", "hub") or an absolute/relative path to a specific binary
// ("/run/current-system/sw/bin/git"). An empty field keeps graith's built-in
// default (see tools.Defaults). This unblocks Nix/custom-PATH installs, wrapper
// binaries, and alternate shells. Only explicit overrides are validated at
// startup; unset defaults retain plain PATH-lookup semantics.
type ToolsConfig struct {
	// Git is the git executable (default "git").
	Git string `toml:"git"`
	// GH is the GitHub CLI executable (default "gh").
	GH string `toml:"gh"`
	// GCX is the Grafana Cloud CLI executable used by gcx trigger sources
	// (default "gcx").
	GCX string `toml:"gcx"`
	// Shell runs notification and trigger commands as `<shell> -c <cmd>`
	// (default "sh").
	Shell string `toml:"shell"`
	// PS is the process-listing executable (default "/bin/ps").
	PS string `toml:"ps"`
	// Lsof is the open-files listing executable (default "/usr/sbin/lsof").
	Lsof string `toml:"lsof"`
}

// Resolved converts the config block into the tools package's Config,
// normalizing each path-valued override against baseDir (the directory holding
// config.toml). Empty fields are left empty here; tools.Configure fills them
// from tools.Defaults so there is a single source of default values. Because
// normalization produces a stable absolute path, the same value is used for
// validation and for execution regardless of the later exec.Cmd.Dir (#1293).
func (t ToolsConfig) Resolved(baseDir string) tools.Config {
	return tools.Config{
		Git:   resolveToolPath(baseDir, t.Git),
		GH:    resolveToolPath(baseDir, t.GH),
		GCX:   resolveToolPath(baseDir, t.GCX),
		Shell: resolveToolPath(baseDir, t.Shell),
		PS:    resolveToolPath(baseDir, t.PS),
		Lsof:  resolveToolPath(baseDir, t.Lsof),
	}
}

// Validate checks that every explicitly-set tool override resolves (a path
// exists and is executable; a bare name is found on PATH). Path-valued overrides
// are normalized against baseDir first, so a relative wrapper is validated at
// the exact location it will later be executed from. Unset fields are skipped so
// defaults keep PATH-lookup semantics.
func (t ToolsConfig) Validate(baseDir string) error {
	return tools.Validate(t.Resolved(baseDir))
}

// resolveToolPath normalizes a configured [tools] executable value to a stable,
// working-directory-independent form. A bare command name (no path separator) is
// returned unchanged for PATH lookup, and an absolute path is returned
// unchanged. A relative path (one containing a separator, e.g.
// "./bin/git-wrapper") is resolved against baseDir — the directory containing
// config.toml — so it names the same file whether validated from the daemon/CLI
// working directory or executed with exec.Cmd.Dir set to a session worktree
// (issue #1293). An empty baseDir (an in-memory config with no source file)
// leaves a relative path unchanged.
func resolveToolPath(baseDir, v string) string {
	if v == "" {
		return v
	}

	if !strings.ContainsRune(v, filepath.Separator) && !strings.ContainsRune(v, '/') {
		return v // bare command name: PATH lookup
	}

	if filepath.IsAbs(v) || baseDir == "" {
		return v
	}

	return filepath.Join(baseDir, v)
}

// GitConfig is the [git] block tuning the timeouts graith applies to the git
// operations it runs during session lifecycle (issue #1238). Slower
// repositories, large fetches, and high-latency remotes can legitimately exceed
// the built-in 2m fetch / 2m merge / 15s username bounds. An empty field keeps
// the built-in default. Note this is distinct from [git_pull], which configures
// the background maintenance-pull loop.
type GitConfig struct {
	// FetchTimeout bounds a single `git fetch` (default "2m").
	FetchTimeout string `toml:"fetch_timeout"`
	// MergeTimeout bounds a single fast-forward merge in the git-pull loop
	// (default "2m").
	MergeTimeout string `toml:"merge_timeout"`
	// UsernameTimeout bounds GitHub-username discovery, which may invoke `gh`
	// (default "15s").
	UsernameTimeout string `toml:"username_timeout"`
}

// FetchTimeoutDuration returns the configured git-fetch timeout, defaulting to
// 2m when unset or unparseable (a bad value is rejected at load by Validate).
func (g GitConfig) FetchTimeoutDuration() time.Duration {
	return parseDurationOr(g.FetchTimeout, 2*time.Minute)
}

// MergeTimeoutDuration returns the configured merge timeout, defaulting to 2m.
func (g GitConfig) MergeTimeoutDuration() time.Duration {
	return parseDurationOr(g.MergeTimeout, 2*time.Minute)
}

// UsernameTimeoutDuration returns the configured username-discovery timeout,
// defaulting to 15s.
func (g GitConfig) UsernameTimeoutDuration() time.Duration {
	return parseDurationOr(g.UsernameTimeout, 15*time.Second)
}

// ConnectionConfig is the [connection] block tuning the deadlines and retry
// cadence the stateless `gr` client applies when talking to a daemon (issue
// #1242). Previously these were hard-coded (local dial 500ms, handshake/start
// 5s, startup re-probe 50ms, attach reconnect 10s/250ms, remote dial/handshake
// 10s/15s, remote pairing wait 11m). Slow machines, high-latency links, and
// remote daemons on constrained networks can legitimately exceed the built-in
// bounds, so each is overridable. Every value is a duration; an empty,
// unparseable, or non-positive entry keeps the built-in default (a bad value is
// rejected at config load by Validate). These are read once at CLI startup and
// installed into the client, so a change takes effect on the next `gr`
// invocation.
type ConnectionConfig struct {
	// DialTimeout bounds a single Unix-socket dial to the local daemon
	// (default "500ms").
	DialTimeout string `toml:"dial_timeout"`
	// HandshakeTimeout bounds the local-daemon handshake exchange, so a stale
	// or wedged socket can't hang a command forever (default "5s").
	HandshakeTimeout string `toml:"handshake_timeout"`
	// StartTimeout is the aggregate bound while EnsureDaemon waits for a freshly
	// spawned daemon to begin answering handshakes (default "5s"). Individual
	// dial/handshake policies are capped at the time remaining.
	StartTimeout string `toml:"start_timeout"`
	// StartPollInterval is how often EnsureDaemon re-probes the socket while
	// waiting for a spawned daemon to come up (default "50ms").
	StartPollInterval string `toml:"start_poll_interval"`
	// ReconnectTimeout bounds the attach disconnect-recovery retry before the
	// client gives up reattaching (default "10s").
	ReconnectTimeout string `toml:"reconnect_timeout"`
	// ReconnectInterval is how often the attach recovery loop re-probes the
	// daemon while reconnecting (default "250ms").
	ReconnectInterval string `toml:"reconnect_interval"`
	// RemoteDialTimeout bounds the TCP dial to a paired remote daemon
	// (default "10s").
	RemoteDialTimeout string `toml:"remote_dial_timeout"`
	// RemoteHandshakeTimeout bounds the remote handshake plus
	// proof-of-possession exchange (default "15s").
	RemoteHandshakeTimeout string `toml:"remote_handshake_timeout"`
	// RemotePairingTimeout bounds how long the CLI waits for the remote user to
	// approve `gr remote pairings approve`, and should sit just past the daemon's
	// pending-pairing TTL (default "11m").
	RemotePairingTimeout string `toml:"remote_pairing_timeout"`
}

// DaemonServiceConfig controls the deliberately small environment projection
// used by the app-associated daemon on supported macOS packages. Direct-spawn
// platforms keep their existing full inherited environment.
type DaemonServiceConfig struct {
	// InheritEnv names additional caller variables to include in the one-shot
	// startup request. Values are never retained in the durable service receipt.
	InheritEnv []string `toml:"inherit_env"`
}

// Validate rejects names that could change service identity, profile routing,
// loader behavior, or launch-services behavior. The launcher validates values
// separately because it is the boundary that knows the calling environment.
func (d DaemonServiceConfig) Validate() error {
	seen := make(map[string]struct{}, len(d.InheritEnv))

	for _, name := range d.InheritEnv {
		if !validEnvironmentName(name) {
			return fmt.Errorf("daemon_service.inherit_env contains invalid environment name %q", name)
		}

		if DaemonServiceEnvironmentReserved(name) {
			return fmt.Errorf("daemon_service.inherit_env cannot include reserved variable %q", name)
		}

		if _, exists := seen[name]; exists {
			return fmt.Errorf("daemon_service.inherit_env contains duplicate variable %q", name)
		}

		seen[name] = struct{}{}
	}

	return nil
}

func validEnvironmentName(name string) bool {
	if name == "" || !validEnvironmentNameStart(name[0]) {
		return false
	}

	for i := 1; i < len(name); i++ {
		if !validEnvironmentNameContinue(name[i]) {
			return false
		}
	}

	return true
}

func validEnvironmentNameStart(ch byte) bool {
	return ch >= 'A' && ch <= 'Z' || ch >= 'a' && ch <= 'z' || ch == '_'
}

func validEnvironmentNameContinue(ch byte) bool {
	return validEnvironmentNameStart(ch) || ch >= '0' && ch <= '9'
}

// DaemonServiceEnvironmentReserved reports whether a variable can alter the
// managed daemon's identity, routing, loader, or launch-services boundary.
func DaemonServiceEnvironmentReserved(name string) bool {
	switch name {
	case "HOME", "USER", "LOGNAME", "GRAITH_PROFILE":
		return true
	}

	return strings.HasPrefix(name, "GRAITH_") ||
		strings.HasPrefix(name, "DYLD_") ||
		strings.HasPrefix(name, "LD_") ||
		strings.HasPrefix(name, "XPC_") ||
		strings.HasPrefix(name, "__CF")
}

// Connection timing defaults. Each mirrors the fixed value that governed the
// behaviour before issue #1242 made the policy configurable.
const (
	ConnectionDialTimeoutDefault            = 500 * time.Millisecond
	ConnectionHandshakeTimeoutDefault       = 5 * time.Second
	ConnectionStartTimeoutDefault           = 5 * time.Second
	ConnectionStartPollIntervalDefault      = 50 * time.Millisecond
	ConnectionReconnectTimeoutDefault       = 10 * time.Second
	ConnectionReconnectIntervalDefault      = 250 * time.Millisecond
	ConnectionRemoteDialTimeoutDefault      = 10 * time.Second
	ConnectionRemoteHandshakeTimeoutDefault = 15 * time.Second
	ConnectionRemotePairingTimeoutDefault   = 11 * time.Minute
)

// DialTimeoutDuration returns the local-daemon dial timeout, or the default when
// unset, unparseable, or non-positive (a zero/negative timeout would abort the
// dial immediately).
func (c ConnectionConfig) DialTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(c.DialTimeout, ConnectionDialTimeoutDefault)
}

// HandshakeTimeoutDuration returns the local-daemon handshake timeout, or the
// default when unset, unparseable, or non-positive.
func (c ConnectionConfig) HandshakeTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(c.HandshakeTimeout, ConnectionHandshakeTimeoutDefault)
}

// StartTimeoutDuration returns the daemon-startup wait, or the default when
// unset, unparseable, or non-positive.
func (c ConnectionConfig) StartTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(c.StartTimeout, ConnectionStartTimeoutDefault)
}

// StartPollIntervalDuration returns the daemon-startup re-probe interval, or the
// default when unset, unparseable, or non-positive (a zero interval would
// busy-loop).
func (c ConnectionConfig) StartPollIntervalDuration() time.Duration {
	return positiveDurationOrDefault(c.StartPollInterval, ConnectionStartPollIntervalDefault)
}

// ReconnectTimeoutDuration returns the attach reconnect deadline, or the default
// when unset, unparseable, or non-positive.
func (c ConnectionConfig) ReconnectTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(c.ReconnectTimeout, ConnectionReconnectTimeoutDefault)
}

// ReconnectIntervalDuration returns the attach reconnect re-probe interval, or
// the default when unset, unparseable, or non-positive (a zero interval would
// busy-loop).
func (c ConnectionConfig) ReconnectIntervalDuration() time.Duration {
	return positiveDurationOrDefault(c.ReconnectInterval, ConnectionReconnectIntervalDefault)
}

// RemoteDialTimeoutDuration returns the remote TCP dial timeout, or the default
// when unset, unparseable, or non-positive.
func (c ConnectionConfig) RemoteDialTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(c.RemoteDialTimeout, ConnectionRemoteDialTimeoutDefault)
}

// RemoteHandshakeTimeoutDuration returns the remote handshake/PoP timeout, or
// the default when unset, unparseable, or non-positive.
func (c ConnectionConfig) RemoteHandshakeTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(c.RemoteHandshakeTimeout, ConnectionRemoteHandshakeTimeoutDefault)
}

// RemotePairingTimeoutDuration returns the remote pairing-approval wait, or the
// default when unset, unparseable, or non-positive.
func (c ConnectionConfig) RemotePairingTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(c.RemotePairingTimeout, ConnectionRemotePairingTimeoutDefault)
}

// HeadlessConfig is the [headless] block gating headless stream-json sessions
// (issue #1075). Headless is inert unless Experimental is true — the control
// protocol it uses is an SDK-internal contract, so v1 is opt-in and
// experimental. Default, when Experimental is on, decides whether new sessions
// go headless without an explicit --headless.
//
// The remaining fields make the headless driver's processing limits tunable
// (issue #1250). Each is optional: an empty/zero/non-positive value falls back
// to the matching default constant, preserving historical behaviour.
type HeadlessConfig struct {
	Experimental bool `toml:"experimental"`
	Default      bool `toml:"default"`
	// MaxLineBytes bounds a single stream-json line read from the agent's stdout.
	// Large tool outputs or base64 images exceed the 64KiB default scanner token,
	// so the driver raises the cap. 0/negative uses HeadlessMaxLineBytesDefault.
	MaxLineBytes int `toml:"max_line_bytes"`
	// ControlTimeout bounds how long a synchronous control request waits for its
	// matching control_response before failing. Empty/unparseable/non-positive
	// uses HeadlessControlTimeoutDefault.
	ControlTimeout string `toml:"control_timeout"`
	// InterruptTimeout bounds the interrupt control round-trip; it is much shorter
	// than ControlTimeout because a caller interrupting an agent wants a prompt
	// fall-through to SIGINT. Empty/unparseable/non-positive uses
	// HeadlessInterruptTimeoutDefault.
	InterruptTimeout string `toml:"interrupt_timeout"`
	// PreviewBytes bounds how much scrollback tail the overlay preview and
	// screen_preview control message render. 0/negative uses
	// HeadlessPreviewBytesDefault.
	PreviewBytes int `toml:"preview_bytes"`
}

// Headless processing-limit defaults. Each mirrors the fixed constant that
// governed the behaviour before issue #1250 made the limits configurable.
const (
	HeadlessMaxLineBytesDefault     = 16 * 1024 * 1024
	HeadlessControlTimeoutDefault   = 30 * time.Second
	HeadlessInterruptTimeoutDefault = 5 * time.Second
	HeadlessPreviewBytesDefault     = 16 * 1024
)

// MaxLineBytesOrDefault returns the stream-json line cap, or the default when
// unset or non-positive.
func (h HeadlessConfig) MaxLineBytesOrDefault() int {
	return positiveIntOrDefault(h.MaxLineBytes, HeadlessMaxLineBytesDefault)
}

// ControlTimeoutDuration returns the control-request timeout, or the default
// when unset, unparseable, or non-positive.
func (h HeadlessConfig) ControlTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(h.ControlTimeout, HeadlessControlTimeoutDefault)
}

// InterruptTimeoutDuration returns the interrupt round-trip timeout, or the
// default when unset, unparseable, or non-positive.
func (h HeadlessConfig) InterruptTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(h.InterruptTimeout, HeadlessInterruptTimeoutDefault)
}

// PreviewBytesOrDefault returns the preview tail cap, or the default when unset
// or non-positive.
func (h HeadlessConfig) PreviewBytesOrDefault() int {
	return positiveIntOrDefault(h.PreviewBytes, HeadlessPreviewBytesDefault)
}

// MigrationHealthWindowDefault is how long Migrate waits to confirm the target
// agent survived startup before declaring the migration successful, used when
// [migration] health_window is unset (issue #1250).
const MigrationHealthWindowDefault = 1500 * time.Millisecond

// MigrationConfig is the [migration] block tuning the cross-agent conversation
// migration (issue #1250). HealthWindow is optional: empty, unparseable, or
// non-positive falls back to MigrationHealthWindowDefault.
type MigrationConfig struct {
	// HealthWindow is how long Migrate waits to confirm the target agent survived
	// startup before declaring the migration successful. Empty/unparseable/
	// non-positive uses MigrationHealthWindowDefault.
	HealthWindow string `toml:"health_window"`
}

// HealthWindowDuration returns the migration startup-health window, or the
// default when unset, unparseable, or non-positive.
func (m MigrationConfig) HealthWindowDuration() time.Duration {
	return positiveDurationOrDefault(m.HealthWindow, MigrationHealthWindowDefault)
}

// Transcript processing-limit defaults. Each mirrors the fixed constant that
// governed the transcript reader/renderer before issue #1250.
const (
	TranscriptMaxContextBytesDefault    = 256 * 1024
	TranscriptMaxToolOutputBytesDefault = 4 * 1024
	TranscriptMaxLineBytesDefault       = 16 * 1024 * 1024
	TranscriptMaxMetadataBytesDefault   = 4 * 1024 * 1024
)

// TranscriptConfig is the [transcript] block tuning the on-disk agent-transcript
// reader and renderer used by migration and fork (issue #1250). Every field is
// optional: a zero/non-positive value falls back to the matching default.
type TranscriptConfig struct {
	// MaxContextBytes is the approximate size budget for the rendered migration/
	// fork context document; older turns are elided to fit. 0/negative uses
	// TranscriptMaxContextBytesDefault.
	MaxContextBytes int `toml:"max_context_bytes"`
	// MaxToolOutputBytes caps each rendered tool-output block. 0/negative uses
	// TranscriptMaxToolOutputBytesDefault.
	MaxToolOutputBytes int `toml:"max_tool_output_bytes"`
	// MaxLineBytes is the scanner buffer cap for a single transcript line while
	// reading turns or summing usage (large tool outputs / base64 exceed the
	// 64KiB default). 0/negative uses TranscriptMaxLineBytesDefault.
	MaxLineBytes int `toml:"max_line_bytes"`
	// MaxMetadataLineBytes is the scanner buffer cap for the small metadata-only
	// scans (Codex rollout cwd / session-id lookup). 0/negative uses
	// TranscriptMaxMetadataBytesDefault.
	MaxMetadataLineBytes int `toml:"max_metadata_line_bytes"`
}

// MaxContextBytesOrDefault returns the rendered-context byte budget, or the
// default when unset or non-positive.
func (t TranscriptConfig) MaxContextBytesOrDefault() int {
	return positiveIntOrDefault(t.MaxContextBytes, TranscriptMaxContextBytesDefault)
}

// MaxToolOutputBytesOrDefault returns the per-tool-output cap, or the default
// when unset or non-positive.
func (t TranscriptConfig) MaxToolOutputBytesOrDefault() int {
	return positiveIntOrDefault(t.MaxToolOutputBytes, TranscriptMaxToolOutputBytesDefault)
}

// MaxLineBytesOrDefault returns the transcript-line scanner cap, or the default
// when unset or non-positive.
func (t TranscriptConfig) MaxLineBytesOrDefault() int {
	return positiveIntOrDefault(t.MaxLineBytes, TranscriptMaxLineBytesDefault)
}

// MaxMetadataLineBytesOrDefault returns the metadata-scan scanner cap, or the
// default when unset or non-positive.
func (t TranscriptConfig) MaxMetadataLineBytesOrDefault() int {
	return positiveIntOrDefault(t.MaxMetadataLineBytes, TranscriptMaxMetadataBytesDefault)
}

// SearchConfig is the [search] block tuning local conversation search. These
// values bound request sizes, cold transcript parsing, snippets, and the
// process-local parsed-text cache used by `gr search`. Every field is optional:
// a zero/non-positive value falls back to the matching default.
type SearchConfig struct {
	// DefaultLimit is used when a search request does not provide --limit.
	DefaultLimit int `toml:"default_limit"`
	// MaxLimit caps a single page of search results.
	MaxLimit int `toml:"max_limit"`
	// MaxWindow caps the ordered result window behind pagination.
	MaxWindow int `toml:"max_window"`
	// SnippetRunes caps each returned snippet, counted in runes.
	SnippetRunes int `toml:"snippet_runes"`
	// SnippetContext is the preferred runes of context before the first match.
	SnippetContext int `toml:"snippet_context"`
	// MaxTurnRunes caps the sanitized text retained per transcript turn.
	MaxTurnRunes int `toml:"max_turn_runes"`
	// MaxSourceBytes caps cold reads from one transcript source.
	MaxSourceBytes int `toml:"max_source_bytes"`
	// MaxSourceTurns caps cold parsed turns retained from one transcript source.
	MaxSourceTurns int `toml:"max_source_turns"`
	// MaxCacheBytes caps the in-memory parsed-text cache.
	MaxCacheBytes int `toml:"max_cache_bytes"`
	// MaxCacheEntryBytes caps one cached session/generation entry.
	MaxCacheEntryBytes int `toml:"max_cache_entry_bytes"`
}

// SearchLimits is the runtime-resolved [search] configuration. Relationship
// clamps make partial configs useful: lowering max_window also lowers the
// effective max/default page size, snippet context cannot exceed snippet length,
// and one cache entry cannot exceed the whole cache.
type SearchLimits struct {
	DefaultLimit       int
	MaxLimit           int
	MaxWindow          int
	SnippetRunes       int
	SnippetContext     int
	MaxTurnRunes       int
	MaxSourceBytes     int
	MaxSourceTurns     int
	MaxCacheBytes      int
	MaxCacheEntryBytes int
}

// Search defaults mirror the fixed literals used by the first conversation
// search implementation before issue #1455 follow-up made them configurable.
const (
	SearchDefaultLimitDefault       = 20
	SearchMaxLimitDefault           = 200
	SearchMaxWindowDefault          = 1000
	SearchSnippetRunesDefault       = 240
	SearchSnippetContextDefault     = 80
	SearchMaxTurnRunesDefault       = 128 * 1024
	SearchMaxSourceBytesDefault     = 16 * 1024 * 1024
	SearchMaxSourceTurnsDefault     = 10000
	SearchMaxCacheBytesDefault      = 32 * 1024 * 1024
	SearchMaxCacheEntryBytesDefault = SearchMaxSourceBytesDefault
)

// Search safety ceilings keep a config typo from requesting an absurd result
// window or cache. They are deliberately above the defaults while preserving a
// finite daemon-side resource boundary.
const (
	SearchMaxLimitCeiling           = 100_000
	SearchMaxWindowCeiling          = 1_000_000
	SearchSnippetRunesCeiling       = 100_000
	SearchSnippetContextCeiling     = 100_000
	SearchMaxTurnRunesCeiling       = 4 * 1024 * 1024
	SearchMaxSourceBytesCeiling     = 1024 * 1024 * 1024
	SearchMaxSourceTurnsCeiling     = 1_000_000
	SearchMaxCacheBytesCeiling      = 1024 * 1024 * 1024
	SearchMaxCacheEntryBytesCeiling = 1024 * 1024 * 1024
)

// Limits resolves [search] with defaults and relationship clamps.
func (s SearchConfig) Limits() SearchLimits {
	maxWindow := positiveIntOrDefault(s.MaxWindow, SearchMaxWindowDefault)

	maxLimit := positiveIntOrDefault(s.MaxLimit, SearchMaxLimitDefault)
	if maxLimit > maxWindow {
		maxLimit = maxWindow
	}

	defaultLimit := positiveIntOrDefault(s.DefaultLimit, SearchDefaultLimitDefault)
	if defaultLimit > maxLimit {
		defaultLimit = maxLimit
	}

	snippetRunes := positiveIntOrDefault(s.SnippetRunes, SearchSnippetRunesDefault)

	snippetContext := positiveIntOrDefault(s.SnippetContext, SearchSnippetContextDefault)
	if snippetContext > snippetRunes {
		snippetContext = snippetRunes
	}

	maxCacheBytes := positiveIntOrDefault(s.MaxCacheBytes, SearchMaxCacheBytesDefault)

	maxCacheEntryBytes := positiveIntOrDefault(s.MaxCacheEntryBytes, SearchMaxCacheEntryBytesDefault)
	if maxCacheEntryBytes > maxCacheBytes {
		maxCacheEntryBytes = maxCacheBytes
	}

	return SearchLimits{
		DefaultLimit:       defaultLimit,
		MaxLimit:           maxLimit,
		MaxWindow:          maxWindow,
		SnippetRunes:       snippetRunes,
		SnippetContext:     snippetContext,
		MaxTurnRunes:       positiveIntOrDefault(s.MaxTurnRunes, SearchMaxTurnRunesDefault),
		MaxSourceBytes:     positiveIntOrDefault(s.MaxSourceBytes, SearchMaxSourceBytesDefault),
		MaxSourceTurns:     positiveIntOrDefault(s.MaxSourceTurns, SearchMaxSourceTurnsDefault),
		MaxCacheBytes:      maxCacheBytes,
		MaxCacheEntryBytes: maxCacheEntryBytes,
	}
}

// positiveIntOrDefault returns def when n is zero or negative; otherwise n. Used
// for byte-size limits where a zero/negative value has no sensible meaning.
func positiveIntOrDefault(n, def int) int {
	if n <= 0 {
		return def
	}

	return n
}

type SessionNavigatorConfig struct {
	ShortcutKeys   string                         `toml:"shortcut_keys"`
	Help           SessionNavigatorHelp           `toml:"help"`
	SelectedDetail SessionNavigatorSelectedDetail `toml:"selected_detail"`
}

func (s SessionNavigatorConfig) Validate() error {
	return errors.Join(s.Help.Validate(), s.SelectedDetail.Validate())
}

// SessionNavigatorSelectedDetail configures the optional wide-terminal
// selected-session metadata panel in the Session Navigator. The regular tree,
// columns, and live terminal preview remain the primary surface; these values
// only decide whether and how the extra detail panel appears when there is
// enough room.
type SessionNavigatorSelectedDetail struct {
	Enabled           bool     `toml:"enabled"`
	Layout            string   `toml:"layout"`
	MinTerminalWidth  int      `toml:"min_terminal_width"`
	MinTerminalHeight int      `toml:"min_terminal_height"`
	MaxWidth          int      `toml:"max_width"`
	Fields            []string `toml:"fields"`
}

const (
	SessionNavigatorSelectedDetailLayoutSidePanel = "side_panel"

	SessionNavigatorSelectedDetailMinTerminalWidthDefault  = 150
	SessionNavigatorSelectedDetailMinTerminalHeightDefault = 24
	SessionNavigatorSelectedDetailMaxWidthMin              = 38
	SessionNavigatorSelectedDetailMaxWidthDefault          = 54
)

var sessionNavigatorSelectedDetailDefaultFields = []string{
	"summary",
	"agent",
	"model",
	"branch",
	"mode",
	"base",
	"git",
	"worktree",
	"pr",
	"review",
	"labels",
	"created",
	"attached",
	"changed",
	"deleted",
	"purges",
	"config",
	"id",
}

var sessionNavigatorSelectedDetailFieldSet = map[string]bool{
	"summary":  true,
	"agent":    true,
	"model":    true,
	"branch":   true,
	"base":     true,
	"git":      true,
	"mode":     true,
	"worktree": true,
	"cwd":      true,
	"pr":       true,
	"review":   true,
	"labels":   true,
	"created":  true,
	"attached": true,
	"changed":  true,
	"deleted":  true,
	"purges":   true,
	"config":   true,
	"id":       true,
}

func DefaultSessionNavigatorSelectedDetailFields() []string {
	out := make([]string, len(sessionNavigatorSelectedDetailDefaultFields))
	copy(out, sessionNavigatorSelectedDetailDefaultFields)

	return out
}

func (d SessionNavigatorSelectedDetail) LayoutOrDefault() string {
	if strings.TrimSpace(d.Layout) == "" {
		return SessionNavigatorSelectedDetailLayoutSidePanel
	}

	return strings.TrimSpace(d.Layout)
}

func (d SessionNavigatorSelectedDetail) MinTerminalWidthOrDefault() int {
	return positiveIntOrDefault(d.MinTerminalWidth, SessionNavigatorSelectedDetailMinTerminalWidthDefault)
}

func (d SessionNavigatorSelectedDetail) MinTerminalHeightOrDefault() int {
	return positiveIntOrDefault(d.MinTerminalHeight, SessionNavigatorSelectedDetailMinTerminalHeightDefault)
}

func (d SessionNavigatorSelectedDetail) MaxWidthOrDefault() int {
	return positiveIntOrDefault(d.MaxWidth, SessionNavigatorSelectedDetailMaxWidthDefault)
}

func (d SessionNavigatorSelectedDetail) FieldsOrDefault() []string {
	if d.Fields == nil {
		return DefaultSessionNavigatorSelectedDetailFields()
	}

	out := make([]string, len(d.Fields))
	for i, field := range d.Fields {
		out[i] = strings.TrimSpace(field)
	}

	return out
}

func (d SessionNavigatorSelectedDetail) Validate() error {
	var errs []error

	if layout := d.LayoutOrDefault(); layout != SessionNavigatorSelectedDetailLayoutSidePanel {
		errs = append(errs, fmt.Errorf("session_navigator.selected_detail.layout %q: must be %q", layout, SessionNavigatorSelectedDetailLayoutSidePanel))
	}

	if width := d.MaxWidth; width > 0 && width < SessionNavigatorSelectedDetailMaxWidthMin {
		errs = append(errs, fmt.Errorf("session_navigator.selected_detail.max_width %d: must be at least %d", width, SessionNavigatorSelectedDetailMaxWidthMin))
	}

	for _, field := range d.Fields {
		name := strings.TrimSpace(field)
		if name == "" {
			errs = append(errs, errors.New("session_navigator.selected_detail.fields: field names must be non-empty"))
			continue
		}

		if !sessionNavigatorSelectedDetailFieldSet[name] {
			errs = append(errs, fmt.Errorf("session_navigator.selected_detail.fields: unknown field %q", name))
		}
	}

	return errors.Join(errs...)
}

// SessionNavigatorHelp configures the Session Navigator help/action footer. The
// action lists are ordered semantic IDs rather than rendered labels so existing
// keybindings can keep driving the labels.
type SessionNavigatorHelp struct {
	CompactActions    []string `toml:"compact_actions"`
	ExpandedActions   []string `toml:"expanded_actions"`
	ToggleKeys        string   `toml:"toggle_keys"`
	ExpandedByDefault bool     `toml:"expanded_by_default"`
}

var supportedSessionNavigatorHelpActions = map[string]struct{}{
	"attach":       {},
	"delete":       {},
	"filter":       {},
	"fold":         {},
	"fold_all":     {},
	"group":        {},
	"help":         {},
	"jump":         {},
	"move":         {},
	"new":          {},
	"quit":         {},
	"restart":      {},
	"restart_menu": {},
	"star":         {},
	"stop":         {},
	"top_bottom":   {},
	"view":         {},
}

func (h SessionNavigatorHelp) Validate() error {
	var errs []error

	errs = append(errs, validateSessionNavigatorHelpActions("session_navigator.help.compact_actions", h.CompactActions)...)
	errs = append(errs, validateSessionNavigatorHelpActions("session_navigator.help.expanded_actions", h.ExpandedActions)...)

	for _, key := range strings.Fields(h.ToggleKeys) {
		if err := ValidateTUIKeyName(key); err != nil {
			errs = append(errs, fmt.Errorf("session_navigator.help.toggle_keys %q: %w", key, err))
		}
	}

	return errors.Join(errs...)
}

func validateSessionNavigatorHelpActions(field string, actions []string) []error {
	var errs []error

	seen := make(map[string]struct{}, len(actions))

	for i, action := range actions {
		if action == "" || strings.TrimSpace(action) != action {
			errs = append(errs, fmt.Errorf("%s[%d] %q: must be one of %s", field, i, action, sessionNavigatorHelpActionList()))

			continue
		}

		if _, ok := supportedSessionNavigatorHelpActions[action]; !ok {
			errs = append(errs, fmt.Errorf("%s[%d] %q: must be one of %s", field, i, action, sessionNavigatorHelpActionList()))

			continue
		}

		if _, ok := seen[action]; ok {
			errs = append(errs, fmt.Errorf("%s[%d] %q: duplicate action", field, i, action))

			continue
		}

		seen[action] = struct{}{}
	}

	return errs
}

func sessionNavigatorHelpActionList() string {
	names := make([]string, 0, len(supportedSessionNavigatorHelpActions))

	for name := range supportedSessionNavigatorHelpActions {
		names = append(names, name)
	}

	sort.Strings(names)

	return strings.Join(names, ", ")
}

// InputConfig is the optional [input] block controlling terminal input
// gestures in the attach passthrough loop.
type InputConfig struct {
	// DragArrowKeys enables touch/hold-and-drag arrow keys:
	// press-and-hold the left mouse button then drag to emit discrete arrow-key
	// presses to the focused pane. Off by default because it repurposes
	// left-drag (which terminals otherwise use for text selection).
	DragArrowKeys bool `toml:"drag_arrow_keys"`
	// DragArrowThreshold is the number of cells of drag movement that produces
	// one arrow-key press. Values below 1 fall back to the default.
	DragArrowThreshold int `toml:"drag_arrow_threshold"`
	// MouseWheelPolicy selects when configured mouse-wheel gestures trigger Graith
	// actions: off, respect_terminal_modes, or always. Empty falls back to off.
	MouseWheelPolicy string `toml:"mouse_wheel_policy"`
	// Bindings maps semantic terminal input gestures to Graith actions. Supported
	// v1 gestures are mouse wheel up/down, with optional Shift variants.
	Bindings map[string]string `toml:"bindings"`
}

// AgentInputConfig is the optional [agents.<name>.input] block. It intentionally
// contains only fields that can be overridden per agent without ambiguity; global
// [input] fields such as drag_arrow_keys remain global for now.
type AgentInputConfig struct {
	MouseWheelPolicy string            `json:"mouse_wheel_policy,omitempty" toml:"mouse_wheel_policy"`
	Bindings         map[string]string `json:"bindings,omitempty"           toml:"bindings"`
}

// EffectiveInputConfig is the resolved attach-time input policy after applying
// global defaults and the current session's agent-specific overrides.
type EffectiveInputConfig struct {
	MouseWheelPolicy string
	Bindings         map[string]string
}

const (
	InputMouseWheelPolicyOff                  = "off"
	InputMouseWheelPolicyRespectTerminalModes = "respect_terminal_modes"
	InputMouseWheelPolicyAlways               = "always"

	InputGestureMouseWheelUp        = "mouse_wheel_up"
	InputGestureMouseWheelDown      = "mouse_wheel_down"
	InputGestureShiftMouseWheelUp   = "shift_mouse_wheel_up"
	InputGestureShiftMouseWheelDown = "shift_mouse_wheel_down"

	InputActionNone       = "none"
	InputActionScrollMode = "scroll_mode"
)

func (i InputConfig) Validate() error {
	var errs []error

	if err := validateMouseWheelPolicy("input.mouse_wheel_policy", i.MouseWheelPolicy); err != nil {
		errs = append(errs, err)
	}

	errs = append(errs, validateInputBindings("input.bindings", i.Bindings)...)

	return errors.Join(errs...)
}

func (i AgentInputConfig) Validate(path string) error {
	var errs []error

	if err := validateMouseWheelPolicy(path+".mouse_wheel_policy", i.MouseWheelPolicy); err != nil {
		errs = append(errs, err)
	}

	errs = append(errs, validateInputBindings(path+".bindings", i.Bindings)...)

	return errors.Join(errs...)
}

func validateMouseWheelPolicy(path, policy string) error {
	if policy == "" {
		return nil
	}

	switch policy {
	case InputMouseWheelPolicyOff, InputMouseWheelPolicyRespectTerminalModes, InputMouseWheelPolicyAlways:
		return nil
	default:
		return fmt.Errorf("%s %q: must be one of %q, %q, %q", path, policy,
			InputMouseWheelPolicyOff, InputMouseWheelPolicyRespectTerminalModes, InputMouseWheelPolicyAlways)
	}
}

func validateInputBindings(path string, bindings map[string]string) []error {
	var errs []error

	for _, gesture := range sortedStringMapKeys(bindings) {
		action := bindings[gesture]
		if !ValidInputGesture(gesture) {
			errs = append(errs, fmt.Errorf("%s.%s: unsupported gesture (must be one of %s)", path, gesture, strings.Join(InputGestureNames(), ", ")))
			continue
		}

		if !ValidInputAction(action) {
			errs = append(errs, fmt.Errorf("%s.%s %q: unsupported action (must be one of %s)", path, gesture, action, strings.Join(InputActionNames(), ", ")))
		}
	}

	return errs
}

func InputGestureNames() []string {
	return []string{
		InputGestureMouseWheelUp,
		InputGestureMouseWheelDown,
		InputGestureShiftMouseWheelUp,
		InputGestureShiftMouseWheelDown,
	}
}

func ValidInputGesture(gesture string) bool {
	switch gesture {
	case InputGestureMouseWheelUp,
		InputGestureMouseWheelDown,
		InputGestureShiftMouseWheelUp,
		InputGestureShiftMouseWheelDown:
		return true
	default:
		return false
	}
}

func InputActionNames() []string {
	return []string{
		InputActionNone,
		InputActionScrollMode,
	}
}

func ValidInputAction(action string) bool {
	switch action {
	case InputActionNone, InputActionScrollMode:
		return true
	default:
		return false
	}
}

func (c *Config) EffectiveInput(agentName string) EffectiveInputConfig {
	if c == nil {
		return EffectiveInputConfig{MouseWheelPolicy: InputMouseWheelPolicyOff}
	}

	effective := EffectiveInputConfig{
		MouseWheelPolicy: c.Input.MouseWheelPolicy,
		Bindings:         cloneStringMap(c.Input.Bindings),
	}
	if effective.MouseWheelPolicy == "" {
		effective.MouseWheelPolicy = InputMouseWheelPolicyOff
	}

	if agent, ok := c.Agents[agentName]; ok {
		if agent.Input.MouseWheelPolicy != "" {
			effective.MouseWheelPolicy = agent.Input.MouseWheelPolicy
		}

		for gesture, action := range agent.Input.Bindings {
			if effective.Bindings == nil {
				effective.Bindings = make(map[string]string)
			}

			effective.Bindings[gesture] = action
		}
	}

	return effective
}

func (e EffectiveInputConfig) ActionForGesture(gesture string) string {
	if action, ok := e.Bindings[gesture]; ok && action != "" {
		return action
	}

	return InputActionNone
}

func (e EffectiveInputConfig) CapturesWheelGesture() bool {
	if e.MouseWheelPolicy == "" || e.MouseWheelPolicy == InputMouseWheelPolicyOff {
		return false
	}

	for _, gesture := range InputGestureNames() {
		if e.ActionForGesture(gesture) != InputActionNone {
			return true
		}
	}

	return false
}

// DefaultRemotePort is the TCP port the tailnet control listener binds when
// [remote] port is unset, and the default the `gr remote pair` client dials.
// It is the single source of truth for the port on the Go side; the embedded
// default_config.toml carries the same value (kept in lockstep by a test) and
// the Swift clients mirror it via GraithTransport.defaultRemotePort.
const DefaultRemotePort = 4823

// RemoteConfig is the optional, off-by-default [remote] block that exposes a
// tailnet-facing control listener (see the native-app design doc §A.4/§B). It
// is fail-closed: when Enabled, an invalid block is a hard config-load error
// (static validation only — runtime listener provisioning failures, e.g. a
// missing tailnet IP or cert, are handled by the remote listener, not here).
type RemoteConfig struct {
	// Enabled turns the remote listener on. Off by default; when false the rest
	// of the block is not validated so a disabled block never blocks startup.
	Enabled bool `toml:"enabled"`
	// Mode selects the transport: "tsnet" (embedded Tailscale via tsnet) or
	// "interface" (bind the host's existing tailnet interface IP).
	Mode string `toml:"mode"`
	// Hostname is the tsnet node name / MagicDNS label and the remote TLS
	// certificate name.
	Hostname string `toml:"hostname"`
	// Port is the TCP port the listener binds.
	Port int `toml:"port"`
	// AuthKeyFile is the path to a tsnet auth key (tsnet mode only).
	AuthKeyFile string `toml:"auth_key_file"`
	// Tags are the tsnet ACL tags applied to the node (tsnet mode only).
	Tags []string `toml:"tags"`
	// AllowTailnetUsers is the WhoIs allowlist (Gate 1). Entries are either a
	// tailnet user email or a "tag:"-prefixed tag. A bare "tag:" entry opts
	// tagged nodes in; with no tag entry, tagged nodes are disallowed.
	AllowTailnetUsers []string `toml:"allow_tailnet_users"`
	// RequirePairing requires per-device pairing (Gate 2) for user-level
	// rights. Defaults to true; false is UNSAFE (trusts the tailnet identity
	// alone) and is restricted to read-only access — see the design doc §B.2.
	RequirePairing bool `toml:"require_pairing"`
	// PairRequestRate is the anti-flood limit on pending pair requests, written
	// "<n>/<unit>" (e.g. "5/min"); units are sec, min, or hour. Empty falls back
	// to the pair_fallback_count/pair_fallback_window rate below.
	PairRequestRate string `toml:"pair_request_rate"`
	// MaxPendingPairings caps how many unapproved pair requests may be
	// outstanding at once (anti-flood). 0 uses the default
	// (RemoteMaxPendingPairingsDefault); values outside [1,
	// RemoteMaxPendingPairingsMax] are a hard config error.
	MaxPendingPairings int `toml:"max_pending_pairings"`
	// PendingPairingTTL is how long an unapproved pair request lives before it
	// expires and can no longer be approved. Empty uses the default
	// (RemotePendingPairingTTLDefault); a parsed value outside
	// [RemotePendingPairingTTLMin, RemotePendingPairingTTLMax] is a hard error.
	PendingPairingTTL string `toml:"pending_pairing_ttl"`
	// PairFallbackCount is the request count of the rate limit applied when
	// pair_request_rate is unset. 0 uses the default
	// (RemotePairFallbackCountDefault); values outside [1,
	// RemotePairFallbackCountMax] are a hard config error.
	PairFallbackCount int `toml:"pair_fallback_count"`
	// PairFallbackWindow is the window of the rate limit applied when
	// pair_request_rate is unset. Empty uses the default
	// (RemotePairFallbackWindowDefault); a parsed value outside
	// [RemotePairFallbackWindowMin, RemotePairFallbackWindowMax] is a hard error.
	PairFallbackWindow string `toml:"pair_fallback_window"`
}

// Pairing policy bounds. Defaults preserve the historically-fixed values (16
// pending, 10m TTL, 5/min fallback rate); the ceilings/floors keep an operator
// override from disabling anti-flood protection or pinning requests forever.
const (
	RemoteMaxPendingPairingsDefault = 16
	RemoteMaxPendingPairingsMax     = 1024
	RemotePendingPairingTTLDefault  = 10 * time.Minute
	RemotePendingPairingTTLMin      = time.Minute
	RemotePendingPairingTTLMax      = 24 * time.Hour
	RemotePairFallbackCountDefault  = 5
	RemotePairFallbackCountMax      = 1000
	RemotePairFallbackWindowDefault = time.Minute
	RemotePairFallbackWindowMin     = time.Second
	RemotePairFallbackWindowMax     = 24 * time.Hour
)

// MaxPendingPairingsOrDefault returns the configured pending-pairing cap,
// applying the default when unset and clamping to the safe bounds so a caller
// that skipped Validate can never act on an unsafe value.
func (r RemoteConfig) MaxPendingPairingsOrDefault() int {
	n := r.MaxPendingPairings
	if n < 1 {
		return RemoteMaxPendingPairingsDefault
	}

	if n > RemoteMaxPendingPairingsMax {
		return RemoteMaxPendingPairingsMax
	}

	return n
}

// PendingPairingTTLDuration returns the configured pending-pairing TTL, applying
// the default when unset/unparseable and clamping to the safe bounds.
func (r RemoteConfig) PendingPairingTTLDuration() time.Duration {
	if strings.TrimSpace(r.PendingPairingTTL) == "" {
		return RemotePendingPairingTTLDefault
	}

	d, err := ParseDurationWithDays(r.PendingPairingTTL)
	if err != nil {
		return RemotePendingPairingTTLDefault
	}

	switch {
	case d < RemotePendingPairingTTLMin:
		return RemotePendingPairingTTLMin
	case d > RemotePendingPairingTTLMax:
		return RemotePendingPairingTTLMax
	default:
		return d
	}
}

// PairFallbackRate returns the rate limit applied when pair_request_rate is
// unset, applying defaults and clamping each component to its safe bounds.
func (r RemoteConfig) PairFallbackRate() PairRate {
	count := r.PairFallbackCount

	switch {
	case count < 1:
		count = RemotePairFallbackCountDefault
	case count > RemotePairFallbackCountMax:
		count = RemotePairFallbackCountMax
	}

	per := RemotePairFallbackWindowDefault

	if strings.TrimSpace(r.PairFallbackWindow) != "" {
		if d, err := ParseDurationWithDays(r.PairFallbackWindow); err == nil {
			switch {
			case d < RemotePairFallbackWindowMin:
				per = RemotePairFallbackWindowMin
			case d > RemotePairFallbackWindowMax:
				per = RemotePairFallbackWindowMax
			default:
				per = d
			}
		}
	}

	return PairRate{Count: count, Per: per}
}

// PairRate is a parsed pair_request_rate: Count events per Per duration.
type PairRate struct {
	Count int
	Per   time.Duration
}

// ParsePairRequestRate parses a "<n>/<unit>" rate such as "5/min". The unit is
// one of sec/min/hour (with the aliases second/minute/hour). The count must be
// a positive integer. Any other shape is a hard error (fail-closed).
func ParsePairRequestRate(s string) (PairRate, error) {
	parts := strings.SplitN(s, "/", 2)
	if len(parts) != 2 {
		return PairRate{}, fmt.Errorf("[remote] pair_request_rate %q is invalid (want \"<n>/<unit>\" like \"5/min\")", s)
	}

	n, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil || n <= 0 {
		return PairRate{}, fmt.Errorf("[remote] pair_request_rate %q: count must be a positive integer", s)
	}

	var per time.Duration

	switch strings.ToLower(strings.TrimSpace(parts[1])) {
	case "sec", "second", "seconds", "s":
		per = time.Second
	case "min", "minute", "minutes", "m":
		per = time.Minute
	case "hour", "hours", "hr", "h":
		per = time.Hour
	default:
		return PairRate{}, fmt.Errorf("[remote] pair_request_rate %q: unit must be sec, min, or hour", s)
	}

	return PairRate{Count: n, Per: per}, nil
}

// AllowsTaggedNodes reports whether any allow_tailnet_users entry opts tagged
// nodes in (a "tag:"-prefixed entry). With no such entry, tagged nodes — which
// WhoIs resolves with no user — are disallowed by default.
func (r RemoteConfig) AllowsTaggedNodes() bool {
	for _, u := range r.AllowTailnetUsers {
		if strings.HasPrefix(strings.TrimSpace(u), "tag:") {
			return true
		}
	}

	return false
}

// Validate checks the [remote] block for static contradictions. Rules are only
// enforced when Enabled — a disabled block (even with otherwise-invalid values)
// always loads. It is fail-closed: an invalid enabled block is a hard error.
func (r RemoteConfig) Validate() error {
	if !r.Enabled {
		return nil
	}

	switch r.Mode {
	case "tsnet", "interface":
	default:
		return fmt.Errorf("[remote] mode %q is invalid (want \"tsnet\" or \"interface\")", r.Mode)
	}

	if r.Port <= 0 || r.Port > 65535 {
		return fmt.Errorf("[remote] port %d is invalid (want 1-65535)", r.Port)
	}

	if r.Mode == "interface" {
		if strings.TrimSpace(r.AuthKeyFile) != "" {
			return errors.New("[remote] auth_key_file is a tsnet-only field and cannot be set in interface mode")
		}

		if len(r.Tags) > 0 {
			return errors.New("[remote] tags is a tsnet-only field and cannot be set in interface mode")
		}
	}

	if strings.TrimSpace(r.PairRequestRate) != "" {
		if _, err := ParsePairRequestRate(r.PairRequestRate); err != nil {
			return err
		}
	}

	if r.MaxPendingPairings != 0 && (r.MaxPendingPairings < 1 || r.MaxPendingPairings > RemoteMaxPendingPairingsMax) {
		return fmt.Errorf("[remote] max_pending_pairings %d is invalid (want 1-%d, or 0 for the default)", r.MaxPendingPairings, RemoteMaxPendingPairingsMax)
	}

	if err := validateBoundedDuration("[remote] pending_pairing_ttl", r.PendingPairingTTL, RemotePendingPairingTTLMin, RemotePendingPairingTTLMax); err != nil {
		return err
	}

	if r.PairFallbackCount != 0 && (r.PairFallbackCount < 1 || r.PairFallbackCount > RemotePairFallbackCountMax) {
		return fmt.Errorf("[remote] pair_fallback_count %d is invalid (want 1-%d, or 0 for the default)", r.PairFallbackCount, RemotePairFallbackCountMax)
	}

	if err := validateBoundedDuration("[remote] pair_fallback_window", r.PairFallbackWindow, RemotePairFallbackWindowMin, RemotePairFallbackWindowMax); err != nil {
		return err
	}

	return nil
}

// validatePositiveDurationField appends an error when val is set but does not
// parse or is non-positive. An empty val is accepted (means "use the default").
// Shared by the lifecycle/launch validation so a set-but-invalid cadence or wait
// fails at load rather than silently falling back to the accessor default.
func validatePositiveDurationField(errs *[]error, name, val string) {
	if strings.TrimSpace(val) == "" {
		return
	}

	if d, err := ParseDurationWithDays(val); err != nil {
		*errs = append(*errs, fmt.Errorf("%s %q: %w", name, val, err))
	} else if d <= 0 {
		*errs = append(*errs, fmt.Errorf("%s %q: must be greater than zero", name, val))
	}
}

// validateBoundedDuration reports a hard error if s is set but does not parse or
// falls outside [min, max]. An empty s is accepted (means "use the default").
func validateBoundedDuration(field, s string, minDur, maxDur time.Duration) error {
	if strings.TrimSpace(s) == "" {
		return nil
	}

	d, err := ParseDurationWithDays(s)
	if err != nil {
		return fmt.Errorf("%s %q is invalid (want a duration like \"10m\")", field, s)
	}

	if d < minDur || d > maxDur {
		return fmt.Errorf("%s %q is out of bounds (want %s-%s)", field, s, minDur, maxDur)
	}

	return nil
}

type OrchestratorConfig struct {
	Enabled     bool                      `toml:"enabled"`
	Agent       string                    `toml:"agent"`
	Model       string                    `toml:"model"`
	IdleTimeout string                    `toml:"idle_timeout"`
	Prompt      string                    `toml:"prompt"`
	PromptFile  string                    `toml:"prompt_file"`
	Sandbox     OrchestratorSandboxConfig `toml:"sandbox"`
	Restart     OrchestratorRestartConfig `toml:"restart"`
}

// OrchestratorRestartConfig tunes how the daemon auto-restarts the orchestrator
// after it exits unexpectedly (crash/watchdog, not a user/idle/shutdown stop).
//
// Two backoff modes are supported. When Schedule is non-empty it wins: it is the
// explicit list of per-attempt delays, and the final entry repeats for every
// attempt beyond its length. When Schedule is empty a geometric backoff is
// computed as InitialBackoff × Multiplier^level, capped at MaxBackoff.
type OrchestratorRestartConfig struct {
	// InitialBackoff is the first restart delay in geometric mode (Schedule empty).
	// Empty uses OrchestratorInitialBackoffDefault.
	InitialBackoff string `toml:"initial_backoff"`
	// MaxBackoff caps the restart delay in geometric mode. Empty uses
	// OrchestratorMaxBackoffDefault.
	MaxBackoff string `toml:"max_backoff"`
	// Multiplier grows the delay each attempt in geometric mode. Values <= 1 fall
	// back to OrchestratorMultiplierDefault.
	Multiplier float64 `toml:"multiplier"`
	// Schedule is an explicit list of per-attempt delays. When set it overrides
	// the geometric knobs; the last entry repeats for attempts beyond its length.
	Schedule []string `toml:"schedule"`
	// StableReset is how long a run must last before its exit resets the backoff
	// level to 0. Empty uses OrchestratorStableResetDefault.
	StableReset string `toml:"stable_reset"`
	// FreshStartThreshold is the number of consecutive restarts after which the
	// orchestrator is relaunched fresh (new agent session id). Values < 1 fall
	// back to OrchestratorFreshStartThresholdDefault.
	FreshStartThreshold int `toml:"fresh_start_threshold"`
}

// Orchestrator restart defaults. The default schedule preserves graith's
// historical backoff curve exactly; the geometric defaults apply only when a
// user clears Schedule to opt into computed backoff.
const (
	OrchestratorInitialBackoffDefault      = 2 * time.Second
	OrchestratorMaxBackoffDefault          = 300 * time.Second
	OrchestratorMultiplierDefault          = 2.0
	OrchestratorStableResetDefault         = 60 * time.Second
	OrchestratorFreshStartThresholdDefault = 3
)

var orchestratorDefaultSchedule = []time.Duration{
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	16 * time.Second,
	32 * time.Second,
	60 * time.Second,
	300 * time.Second,
}

// parsedSchedule parses the explicit Schedule entries, dropping any that fail to
// parse or are non-positive. Validate rejects those values on load/reload;
// filtering here is the defensive fallback for directly-constructed configs so a
// restart can never be scheduled without a positive delay. It returns nil when
// Schedule is empty or nothing valid survives, signalling geometric mode to
// callers.
func (r OrchestratorRestartConfig) parsedSchedule() []time.Duration {
	if len(r.Schedule) == 0 {
		return nil
	}

	out := make([]time.Duration, 0, len(r.Schedule))

	for _, s := range r.Schedule {
		d, err := ParseDurationWithDays(s)
		if err != nil || d <= 0 {
			continue
		}

		out = append(out, d)
	}

	if len(out) == 0 {
		return nil
	}

	return out
}

// DelayForLevel returns the restart delay for a given (0-based) backoff level.
// An explicit Schedule wins, with its final entry repeating past its length;
// otherwise the delay is computed geometrically. With no restart config at all
// this reproduces graith's historical schedule (2s,4s,8s,16s,32s,60s,300s).
func (r OrchestratorRestartConfig) DelayForLevel(level int) time.Duration {
	if level < 0 {
		level = 0
	}

	if sched := r.parsedSchedule(); sched != nil {
		if level >= len(sched) {
			level = len(sched) - 1
		}

		return sched[level]
	}

	// Nothing configured at all: preserve the historical schedule exactly rather
	// than the (subtly different) geometric curve.
	if r.InitialBackoff == "" && r.MaxBackoff == "" && r.Multiplier == 0 {
		idx := level
		if idx >= len(orchestratorDefaultSchedule) {
			idx = len(orchestratorDefaultSchedule) - 1
		}

		return orchestratorDefaultSchedule[idx]
	}

	initial := positiveDurationOrDefault(r.InitialBackoff, OrchestratorInitialBackoffDefault)
	maxDelay := positiveDurationOrDefault(r.MaxBackoff, OrchestratorMaxBackoffDefault)

	// A finite value <= 1 falls back to the default; so does any non-finite
	// value (NaN/±Inf), which Validate rejects at load but which a directly
	// constructed config could still carry. Keeping the loop below on a finite
	// multiplier > 1 keeps the delay positive, monotonic, and capped rather than
	// collapsing through time.Duration(NaN) into the supervisor floor (#1303).
	mult := r.Multiplier
	if math.IsNaN(mult) || math.IsInf(mult, 0) || mult <= 1 {
		mult = OrchestratorMultiplierDefault
	}

	delay := float64(initial)
	for i := 0; i < level; i++ {
		delay *= mult
		if delay >= float64(maxDelay) {
			return maxDelay
		}
	}

	if d := time.Duration(delay); d > 0 && d < maxDelay {
		return d
	}

	return maxDelay
}

// StableResetDuration is how long a run must last before its exit resets the
// backoff level. Empty, unparseable, or non-positive uses
// OrchestratorStableResetDefault.
func (r OrchestratorRestartConfig) StableResetDuration() time.Duration {
	return positiveDurationOrDefault(r.StableReset, OrchestratorStableResetDefault)
}

// FreshStartThresholdOrDefault returns the consecutive-restart count that
// triggers a fresh start. Non-positive values fall back to the default.
func (r OrchestratorRestartConfig) FreshStartThresholdOrDefault() int {
	if r.FreshStartThreshold < 1 {
		return OrchestratorFreshStartThresholdDefault
	}

	return r.FreshStartThreshold
}

// durationOrDefault parses a duration string, returning def when it is empty,
// unparseable, or negative.
func durationOrDefault(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}

	d, err := ParseDurationWithDays(s)
	if err != nil || d < 0 {
		return def
	}

	return d
}

type OrchestratorSandboxConfig struct {
	ReadDirs   []string `toml:"read_dirs"`
	WriteDirs  []string `toml:"write_dirs"`
	ReadFiles  []string `toml:"read_files"`
	WriteFiles []string `toml:"write_files"`
}

func (o OrchestratorConfig) IdleTimeoutDuration() time.Duration {
	if o.IdleTimeout == "" {
		return 30 * time.Minute
	}

	d, err := ParseDurationWithDays(o.IdleTimeout)
	if err != nil {
		return 30 * time.Minute
	}

	return d
}

// AgentName resolves the agent type the orchestrator session runs as. An
// explicit [orchestrator] agent wins; otherwise it inherits the top-level
// default_agent (passed in by the caller, which has access to the full
// config), falling back to "claude" only when neither is set.
func (o OrchestratorConfig) AgentName(defaultAgent string) string {
	if o.Agent != "" {
		return o.Agent
	}

	if defaultAgent != "" {
		return defaultAgent
	}

	return "claude"
}

// LaunchConfig bounds concurrent agent-session startup and recovers sessions
// that stall during launch (issue #1092). Bursts of `gr new` otherwise let many
// heavyweight agent runtimes initialise at once, and the tail can stall for
// minutes or hang forever at ~9MB RSS (sandbox wrapper only, agent never loaded).
type LaunchConfig struct {
	// MaxConcurrent bounds how many agent spawns may be in their startup window
	// at once. Values < 1 fall back to the default (LaunchMaxConcurrentDefault).
	MaxConcurrent int `toml:"max_concurrent"`
	// StartupTimeout is how long a session may stay running with no output before
	// the startup watchdog kills and restarts it fresh. "0" disables the
	// watchdog; empty uses the default (LaunchStartupTimeoutDefault).
	StartupTimeout string `toml:"startup_timeout"`
	// SettleTimeout caps how long a launch holds its throttle slot waiting for
	// the session's first output before releasing it anyway. Empty uses the
	// default (LaunchSettleTimeoutDefault); "0" releases immediately after spawn.
	SettleTimeout string `toml:"settle_timeout"`
	// MaxRestarts caps how many consecutive startup-watchdog restarts a single
	// session may receive before it is marked errored instead of restarted again,
	// preventing a restart storm for a fundamentally-broken session (#1092). The
	// counter resets once the session produces output. Values < 1 fall back to the
	// default (LaunchMaxRestartsDefault). To turn the watchdog off entirely, set
	// startup_timeout to "0" rather than dropping this to zero.
	MaxRestarts int `toml:"max_restarts"`
	// WatchdogInterval is how often the startup watchdog scans for stuck sessions.
	// Empty, unparseable, or non-positive uses the default
	// (LaunchWatchdogIntervalDefault); a zero cadence would busy-loop. Read once
	// when the watchdog loop starts, so a change takes effect on the next daemon
	// (re)start.
	WatchdogInterval string `toml:"watchdog_interval"`
	// SlotPollInterval is how often a held throttle slot polls a freshly-spawned
	// session for its first output before releasing. Empty, unparseable, or
	// non-positive uses the default (LaunchSlotPollIntervalDefault); a zero cadence
	// would busy-loop.
	SlotPollInterval string `toml:"slot_poll_interval"`
}

// Launch tuning defaults. MaxConcurrent defaults to 3 because the #1092
// evidence showed ~4 concurrent startups completing fine while the 5th stalled.
const (
	LaunchMaxConcurrentDefault    = 3
	LaunchStartupTimeoutDefault   = 3 * time.Minute
	LaunchSettleTimeoutDefault    = 10 * time.Second
	LaunchMaxRestartsDefault      = 3
	LaunchWatchdogIntervalDefault = 15 * time.Second
	LaunchSlotPollIntervalDefault = 100 * time.Millisecond
)

// MaxConcurrentOrDefault returns the configured concurrency, clamped to a
// sensible minimum. A non-positive value means "use the default".
func (l LaunchConfig) MaxConcurrentOrDefault() int {
	if l.MaxConcurrent < 1 {
		return LaunchMaxConcurrentDefault
	}

	return l.MaxConcurrent
}

// StartupTimeoutDuration returns the watchdog threshold. Empty uses the default;
// an explicit "0" (or any non-positive parse) disables the watchdog.
func (l LaunchConfig) StartupTimeoutDuration() time.Duration {
	if l.StartupTimeout == "" {
		return LaunchStartupTimeoutDefault
	}

	d, err := ParseDurationWithDays(l.StartupTimeout)
	if err != nil || d < 0 {
		return LaunchStartupTimeoutDefault
	}

	return d
}

// SettleTimeoutDuration returns how long a slot waits for first output. Empty
// uses the default; an explicit "0" releases the slot as soon as the spawn
// returns.
func (l LaunchConfig) SettleTimeoutDuration() time.Duration {
	if l.SettleTimeout == "" {
		return LaunchSettleTimeoutDefault
	}

	d, err := ParseDurationWithDays(l.SettleTimeout)
	if err != nil || d < 0 {
		return LaunchSettleTimeoutDefault
	}

	return d
}

// MaxRestartsOrDefault returns the stuck-launch restart budget, or the default
// when < 1 (mirrors MaxConcurrentOrDefault). The watchdog is disabled via
// startup_timeout = "0", not by zeroing this.
func (l LaunchConfig) MaxRestartsOrDefault() int {
	if l.MaxRestarts < 1 {
		return LaunchMaxRestartsDefault
	}

	return l.MaxRestarts
}

// WatchdogIntervalDuration returns the watchdog scan cadence, or the default
// when unset, unparseable, or non-positive (a zero cadence would busy-loop).
func (l LaunchConfig) WatchdogIntervalDuration() time.Duration {
	return positiveDurationOrDefault(l.WatchdogInterval, LaunchWatchdogIntervalDefault)
}

// SlotPollIntervalDuration returns the settle poll cadence, or the default when
// unset, unparseable, or non-positive (a zero cadence would busy-loop).
func (l LaunchConfig) SlotPollIntervalDuration() time.Duration {
	return positiveDurationOrDefault(l.SlotPollInterval, LaunchSlotPollIntervalDefault)
}

// LifecycleConfig is the [lifecycle] block gathering the session-lifecycle and
// PTY policy that was previously spread as fixed constants and bare literals
// across the daemon, headless, and pty packages (issue #1243): the
// convert-to-interactive signal-escalation waits, the headless interrupt
// round-trip, mass-exit detection, the process-teardown grace, adopted-PTY
// babysit timing, scrollback hydration, terminal-input pacing, the default
// launch geometry, and the per-session log cap.
//
// The signal-escalation ORDER (interrupt → SIGTERM → SIGKILL) stays a code
// invariant; only the wait durations between steps are tunable here. Every field
// is optional: an empty/unparseable/out-of-range value falls back to the matching
// default constant, preserving the historical behaviour. Geometry and log/
// hydration limits apply only to sessions launched (or adopted) after the change;
// running sessions keep the geometry and caps they started with.
type LifecycleConfig struct {
	// ConvertSettleTimeout bounds how long ConvertToInteractive waits for an
	// interrupted headless process to settle and exit before escalating to
	// SIGTERM. Empty or non-positive uses the default (ConvertSettleTimeoutDefault).
	ConvertSettleTimeout string `toml:"convert_settle_timeout"`
	// ConvertKillTimeout bounds the SIGTERM step before the final SIGKILL. Empty
	// or non-positive uses the default (ConvertKillTimeoutDefault).
	ConvertKillTimeout string `toml:"convert_kill_timeout"`
	// ConvertForceKillTimeout bounds the final wait after SIGKILL so a process
	// whose Done() never closes can't stall the convert forever. Empty or
	// non-positive uses the default (ConvertForceKillTimeoutDefault).
	ConvertForceKillTimeout string `toml:"convert_force_kill_timeout"`
	// MassExitWindow is the rolling window over which many near-simultaneous
	// session exits are counted as a likely external signal (OOM killer/jetsam).
	// Empty or non-positive uses the default (MassExitWindowDefault).
	MassExitWindow string `toml:"mass_exit_window"`
	// MassExitThreshold is how many exits within MassExitWindow trigger the
	// mass-exit warning. Values < 1 fall back to the default (MassExitThresholdDefault).
	MassExitThreshold int `toml:"mass_exit_threshold"`
	// ProcessKillGrace is how long killProcessGroup waits after SIGTERM before
	// sending SIGKILL to a session's process group. Empty or non-positive uses the
	// default (ProcessKillGraceDefault).
	ProcessKillGrace string `toml:"process_kill_grace"`
	// AdoptedTimeout is the safety deadline the adopted-PTY babysit loop applies
	// when it cannot verify process identity by start time. Empty or non-positive
	// uses the default (AdoptedTimeoutDefault). Applies to sessions adopted after
	// the change (daemon upgrade).
	AdoptedTimeout string `toml:"adopted_timeout"`
	// AdoptedPollInterval is how often the adopted-PTY babysit loop polls for
	// process exit. Empty or non-positive uses the default
	// (AdoptedPollIntervalDefault); a zero cadence would busy-loop.
	AdoptedPollInterval string `toml:"adopted_poll_interval"`
	// ScrollbackHydrationBytes is how many bytes of the scrollback tail are
	// replayed into an adopted session's virtual screen at adopt time. Values < 0
	// fall back to the default (ScrollbackHydrationBytesDefault); "0" disables
	// hydration.
	ScrollbackHydrationBytes int `toml:"scrollback_hydration_bytes"`
	// InputDelay is the pause between writing text and the submit carriage return
	// in WriteInputAndSubmit, so a TUI can process the text before Enter arrives.
	// Empty, unparseable, or non-positive uses InputDelayDefault. The daemon
	// applies changes to live sessions on their next typed submit.
	InputDelay string `toml:"input_delay"`
	// DefaultCols / DefaultRows are the terminal geometry used by daemon launch
	// paths (watchdog restart, orchestrator, scenarios, triggers, adoption) when
	// no client geometry is available. Values < 1 fall back to the defaults
	// (DefaultColsDefault / DefaultRowsDefault). Applies to sessions launched
	// after the change; an attaching client resizes to its real geometry.
	DefaultCols int `toml:"default_cols"`
	DefaultRows int `toml:"default_rows"`
	// MaxLogBytes caps the per-session scrollback log file. Values < 0 fall back
	// to the default (MaxLogBytesDefault); "0" means unlimited. Applies to sessions
	// launched (or adopted) after the change.
	MaxLogBytes int64 `toml:"max_log_bytes"`
}

// Lifecycle policy defaults. Each mirrors the fixed constant or bare literal
// that governed the behaviour before issue #1243 made the policy configurable.
const (
	ConvertSettleTimeoutDefault     = 5 * time.Second
	ConvertKillTimeoutDefault       = 3 * time.Second
	ConvertForceKillTimeoutDefault  = 3 * time.Second
	MassExitWindowDefault           = 2 * time.Second
	MassExitThresholdDefault        = 5
	ProcessKillGraceDefault         = 5 * time.Second
	AdoptedTimeoutDefault           = 24 * time.Hour
	AdoptedPollIntervalDefault      = time.Second
	ScrollbackHydrationBytesDefault = 128 * 1024
	InputDelayDefault               = 150 * time.Millisecond
	DefaultColsDefault              = 80
	DefaultRowsDefault              = 24
	MaxLogBytesDefault              = 100 * 1024 * 1024
)

// ConvertSettleTimeoutDuration returns the interrupt→settle wait, or the default
// when unset, unparseable, or non-positive.
func (l LifecycleConfig) ConvertSettleTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(l.ConvertSettleTimeout, ConvertSettleTimeoutDefault)
}

// ConvertKillTimeoutDuration returns the SIGTERM-step wait, or the default when
// unset, unparseable, or non-positive.
func (l LifecycleConfig) ConvertKillTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(l.ConvertKillTimeout, ConvertKillTimeoutDefault)
}

// ConvertForceKillTimeoutDuration returns the post-SIGKILL wait, or the default
// when unset, unparseable, or non-positive.
func (l LifecycleConfig) ConvertForceKillTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(l.ConvertForceKillTimeout, ConvertForceKillTimeoutDefault)
}

// MassExitWindowDuration returns the mass-exit detection window, or the default
// when unset, unparseable, or non-positive.
func (l LifecycleConfig) MassExitWindowDuration() time.Duration {
	return positiveDurationOrDefault(l.MassExitWindow, MassExitWindowDefault)
}

// MassExitThresholdOrDefault returns the mass-exit exit-count threshold, or the
// default when < 1 (a zero threshold has no meaningful trigger).
func (l LifecycleConfig) MassExitThresholdOrDefault() int {
	if l.MassExitThreshold < 1 {
		return MassExitThresholdDefault
	}

	return l.MassExitThreshold
}

// ProcessKillGraceDuration returns the SIGTERM→SIGKILL grace, or the default
// when unset, unparseable, or non-positive.
func (l LifecycleConfig) ProcessKillGraceDuration() time.Duration {
	return positiveDurationOrDefault(l.ProcessKillGrace, ProcessKillGraceDefault)
}

// AdoptedTimeoutDuration returns the adopted-PTY safety deadline, or the default
// when unset, unparseable, or non-positive.
func (l LifecycleConfig) AdoptedTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(l.AdoptedTimeout, AdoptedTimeoutDefault)
}

// AdoptedPollIntervalDuration returns the adopted-PTY poll cadence, or the
// default when unset, unparseable, or non-positive (a zero cadence would busy-loop).
func (l LifecycleConfig) AdoptedPollIntervalDuration() time.Duration {
	return positiveDurationOrDefault(l.AdoptedPollInterval, AdoptedPollIntervalDefault)
}

// ScrollbackHydrationBytesOrDefault returns the adopt-time hydration size. A
// value < 0 means "use the default"; "0" is honoured (disable hydration).
func (l LifecycleConfig) ScrollbackHydrationBytesOrDefault() int {
	if l.ScrollbackHydrationBytes < 0 {
		return ScrollbackHydrationBytesDefault
	}

	return l.ScrollbackHydrationBytes
}

// InputDelayDuration returns the type-then-submit pause, or the default when
// unset, unparseable, or non-positive (a zero pause would defeat the paste guard).
func (l LifecycleConfig) InputDelayDuration() time.Duration {
	return positiveDurationOrDefault(l.InputDelay, InputDelayDefault)
}

// DefaultColsOrDefault returns the default launch column count, or the default
// when < 1.
func (l LifecycleConfig) DefaultColsOrDefault() uint16 {
	if l.DefaultCols < 1 {
		return DefaultColsDefault
	}

	return uint16(l.DefaultCols) //nolint:gosec // G115: validated < 1 above; a config typo far exceeding uint16 is clamped at load by Validate.
}

// DefaultRowsOrDefault returns the default launch row count, or the default when < 1.
func (l LifecycleConfig) DefaultRowsOrDefault() uint16 {
	if l.DefaultRows < 1 {
		return DefaultRowsDefault
	}

	return uint16(l.DefaultRows) //nolint:gosec // G115: validated < 1 above; a config typo far exceeding uint16 is clamped at load by Validate.
}

// MaxLogBytesOrDefault returns the per-session log cap. A value < 0 means "use
// the default"; "0" is honoured (unlimited, as the scrollback writer treats a
// non-positive cap as no limit).
func (l LifecycleConfig) MaxLogBytesOrDefault() int64 {
	if l.MaxLogBytes < 0 {
		return MaxLogBytesDefault
	}

	return l.MaxLogBytes
}

// DetectionConfig is the [detection] block gathering the agent-detection and
// status-classification timing policy that was previously spread as fixed
// constants across the daemon and detector packages (issue #1241). Every field
// is optional: an empty or unparseable value falls back to the matching
// default constant, preserving the historical behaviour.
type DetectionConfig struct {
	// ScanInterval is how often the detection loop scans PTY scrollback to
	// classify low-risk agent status (active/ready). Empty uses the default
	// (DetectionScanIntervalDefault).
	ScanInterval string `toml:"scan_interval"`
	// FetchInterval is how often the detection loop refreshes remote tracking
	// refs (`git fetch`) so the diverged-from-base count stays fresh. Empty uses
	// the default (DetectionFetchIntervalDefault).
	FetchInterval string `toml:"fetch_interval"`
	// FetchTimeout bounds a single per-repo `git fetch` so a slow or hung remote
	// can't stall the fetch pass for other sessions. Empty uses the default
	// (DetectionFetchTimeoutDefault).
	FetchTimeout string `toml:"fetch_timeout"`
	// SilentThreshold is how long a running session's PTY may produce zero
	// output before the daemon warns it is silent (issue #1087). Empty uses the
	// default (DetectionSilentThresholdDefault).
	SilentThreshold string `toml:"silent_threshold"`
	// AdoptedGrace is the window after daemon-upgrade PTY adoption during which
	// an unknown detection result falls back to the previous status instead of
	// clobbering it. Empty uses the default (DetectionAdoptedGraceDefault).
	AdoptedGrace string `toml:"adopted_grace"`
	// RecentOutputWindow is the age below which recent PTY output alone implies
	// the agent is active when pattern matching is inconclusive. Empty uses the
	// default (DetectionRecentOutputWindowDefault).
	RecentOutputWindow string `toml:"recent_output_window"`
	// HookStartWindow is how long a SessionStart hook report stays authoritative
	// over PTY scraping. Empty uses the default (DetectionHookStartWindowDefault).
	HookStartWindow string `toml:"hook_start_window"`
	// HookActivityWindow is how long a tool-use hook report (UserPromptSubmit,
	// PreToolUse, PostToolUse) stays authoritative. Empty uses the default
	// (DetectionHookActivityWindowDefault).
	HookActivityWindow string `toml:"hook_activity_window"`
	// HookTerminalWindow is how long a terminal hook report (Stop or idle_prompt)
	// stays authoritative. Agent-native permission prompts do not alter Graith
	// status. Empty uses the default (DetectionHookTerminalWindowDefault).
	HookTerminalWindow string `toml:"hook_terminal_window"`
}

// Detection timing defaults. Each mirrors the fixed constant that governed the
// behaviour before issue #1241 made the policy configurable.
const (
	DetectionScanIntervalDefault       = 500 * time.Millisecond
	DetectionFetchIntervalDefault      = 5 * time.Minute
	DetectionFetchTimeoutDefault       = 30 * time.Second
	DetectionSilentThresholdDefault    = 20 * time.Second
	DetectionAdoptedGraceDefault       = 60 * time.Second
	DetectionRecentOutputWindowDefault = 3 * time.Second
	DetectionHookStartWindowDefault    = 5 * time.Second
	DetectionHookActivityWindowDefault = 30 * time.Second
	DetectionHookTerminalWindowDefault = 30 * time.Minute
)

// ScanIntervalDuration returns the PTY scan cadence, or the default when unset,
// unparseable, or non-positive (a zero/negative scan interval would busy-loop).
func (d DetectionConfig) ScanIntervalDuration() time.Duration {
	return positiveDurationOrDefault(d.ScanInterval, DetectionScanIntervalDefault)
}

// FetchIntervalDuration returns the remote-fetch cadence, or the default when
// unset, unparseable, or non-positive.
func (d DetectionConfig) FetchIntervalDuration() time.Duration {
	return positiveDurationOrDefault(d.FetchInterval, DetectionFetchIntervalDefault)
}

// FetchTimeoutDuration returns the per-repo fetch timeout, or the default when
// unset, unparseable, or non-positive.
func (d DetectionConfig) FetchTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(d.FetchTimeout, DetectionFetchTimeoutDefault)
}

// SilentThresholdDuration returns the zero-output warning window. Empty or
// unparseable uses the default; a non-positive value keeps the default because
// a session is never past a "zero" threshold in a meaningful way.
func (d DetectionConfig) SilentThresholdDuration() time.Duration {
	return positiveDurationOrDefault(d.SilentThreshold, DetectionSilentThresholdDefault)
}

// AdoptedGraceDuration returns the adopted-session fallback window, or the
// default when unset or unparseable. A "0" disables the fallback.
func (d DetectionConfig) AdoptedGraceDuration() time.Duration {
	return durationOrDefault(d.AdoptedGrace, DetectionAdoptedGraceDefault)
}

// RecentOutputWindowDuration returns the recent-output-implies-active window,
// or the default when unset or unparseable. A "0" disables the fallback.
func (d DetectionConfig) RecentOutputWindowDuration() time.Duration {
	return durationOrDefault(d.RecentOutputWindow, DetectionRecentOutputWindowDefault)
}

// HookStartWindowDuration returns the SessionStart hook-authority window, or
// the default when unset, unparseable, or non-positive.
func (d DetectionConfig) HookStartWindowDuration() time.Duration {
	return positiveDurationOrDefault(d.HookStartWindow, DetectionHookStartWindowDefault)
}

// HookActivityWindowDuration returns the tool-use hook-authority window, or the
// default when unset, unparseable, or non-positive.
func (d DetectionConfig) HookActivityWindowDuration() time.Duration {
	return positiveDurationOrDefault(d.HookActivityWindow, DetectionHookActivityWindowDefault)
}

// HookTerminalWindowDuration returns the ready/error hook-authority window,
// or the default when unset, unparseable, or non-positive.
func (d DetectionConfig) HookTerminalWindowDuration() time.Duration {
	return positiveDurationOrDefault(d.HookTerminalWindow, DetectionHookTerminalWindowDefault)
}

// positiveDurationOrDefault parses a duration string, returning def when it is
// empty, unparseable, or non-positive. Used for windows where a zero or
// negative value has no sensible meaning (cadences, timeouts, authority spans).
func positiveDurationOrDefault(s string, def time.Duration) time.Duration {
	if s == "" {
		return def
	}

	d, err := ParseDurationWithDays(s)
	if err != nil || d <= 0 {
		return def
	}

	return d
}

// TokenAccounting is the [token_accounting] block controlling the daemon's
// per-session token-usage loop, which periodically re-derives token totals from
// each supported session's on-disk transcript (issue #1244). The values were
// previously fixed constants in internal/daemon/tokens.go; every field is
// optional and falls back to the matching default constant, preserving the
// historical behaviour.
type TokenAccounting struct {
	// PollInterval is the cadence at which the loop re-derives per-session token
	// usage from transcripts. Empty, unparseable, or non-positive uses the
	// default (TokenPollIntervalDefault); a zero cadence would busy-loop.
	PollInterval string `toml:"poll_interval"`
	// StartupDelay is the short first-tick delay after a daemon (re)start so
	// token columns aren't blank for a full interval. Empty or unparseable uses the
	// default (TokenStartupDelayDefault); an explicit "0" polls immediately.
	StartupDelay string `toml:"startup_delay"`
	// BatchSize bounds how many sessions are (re)parsed per tick so a large fleet
	// with big transcripts can't stall the loop. Values < 1 fall back to the
	// default (TokenBatchSizeDefault).
	BatchSize int `toml:"batch_size"`
}

// Token-accounting defaults mirror the fixed constants that governed the loop
// before issue #1244 made the policy configurable.
const (
	TokenPollIntervalDefault = 30 * time.Second
	TokenStartupDelayDefault = 5 * time.Second
	TokenBatchSizeDefault    = 8
)

// PollIntervalDuration returns the token-poll cadence, or the default when
// unset, unparseable, or non-positive (a zero cadence would busy-loop).
func (t TokenAccounting) PollIntervalDuration() time.Duration {
	return positiveDurationOrDefault(t.PollInterval, TokenPollIntervalDefault)
}

// StartupDelayDuration returns the first-tick delay, or the default when unset
// or unparseable. An explicit "0" is honoured (poll immediately after start).
func (t TokenAccounting) StartupDelayDuration() time.Duration {
	return durationOrDefault(t.StartupDelay, TokenStartupDelayDefault)
}

// BatchSizeOrDefault returns the per-tick parse cap, clamped to a sensible
// minimum. A non-positive value means "use the default".
func (t TokenAccounting) BatchSizeOrDefault() int {
	if t.BatchSize < 1 {
		return TokenBatchSizeDefault
	}

	return t.BatchSize
}

// ResourceMonitor is the [resource_monitor] block controlling the daemon's
// per-session resource-sampling loop, which snapshots each live session's
// process-group RSS/CPU/FD usage (issue #1244). The values were previously
// fixed constants in internal/daemon/resource_monitor.go; every field is
// optional and falls back to the matching default constant.
type ResourceMonitor struct {
	// SampleInterval is the cadence at which each session's process group is
	// snapshotted (and the per-session spacing that keeps a launch-burst kick
	// from replacing an established session's history). Empty, unparseable, or
	// non-positive uses the default (ResourceSampleIntervalDefault).
	SampleInterval string `toml:"sample_interval"`
	// SampleHistory is how many recent samples are retained per session (the
	// window shown in an abnormal-exit report). Values < 1 fall back to the
	// default (ResourceSampleHistoryDefault).
	SampleHistory int `toml:"sample_history"`
}

// Resource-monitor defaults mirror the fixed constants that governed the loop
// before issue #1244 made the policy configurable.
const (
	ResourceSampleIntervalDefault = 30 * time.Second
	ResourceSampleHistoryDefault  = 5
)

// SampleIntervalDuration returns the sampling cadence, or the default when
// unset, unparseable, or non-positive (a zero cadence would busy-loop).
func (r ResourceMonitor) SampleIntervalDuration() time.Duration {
	return positiveDurationOrDefault(r.SampleInterval, ResourceSampleIntervalDefault)
}

// SampleHistoryOrDefault returns the retained-sample count, clamped to a
// sensible minimum. A non-positive value means "use the default".
func (r ResourceMonitor) SampleHistoryOrDefault() int {
	if r.SampleHistory < 1 {
		return ResourceSampleHistoryDefault
	}

	return r.SampleHistory
}

// LimitsConfig is the [limits] block gathering the user-visible output, log,
// wait, and display truncation caps that were previously duplicated as
// unrelated Go constants and literals across the daemon and CLI (issue #1252).
// Unifying them means changing one place updates every surface.
// Every field is optional: a value < 1 falls back to the matching default
// constant, preserving the historical behaviour. Units are stated in each field
// name (lines, bytes, runes) so a single number is unambiguous.
type LimitsConfig struct {
	// LogLines is the default number of trailing output lines shown when a
	// `lines`/`-n` count is not given: `gr logs` and the raw scrollback
	// replay/fallback sent to a client on attach share it. It does not control
	// terminal-owned interactive history; see TerminalConfig.HistoryRows.
	// Values < 1 fall back to the default (LimitsLogLinesDefault).
	LogLines int `toml:"log_lines"`
	// WaitScanLines bounds how much existing scrollback `gr wait --contains`
	// scans for an already-present match before it starts following live output.
	// Values < 1 fall back to the default (LimitsWaitScanLinesDefault).
	WaitScanLines int `toml:"wait_scan_lines"`
	// WaitBufferBytes bounds the retained partial line in the live `gr wait`
	// matcher so a long stream without a newline can't grow the buffer without
	// limit. Values < 1 fall back to the default (LimitsWaitBufferBytesDefault).
	WaitBufferBytes int `toml:"wait_buffer_bytes"`
	// LastMessageRunes bounds the agent's final Stop message the status hook
	// forwards to the daemon, so a large final output never becomes an unbounded
	// control frame. Counted in runes (never splits a multi-byte character).
	// Values < 1 fall back to the default (LimitsLastMessageRunesDefault).
	LastMessageRunes int `toml:"last_message_runes"`
	// InboxPreviewBytes bounds the unread-inbox preview injected into a session's
	// SessionStart hook context. Values < 1 fall back to the default
	// (LimitsInboxPreviewBytesDefault).
	InboxPreviewBytes int `toml:"inbox_preview_bytes"`
}

// Limits defaults mirror the fixed constants and literals that governed each
// surface before issue #1252 unified them.
const (
	LimitsLogLinesDefault          = 300
	LimitsWaitScanLinesDefault     = 500
	LimitsWaitBufferBytesDefault   = 64 * 1024
	LimitsLastMessageRunesDefault  = 2000
	LimitsInboxPreviewBytesDefault = 1000
)

// LogLinesOrDefault returns the default log-tail line count, clamped to a
// sensible minimum. A value < 1 means "use the default".
func (l LimitsConfig) LogLinesOrDefault() int {
	if l.LogLines < 1 {
		return LimitsLogLinesDefault
	}

	return l.LogLines
}

// WaitScanLinesOrDefault returns the `gr wait` scrollback-scan line count,
// clamped to a sensible minimum. A value < 1 means "use the default".
func (l LimitsConfig) WaitScanLinesOrDefault() int {
	if l.WaitScanLines < 1 {
		return LimitsWaitScanLinesDefault
	}

	return l.WaitScanLines
}

// WaitBufferBytesOrDefault returns the `gr wait` matcher partial-line cap,
// clamped to a sensible minimum. A value < 1 means "use the default".
func (l LimitsConfig) WaitBufferBytesOrDefault() int {
	if l.WaitBufferBytes < 1 {
		return LimitsWaitBufferBytesDefault
	}

	return l.WaitBufferBytes
}

// LastMessageRunesOrDefault returns the hook last-message rune cap, clamped to
// a sensible minimum. A value < 1 means "use the default".
func (l LimitsConfig) LastMessageRunesOrDefault() int {
	if l.LastMessageRunes < 1 {
		return LimitsLastMessageRunesDefault
	}

	return l.LastMessageRunes
}

// InboxPreviewBytesOrDefault returns the inbox-preview byte cap, clamped to a
// sensible minimum. A value < 1 means "use the default".
func (l LimitsConfig) InboxPreviewBytesOrDefault() int {
	if l.InboxPreviewBytes < 1 {
		return LimitsInboxPreviewBytesDefault
	}

	return l.InboxPreviewBytes
}

// TerminalConfig is the [terminal] block: user-tunable interactive terminal
// preferences: how often interactive session views refresh, how wide a
// `gr status` summary may grow in the Navigator before truncation, and how much
// terminal-owned formatted history a PTY retains for interactive scroll mode.
//
// Session-lifecycle presentation (the fallback terminal geometry and the
// per-session scrollback cap) is deliberately NOT here: it lives in the
// [lifecycle] block (issue #1243, default_cols/default_rows/max_log_bytes),
// which owns the daemon's raw scrollback and PTY seed geometry. Layout
// invariants (the Navigator's column arithmetic, wrap widths, the minimum name
// column, and the GUI's frame rate) are also excluded — they must match render
// logic and stay as documented constants. Every field is optional and falls
// back to its default constant.
type TerminalConfig struct {
	// RefreshInterval is the cadence at which the Session Navigator, attached
	// status bar, and message viewer re-poll the daemon for fresh session state.
	// Empty, unparseable, or non-positive uses the default
	// (TerminalRefreshIntervalDefault); a zero cadence would busy-loop.
	RefreshInterval string `toml:"refresh_interval"`
	// SummaryWidth is the maximum visible width (in cells) of a `gr status`
	// summary shown against a session in the Navigator before it is truncated with
	// an ellipsis. Values < 1 fall back to the default (TerminalSummaryWidth).
	SummaryWidth int `toml:"summary_width"`
	// HistoryRows is the requested formatted terminal-owned history depth for
	// new/adopted PTY sessions. Values < 1 fall back to the default
	// (TerminalHistoryRowsDefault). The PTY backend may clamp this further by
	// its own row and cell ceilings.
	HistoryRows int `toml:"history_rows"`
}

// Terminal defaults back the [terminal] accessors when a value is omitted or
// non-positive.
const (
	TerminalRefreshIntervalDefault = 2 * time.Second
	TerminalSummaryWidth           = 40
	TerminalHistoryRowsDefault     = 2000
)

// RefreshIntervalDuration returns the TUI refresh cadence, or the default when
// unset, unparseable, or non-positive (a zero cadence would busy-loop).
func (t TerminalConfig) RefreshIntervalDuration() time.Duration {
	return positiveDurationOrDefault(t.RefreshInterval, TerminalRefreshIntervalDefault)
}

// SummaryWidthValue returns the Navigator summary truncation width, or the default
// when the configured value is non-positive.
func (t TerminalConfig) SummaryWidthValue() int {
	if t.SummaryWidth < 1 {
		return TerminalSummaryWidth
	}

	return t.SummaryWidth
}

// HistoryRowsOrDefault returns the formatted terminal-owned scrollback row
// depth for new/adopted PTY sessions, or the default when the configured value
// is non-positive. This deliberately does not fall back to [limits].log_lines.
func (t TerminalConfig) HistoryRowsOrDefault() int {
	if t.HistoryRows < 1 {
		return TerminalHistoryRowsDefault
	}

	return t.HistoryRows
}

type GitPullConfig struct {
	Enabled  bool   `toml:"enabled"`
	Interval string `toml:"interval"`
}

func (g GitPullConfig) IntervalDuration() time.Duration {
	if g.Interval == "" {
		return time.Hour
	}

	d, err := ParseDurationWithDays(g.Interval)
	if err != nil {
		return time.Hour
	}

	return d
}

// PRWatchConfig controls the PR & CI awareness loop, which resolves each
// session's GitHub PR via the gh CLI, polls its CI checks and review comments,
// and notifies the owning session's inbox on meaningful transitions.
//
// Every notify_* sub-option defaults on: enabling pr_watch is meant to be a
// single switch (enabled = true) that turns on all notifications, and users
// selectively disable the classes they don't want. The classes are still gated
// separately because they carry different authority — a CI failure is a machine
// verdict (safe to act on), while a review comment or decision is human intent
// that may not be actionable — so each can be turned off independently.
//
// Comments come in two distinct kinds, each with its own gate:
//   - NotifyReviewComments covers inline code-review comments (the
//     pulls/{n}/comments surface) — feedback anchored to a file and line.
//   - NotifyPRComments covers regular conversation comments on the PR thread
//     (the issues/{n}/comments surface) — issue-style comments not tied to a
//     line of code.
//
// They are separate signals: a reviewer leaving inline nits and someone
// dropping a "ship it" on the conversation thread differ, and a user may want
// one without the other.
//
// For backward compatibility, notify_pr_comments used to be folded into
// notify_review_comments; see applyPRWatchCommentCompat, which keeps an older
// config that only set notify_review_comments delivering conversation comments.
type PRWatchConfig struct {
	Enabled               bool   `toml:"enabled"`
	NotifyCIFailures      bool   `toml:"notify_ci_failures"`
	NotifyMergeConflicts  bool   `toml:"notify_merge_conflicts"`
	NotifyReviewComments  bool   `toml:"notify_review_comments"`
	NotifyPRComments      bool   `toml:"notify_pr_comments"`
	NotifyReviewDecisions bool   `toml:"notify_review_decisions"`
	NotifyPRLifecycle     bool   `toml:"notify_pr_lifecycle"`
	NotifyCIRecovery      bool   `toml:"notify_ci_recovery"`
	PollPending           string `toml:"poll_pending"`
	PollTerminal          string `toml:"poll_terminal"`
	PollMerged            string `toml:"poll_merged"`
	MaxNotificationsPerPR int    `toml:"max_notifications_per_pr"`
	Debounce              string `toml:"debounce"`
	// CommentAuthorAllowlist trusts individual comment authors by login,
	// case-insensitively and matched against the full "<name>[bot]" string. It is
	// the ONLY way to trust a bot or GitHub App (their author_association is
	// unreliable — a bot can carry NONE or CONTRIBUTOR), and also covers named
	// users. Defaults empty; discovery is via the orchestrator trust prompt.
	CommentAuthorAllowlist []string `toml:"comment_author_allowlist"`
	// TrustedAuthorAssociations is the set of GitHub author_association values
	// treated as trusted. Defaults to OWNER/MEMBER/COLLABORATOR when unset (the
	// "has write access to, or is a member of the org that owns, the repo" tier);
	// CONTRIBUTOR is deliberately excluded. Values are normalised to upper-case
	// via TrustedAssociationSet.
	TrustedAuthorAssociations []string `toml:"trusted_author_associations"`
	// NotifyUntrustedAuthors, when true, sends a one-time metadata-only message to
	// the orchestrator the first time a comment from a not-yet-trusted author is
	// seen, so the user can decide whether to allowlist them. It NEVER carries
	// the untrusted comment body. False disables the prompt entirely (silent drop,
	// still logged).
	NotifyUntrustedAuthors bool `toml:"notify_untrusted_authors"`
	// Advanced holds the low-level watcher-tuning knobs (loop cadence, batch size,
	// caches, rate limits, ref-watch timing, gh timeout). Every field is optional
	// and falls back to a sensible default via the accessors below, so a config
	// that omits [pr_watch.advanced] entirely behaves exactly as before. Expose
	// these only for operators who need to trade off load, latency, retention, and
	// prompt-injection surface — the defaults suit ordinary use.
	Advanced PRWatchAdvancedConfig `toml:"advanced"`
	Push     PRWatchPushConfig     `toml:"push"`
}

// PRWatchPushConfig controls the experimental, loopback-only GitHub webhook
// accelerator. It is deliberately disabled unless an explicit repository
// allowlist is supplied; polling remains authoritative and always available.
type PRWatchPushConfig struct {
	Enabled      bool     `toml:"enabled"`
	Repositories []string `toml:"repositories"`
	BindAddress  string   `toml:"bind_address"`
	Route        string   `toml:"route"`
	Secret       string   `toml:"secret"`
	BodyMaxBytes int      `toml:"body_max_bytes"`
	QueueSize    int      `toml:"queue_size"`
	DedupeSize   int      `toml:"dedupe_size"`
	DedupeTTL    string   `toml:"dedupe_ttl"`
	Debounce     string   `toml:"debounce"`
	// ForwardArgs configures the gh webhook-forward subcommand and its
	// placeholders: {repository}, {events}, {url}, and {secret}.
	ForwardArgs []string `toml:"forward_args"`
}

const (
	PRWatchPushBodyMaxBytes = 1 << 20
	PRWatchPushQueueMax     = 4096
	PRWatchPushDedupeMax    = 10000
	PRWatchPushSecretMinLen = 32
)

//nolint:wsl_v5 // compact bounds accessors keep each policy together.
func (p PRWatchPushConfig) BodyLimit() int {
	if p.BodyMaxBytes <= 0 || p.BodyMaxBytes > PRWatchPushBodyMaxBytes {
		return PRWatchPushBodyMaxBytes
	}
	return p.BodyMaxBytes
}

//nolint:wsl_v5 // compact bounds accessor.
func (p PRWatchPushConfig) QueueLimit() int {
	if p.QueueSize <= 0 {
		return 256
	}
	if p.QueueSize > PRWatchPushQueueMax {
		return PRWatchPushQueueMax
	}
	return p.QueueSize
}

//nolint:wsl_v5 // compact bounds accessor.
func (p PRWatchPushConfig) DedupeLimit() int {
	if p.DedupeSize <= 0 {
		return 2048
	}
	if p.DedupeSize > PRWatchPushDedupeMax {
		return PRWatchPushDedupeMax
	}
	return p.DedupeSize
}

func (p PRWatchPushConfig) DedupeDuration() time.Duration {
	return positiveDurationOrDefault(p.DedupeTTL, 24*time.Hour)
}

func (p PRWatchPushConfig) DebounceDuration() time.Duration {
	return positiveDurationOrDefault(p.Debounce, 750*time.Millisecond)
}

//nolint:wsl_v5 // compact loopback validation accessor.
func (p PRWatchPushConfig) LoopbackAddress() string {
	if p.BindAddress == "" {
		return "127.0.0.1:0"
	}
	if strings.HasPrefix(p.BindAddress, "127.0.0.1:") || strings.HasPrefix(p.BindAddress, "[::1]:") {
		return p.BindAddress
	}
	return "127.0.0.1:0"
}

// ExpandedForwardArgs substitutes the values supplied by the managed
// forwarder into the operator-configured external-tool argument vector.
//
//nolint:wsl_v5 // compact template expansion keeps the configured argv path together.
func (p PRWatchPushConfig) ExpandedForwardArgs(repository, events, endpoint, secret string) []string {
	values := map[string]string{
		"repository": repository,
		"events":     events,
		"url":        endpoint,
		"secret":     secret,
	}
	args := make([]string, len(p.ForwardArgs))
	for i, arg := range p.ForwardArgs {
		for name, value := range values {
			arg = strings.ReplaceAll(arg, "{"+name+"}", value)
		}
		args[i] = arg
	}
	return args
}

// PRWatchAdvancedConfig carries the advanced tuning for the PR/CI watch loop and
// its git-ref accelerator. These were formerly hard-coded policy literals in the
// daemon; they are surfaced here so an operator can tune load, latency, retention,
// and the untrusted-author prompt-injection surface without a rebuild. Every field
// is optional: an unset (zero) value resolves to the documented default through the
// PRWatchConfig accessors, so leaving [pr_watch.advanced] out is a no-op.
type PRWatchAdvancedConfig struct {
	// BaseTick is the base poll-loop cadence (per-session gating paces the actual
	// gh calls below it). Default 15s. Applied when the watch loop starts.
	BaseTick string `toml:"base_tick"`
	// BatchSize caps how many sessions are polled per tick, bounding gh load on a
	// large fleet. Default 3.
	BatchSize int `toml:"batch_size"`
	// NoPRNegativeCache is how long a branch with no PR is left before re-resolving
	// on the ordinary timer. Default 5m.
	NoPRNegativeCache string `toml:"no_pr_negative_cache"`
	// CommentBodyMaxBytes truncates each delivered PR-comment body to this many
	// bytes, bounding notification size. Default 1024.
	CommentBodyMaxBytes int `toml:"comment_body_max_bytes"`
	// NotificationRateLimit / NotificationRateWindow are the per-session rolling
	// anti-thrash backstop: at most this many notifications per window to one
	// session. Defaults 5 per 30m.
	NotificationRateLimit  int    `toml:"notification_rate_limit"`
	NotificationRateWindow string `toml:"notification_rate_window"`
	// UntrustedAuthorPromptRate / UntrustedAuthorPromptWindow bound the untrusted
	// comment-author trust prompt to the orchestrator (a security surface — a busy
	// public PR churning drive-by commenters must not flood it). Defaults 5 per 30m.
	UntrustedAuthorPromptRate   int    `toml:"untrusted_author_prompt_rate"`
	UntrustedAuthorPromptWindow string `toml:"untrusted_author_prompt_window"`
	// MaxPromptedAuthors bounds the persisted set of already-surfaced untrusted
	// authors so it can't grow without limit. Default 5000.
	MaxPromptedAuthors int `toml:"max_prompted_authors"`
	// KickCooldown is the minimum interval between git-ref-triggered immediate polls
	// of one session (belt-and-braces over the ref-watch debounce). Default 3s.
	KickCooldown string `toml:"kick_cooldown"`
	// KickChannelSize is the buffered kick-channel capacity; a full channel drops
	// the (best-effort) kick. Default 64. Applied when the watch state is built.
	KickChannelSize int `toml:"kick_channel_size"`
	// KickedNoPRBackoff is the short re-poll delay after a kicked poll finds no PR
	// yet (a push is usually moments before `gh pr create`), instead of parking on
	// the full negative cache. Default 20s.
	KickedNoPRBackoff string `toml:"kicked_no_pr_backoff"`
	// RefReconcileInterval is how often the git-ref watcher set is reconciled
	// against live sessions. Default 2s. Applied when the ref-watch loop starts.
	RefReconcileInterval string `toml:"ref_reconcile_interval"`
	// RefDebounce coalesces the burst of ref/reflog writes one push/commit/checkout
	// produces into a single kick. Default 750ms.
	RefDebounce string `toml:"ref_debounce"`
	// GHTimeout is the per-command timeout for the daemon's `gh` invocations, so a
	// hung gh can never stall the loop. Default 5s.
	GHTimeout string `toml:"gh_timeout"`
}

const (
	// PRWatchKickChannelSizeDefault absorbs a modest burst of git-ref events;
	// timer polling remains the fallback when the best-effort channel is full.
	PRWatchKickChannelSizeDefault = 64
	// PRWatchKickChannelSizeMax bounds startup allocation for the channel. A
	// 4096-entry buffer is ample for large fleets while keeping the allocation
	// small and predictable even when configuration is untrusted.
	PRWatchKickChannelSizeMax = 4096
)

// DefaultTrustedAssociations is the trusted author_association set used when
// pr_watch.trusted_author_associations is unset. It is the "has write access to,
// or is a member of the org that owns, the repo" tier; CONTRIBUTOR is excluded
// deliberately (on a public repo it means only "merged a commit once", and bots
// can carry it — see the author-trust design doc).
var DefaultTrustedAssociations = []string{"OWNER", "MEMBER", "COLLABORATOR"}

// TrustedAssociationSet returns the resolved set of trusted author_association
// values as an upper-cased lookup set. A configured list is normalised to
// upper-case (GitHub returns the enum upper-cased, but config is hand-written)
// and empty/whitespace entries are dropped.
//
// The nil vs present-but-empty distinction is load-bearing and fails CLOSED
// (issue #1039):
//
//   - A NIL slice means "unset" (the Go zero value, or a config built without
//     defaults) and falls back to DefaultTrustedAssociations. Load() seeds the
//     field from default_config.toml, so an unset key in a real config resolves
//     to the default three; nil here covers direct struct construction.
//   - A PRESENT-but-empty slice (trusted_author_associations = []) is an
//     explicit "trust no association" — allowlist-only mode — and is honoured
//     as an empty set. go-toml/v2 decodes `= []` to a non-nil empty slice, so it
//     is distinguishable from an absent key, and we must NOT silently widen it
//     back to the default (that would fail open on an operator asking to lock
//     the gate down).
func (p PRWatchConfig) TrustedAssociationSet() map[string]bool {
	if p.TrustedAuthorAssociations == nil {
		set := make(map[string]bool, len(DefaultTrustedAssociations))
		for _, a := range DefaultTrustedAssociations {
			set[a] = true
		}

		return set
	}

	set := make(map[string]bool, len(p.TrustedAuthorAssociations))

	for _, a := range p.TrustedAuthorAssociations {
		a = strings.ToUpper(strings.TrimSpace(a))
		if a != "" {
			set[a] = true
		}
	}

	return set
}

func parseDurationOr(s string, fallback time.Duration) time.Duration {
	if s == "" {
		return fallback
	}

	d, err := ParseDurationWithDays(s)
	if err != nil {
		return fallback
	}

	return d
}

// PollPendingDuration is the poll interval while a PR has pending/in-progress checks.
func (p PRWatchConfig) PollPendingDuration() time.Duration {
	return parseDurationOr(p.PollPending, 30*time.Second)
}

// PollTerminalDuration is the poll interval once all checks are terminal (PR still open).
func (p PRWatchConfig) PollTerminalDuration() time.Duration {
	return parseDurationOr(p.PollTerminal, 5*time.Minute)
}

// PollMergedDuration is the sweep interval for merged/closed PRs.
func (p PRWatchConfig) PollMergedDuration() time.Duration {
	return parseDurationOr(p.PollMerged, 15*time.Minute)
}

// DebounceDuration is the minimum cooldown between notifications to one session.
func (p PRWatchConfig) DebounceDuration() time.Duration {
	return parseDurationOr(p.Debounce, 2*time.Minute)
}

// MaxNotifications returns the per-head-SHA notification cap, defaulting to 10.
func (p PRWatchConfig) MaxNotifications() int {
	if p.MaxNotificationsPerPR <= 0 {
		return 10
	}

	return p.MaxNotificationsPerPR
}

// The accessors below resolve the [pr_watch.advanced] tuning knobs, each falling
// back to the daemon's historical default when the value is unset or unparseable.
// The embedded default_config.toml also carries these keys (the drift guard in
// TestPRWatchAdvancedEmbeddedDefaults enforces that), so `gr config show/diff/reset`
// surfaces them; the Go fallbacks here are the runtime fail-safes that back a
// directly-constructed or partial config (see issue #1228).
//
// Non-positive handling is NOT uniform, by design (issues #1285, #1304):
//   - Cadences fed to time.NewTicker (base_tick, ref_reconcile_interval) and the
//     two rolling anti-flood windows (notification_rate_window,
//     untrusted_author_prompt_window) use positiveDurationOrDefault, so "0" / a
//     negative value falls back to the default. A zero/negative ticker interval
//     panics; a zero/negative window prunes every prior timestamp and silently
//     disables the cap (notification anti-thrash, and the security-sensitive
//     untrusted-author prompt cap).
//   - The remaining duration knobs (no_pr_negative_cache, kick_cooldown,
//     kicked_no_pr_backoff, ref_debounce, gh_timeout) use parseDurationOr: they are
//     one-shot cache/backoff/throttle/timeout spans, not rolling anti-flood windows,
//     so a non-positive value is a harmless cadence change rather than a disabled cap.

// BaseTickDuration is the base poll-loop cadence. Default 15s; an unset,
// unparseable, or non-positive value uses the default (the poll loop feeds this
// straight to time.NewTicker, which panics on a non-positive interval).
func (p PRWatchConfig) BaseTickDuration() time.Duration {
	return positiveDurationOrDefault(p.Advanced.BaseTick, 15*time.Second)
}

// BatchSize caps sessions polled per tick. Default 3.
func (p PRWatchConfig) BatchSize() int {
	if p.Advanced.BatchSize <= 0 {
		return 3
	}

	return p.Advanced.BatchSize
}

// NoPRNegativeCacheDuration is the no-PR re-resolve interval. Default 5m.
func (p PRWatchConfig) NoPRNegativeCacheDuration() time.Duration {
	return parseDurationOr(p.Advanced.NoPRNegativeCache, 5*time.Minute)
}

// CommentBodyMaxBytes is the per-comment body truncation cap. Default 1024.
func (p PRWatchConfig) CommentBodyMaxBytes() int {
	if p.Advanced.CommentBodyMaxBytes <= 0 {
		return 1024
	}

	return p.Advanced.CommentBodyMaxBytes
}

// NotificationRateLimit is the per-session rolling notification cap. Default 5.
func (p PRWatchConfig) NotificationRateLimit() int {
	if p.Advanced.NotificationRateLimit <= 0 {
		return 5
	}

	return p.Advanced.NotificationRateLimit
}

// NotificationRateWindowDuration is the per-session rate-limit window. Default 30m;
// an unset, unparseable, or non-positive value uses the default. This window bounds
// a rolling anti-thrash cap (NotificationRateLimit), so a zero/negative value must
// not slip through: it would prune every prior timestamp and disable the cap
// (issue #1304).
func (p PRWatchConfig) NotificationRateWindowDuration() time.Duration {
	return positiveDurationOrDefault(p.Advanced.NotificationRateWindow, 30*time.Minute)
}

// UntrustedAuthorPromptRate caps untrusted-author trust prompts per window. Default 5.
func (p PRWatchConfig) UntrustedAuthorPromptRate() int {
	if p.Advanced.UntrustedAuthorPromptRate <= 0 {
		return 5
	}

	return p.Advanced.UntrustedAuthorPromptRate
}

// UntrustedAuthorPromptWindowDuration is the trust-prompt rate window. Default 30m;
// an unset, unparseable, or non-positive value uses the default. This window bounds
// the security-sensitive rolling anti-flood cap on untrusted-author trust prompts
// (UntrustedAuthorPromptRate); a zero/negative value must not slip through, or it
// would prune every prior timestamp and disable the cap (issue #1304).
func (p PRWatchConfig) UntrustedAuthorPromptWindowDuration() time.Duration {
	return positiveDurationOrDefault(p.Advanced.UntrustedAuthorPromptWindow, 30*time.Minute)
}

// MaxPromptedAuthors bounds the persisted surfaced-authors set. Default 5000.
func (p PRWatchConfig) MaxPromptedAuthors() int {
	if p.Advanced.MaxPromptedAuthors <= 0 {
		return 5000
	}

	return p.Advanced.MaxPromptedAuthors
}

// KickCooldownDuration is the min interval between git-ref-triggered polls of one
// session. Default 3s.
func (p PRWatchConfig) KickCooldownDuration() time.Duration {
	return parseDurationOr(p.Advanced.KickCooldown, 3*time.Second)
}

// KickChannelSize is the buffered kick-channel capacity. Default 64, maximum
// 4096. Directly constructed configs above the maximum are defensively capped;
// loaded configs reject them during validation.
func (p PRWatchConfig) KickChannelSize() int {
	if p.Advanced.KickChannelSize <= 0 {
		return PRWatchKickChannelSizeDefault
	}

	if p.Advanced.KickChannelSize > PRWatchKickChannelSizeMax {
		return PRWatchKickChannelSizeMax
	}

	return p.Advanced.KickChannelSize
}

// KickedNoPRBackoffDuration is the short re-poll delay after a kicked no-PR miss.
// Default 20s.
func (p PRWatchConfig) KickedNoPRBackoffDuration() time.Duration {
	return parseDurationOr(p.Advanced.KickedNoPRBackoff, 20*time.Second)
}

// RefReconcileIntervalDuration is the git-ref watcher reconcile cadence. Default
// 2s; an unset, unparseable, or non-positive value uses the default (the ref
// watcher feeds this straight to time.NewTicker, which panics on a non-positive
// interval).
func (p PRWatchConfig) RefReconcileIntervalDuration() time.Duration {
	return positiveDurationOrDefault(p.Advanced.RefReconcileInterval, 2*time.Second)
}

// RefDebounceDuration coalesces a burst of ref writes into one kick. Default 750ms.
func (p PRWatchConfig) RefDebounceDuration() time.Duration {
	return parseDurationOr(p.Advanced.RefDebounce, 750*time.Millisecond)
}

// GHTimeoutDuration is the per-`gh`-command timeout. Default 5s.
func (p PRWatchConfig) GHTimeoutDuration() time.Duration {
	return parseDurationOr(p.Advanced.GHTimeout, 5*time.Second)
}

type RepoConfig struct {
	Path            string   `toml:"path"`
	AllowConcurrent bool     `toml:"allow_concurrent"`
	Singleton       bool     `toml:"singleton"`
	Includes        []string `toml:"includes"`
}

type StatusBar struct {
	Enabled  bool   `toml:"enabled"`
	Position string `toml:"position"`
}

// Messages is the [messages] block. It governs the message-log subsystem: the
// cleanup retention (MaxAge/MaxPerStream) plus the operational limits made
// configurable by issue #1249 — conversation paging bounds, the jail listing
// cap, the pub/sub subscriber buffer, and the SQLite busy/operation timeout.
//
// SubscriberBuffer and BusyTimeout are fixed at store-open time, so a change to
// either takes effect only on daemon restart. The conversation paging bounds
// and the jail cap are read per-request, so they apply on reload.
type Messages struct {
	// MaxAge is the message-retention window: messages older than this are swept
	// by the cleanup loop. An empty value or an explicit "0" is the documented
	// "retain forever" sentinel (no age-based cleanup). A non-empty value is
	// validated at load: an unparseable or negative duration is rejected so a typo
	// cannot silently turn a bounded-retention deployment into keep-forever
	// (issue #1321). Reloadable.
	MaxAge       string `toml:"max_age"`
	MaxPerStream int    `toml:"max_per_stream"`
	// ConversationPageSize is the page size applied when a msg_conversation
	// request supplies a non-positive limit. Values < 1 fall back to the default
	// (MessagesConversationPageSizeDefault). Reloadable.
	ConversationPageSize int `toml:"conversation_page_size"`
	// ConversationMaxLimit is the hard cap on how many messages a single
	// msg_conversation request may sort, bounding a local perf/DoS footgun. Values
	// < 1 fall back to the default (MessagesConversationMaxLimitDefault); a value
	// above MessagesConversationMaxLimitCeiling is rejected at load. Reloadable.
	ConversationMaxLimit int `toml:"conversation_max_limit"`
	// JailListLimit caps how many quarantined comments a jail listing returns
	// (newest first), so the query can't force an unbounded allocation. Values < 1
	// fall back to the default (MessagesJailListLimitDefault); a value above
	// MessagesJailListLimitCeiling is rejected at load. Reloadable.
	JailListLimit int `toml:"jail_list_limit"`
	// SubscriberBuffer is the per-subscriber pub/sub channel capacity. A slow
	// reader that fills its buffer drops further messages until it drains (the
	// stored log stays authoritative), so this is a load-tuning knob for
	// installations with bursty fan-out. Values < 1 fall back to the default
	// (MessagesSubscriberBufferDefault); a value above
	// MessagesSubscriberBufferCeiling is rejected at load. Restart-only.
	SubscriberBuffer int `toml:"subscriber_buffer"`
	// BusyTimeout is the SQLite busy_timeout for the messages database — how long
	// a contended operation waits for the lock before erroring. It is graith's
	// database operation deadline. Empty/unset uses the default
	// (MessagesBusyTimeoutDefault, 5s). An explicit value must parse and fall in
	// [SQLiteBusyTimeoutResolution, MessagesBusyTimeoutCeiling] (1ms–5m):
	// SQLite's busy_timeout has millisecond resolution, so a positive sub-1ms
	// value would collapse to busy_timeout(0) and disable lock waiting, and it —
	// along with any unparseable, non-positive, or above-ceiling value — is
	// rejected at load. Restart-only.
	BusyTimeout string `toml:"busy_timeout"`
}

// SQLiteBusyTimeoutResolution is the smallest busy_timeout SQLite can honour.
// The pragma takes a whole number of milliseconds, so any positive duration
// below 1ms would render as busy_timeout(0), which disables lock waiting
// entirely. Both the messages and todo busy timeouts are validated and clamped
// to at least this resolution (see #1322).
const SQLiteBusyTimeoutResolution = time.Millisecond

// Messages operational-limit defaults, mirroring the fixed literals that
// governed the message log before issue #1249 made them configurable.
const (
	MessagesConversationPageSizeDefault = 500
	MessagesConversationMaxLimitDefault = 2000
	MessagesJailListLimitDefault        = 2000
	MessagesSubscriberBufferDefault     = 64
	MessagesBusyTimeoutDefault          = 5 * time.Second
)

// Hard safety ceilings for the [messages] operational limits. Config may tune a
// value up to (but not past) its ceiling; Validate rejects anything above it so
// a typo can't request an absurd allocation, unbounded sort, or an effectively
// infinite lock wait.
const (
	MessagesConversationMaxLimitCeiling = 100_000
	MessagesJailListLimitCeiling        = 100_000
	MessagesSubscriberBufferCeiling     = 65_536
	MessagesBusyTimeoutCeiling          = 5 * time.Minute
)

// DefaultDeleteRetention is the soft-delete retention window used when
// [delete] retention is unset.
const DefaultDeleteRetention = 24 * time.Hour

// Purge-loop scheduling defaults, used when the matching [delete] key is unset.
// The window they sweep is measured in hours, so the cadence is deliberately
// coarse: purging a little late is harmless, and only the frozen ExpiresAt (not
// this timing) decides whether a session is recoverable.
const (
	// DefaultPurgeStartupDelay is how long after startup the first purge sweep
	// runs, catching windows that expired while the daemon was down without
	// racing the rest of daemon initialisation.
	DefaultPurgeStartupDelay = 30 * time.Second
	// DefaultPurgeInterval is how often the purge sweep runs after the first.
	DefaultPurgeInterval = 10 * time.Minute
)

// Delete configures the soft-delete behaviour of `gr delete`. When retention
// is a positive duration, `gr delete` marks a session deleted and keeps its
// worktree/state for the window; the daemon purges it after the window
// elapses. A retention of "0" disables soft delete: `gr delete` is then
// rejected (with a message pointing at `gr purge`), since delete must never
// destroy — `gr purge` remains the way to hard-delete immediately.
//
// PurgeStartupDelay and PurgeInterval tune ONLY the sweep cadence, never
// whether a session is recoverable: a session is purged only once its frozen
// ExpiresAt (DeletedAt + retention) has passed, so no timing value can turn
// soft delete into an immediate hard delete.
type Delete struct {
	Retention         string `toml:"retention"`
	PurgeStartupDelay string `toml:"purge_startup_delay"`
	PurgeInterval     string `toml:"purge_interval"`
}

// RetentionDuration resolves the configured soft-delete retention window. An
// unset value defaults to DefaultDeleteRetention (24h); "0" (or any zero
// duration) disables soft delete. An unparseable value falls back to the
// default so a typo never silently turns off recovery.
func (d Delete) RetentionDuration() time.Duration {
	if d.Retention == "" {
		return DefaultDeleteRetention
	}

	parsed, err := ParseDurationWithDays(d.Retention)
	if err != nil {
		return DefaultDeleteRetention
	}

	return parsed
}

// PurgeStartupDelayDuration resolves the delay before the first purge sweep.
// Unset, unparseable, or non-positive values fall back to the default so a typo
// never silently changes startup behaviour (Validate rejects a bad value at
// load; this is the runtime fail-safe).
func (d Delete) PurgeStartupDelayDuration() time.Duration {
	if d.PurgeStartupDelay == "" {
		return DefaultPurgeStartupDelay
	}

	parsed, err := ParseDurationWithDays(d.PurgeStartupDelay)
	if err != nil || parsed <= 0 {
		return DefaultPurgeStartupDelay
	}

	return parsed
}

// PurgeIntervalDuration resolves the steady-state interval between purge
// sweeps. Unset, unparseable, or non-positive values fall back to the default.
func (d Delete) PurgeIntervalDuration() time.Duration {
	if d.PurgeInterval == "" {
		return DefaultPurgeInterval
	}

	parsed, err := ParseDurationWithDays(d.PurgeInterval)
	if err != nil || parsed <= 0 {
		return DefaultPurgeInterval
	}

	return parsed
}

// DefaultGCOrphanMinAge is the minimum age an orphaned worktree/scratch
// directory must have before GC will remove it, used when [gc] orphan_min_age
// is unset. Directories are created early in a session's lifecycle (during
// StatusCreating, before the session is committed to state), so a young
// directory may belong to an in-flight create that GC would otherwise race and
// destroy — the floor is a safety margin, not a cosmetic delay.
const DefaultGCOrphanMinAge = 5 * time.Minute

// GCConfig is the [gc] block. It tunes orphan garbage collection — the sweep
// (via `gr gc`) that reclaims worktree and scratch directories left behind by
// sessions no longer in state.
type GCConfig struct {
	OrphanMinAge string `toml:"orphan_min_age"`
}

// OrphanMinAgeDuration resolves the orphan minimum age. Unset or unparseable
// falls back to the default; a negative value also falls back (a bad value must
// not widen GC to newly-created directories). "0" is honoured: an operator who
// explicitly opts out of the age floor gets immediate GC eligibility.
func (g GCConfig) OrphanMinAgeDuration() time.Duration {
	if g.OrphanMinAge == "" {
		return DefaultGCOrphanMinAge
	}

	parsed, err := ParseDurationWithDays(g.OrphanMinAge)
	if err != nil || parsed < 0 {
		return DefaultGCOrphanMinAge
	}

	return parsed
}

// MaxAgeDuration returns the message-retention window. An empty value or an
// explicit zero is the documented "retain forever" sentinel (returns 0, which
// runMessageCleanupFromConfig treats as no age-based cleanup). Load/reload
// validation rejects a non-empty unparseable or negative value; this accessor
// keeps a defensive fallback to 0 (retain forever) for directly-constructed
// configs so a garbage value can never turn into a negative window that would
// otherwise select a future cutoff and delete everything.
func (m Messages) MaxAgeDuration() time.Duration {
	if strings.TrimSpace(m.MaxAge) == "" {
		return 0
	}

	d, err := ParseDurationWithDays(m.MaxAge)
	if err != nil || d < 0 {
		return 0
	}

	return d
}

// ConversationMaxLimitOrDefault returns the hard cap on a single conversation
// sort. A non-positive value means "use the default".
func (m Messages) ConversationMaxLimitOrDefault() int {
	if m.ConversationMaxLimit < 1 {
		return MessagesConversationMaxLimitDefault
	}

	return m.ConversationMaxLimit
}

// ConversationPageSizeOrDefault returns the default conversation page size (used
// when a request supplies a non-positive limit). A non-positive configured value
// means "use the default"; the result is additionally clamped to the effective
// max limit so a misconfigured page size can never exceed the hard cap.
func (m Messages) ConversationPageSizeOrDefault() int {
	page := m.ConversationPageSize
	if page < 1 {
		page = MessagesConversationPageSizeDefault
	}

	if maxLimit := m.ConversationMaxLimitOrDefault(); page > maxLimit {
		page = maxLimit
	}

	return page
}

// ClampConversationLimit normalizes a client-supplied conversation limit: a
// non-positive limit becomes the configured page size, and any limit above the
// configured maximum is capped at it.
func (m Messages) ClampConversationLimit(limit int) int {
	if limit <= 0 {
		return m.ConversationPageSizeOrDefault()
	}

	if maxLimit := m.ConversationMaxLimitOrDefault(); limit > maxLimit {
		return maxLimit
	}

	return limit
}

// JailListLimitOrDefault returns the jail listing row cap. A non-positive value
// means "use the default".
func (m Messages) JailListLimitOrDefault() int {
	if m.JailListLimit < 1 {
		return MessagesJailListLimitDefault
	}

	return m.JailListLimit
}

// SubscriberBufferOrDefault returns the per-subscriber channel capacity. A
// non-positive value means "use the default".
func (m Messages) SubscriberBufferOrDefault() int {
	if m.SubscriberBuffer < 1 {
		return MessagesSubscriberBufferDefault
	}

	return m.SubscriberBuffer
}

// BusyTimeoutDuration returns the messages-database SQLite busy_timeout, or the
// default when unset, unparseable, or non-positive (a zero/negative timeout
// would make a contended write fail immediately instead of waiting).
func (m Messages) BusyTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(m.BusyTimeout, MessagesBusyTimeoutDefault)
}

// Emit-events modes for the task-list subsystem.
const (
	TodoEmitScenario = "scenario" // emit only for scenario-scoped lists (default)
	TodoEmitAll      = "all"      // emit for every scope
	TodoEmitOff      = "off"      // never emit
)

// DefaultTodoClaimLease is the default claim-lease window: an in-progress item
// whose owner has made no progress for this long is auto-reopened. 0 disables.
const DefaultTodoClaimLease = 30 * time.Minute

// TodoConfig is the [todo] block. It governs the first-class todo subsystem
// (issue #591): event emission on state change, the claim lease that reclaims
// stranded in-progress items, and the retention window that sweeps done items.
type TodoConfig struct {
	EmitEvents string `toml:"emit_events"` // "scenario" (default) | "all" | "off"
	ClaimLease string `toml:"claim_lease"` // Go duration; "" = 30m default; "0" disables
	Retention  string `toml:"retention"`   // Go duration; "" or "0" = keep done items forever
	// MaxTitle is the maximum todo title length in bytes. Values < 1 fall back to
	// the default (TodoMaxTitleDefault); a value above TodoMaxTitleCeiling — the
	// hard limit baked into the database CHECK constraint — is rejected at load.
	// Config may only tighten below the ceiling. Reloadable.
	MaxTitle int `toml:"max_title"`
	// MaxNote is the maximum todo note length in bytes. Values < 1 fall back to
	// the default (TodoMaxNoteDefault); a value above TodoMaxNoteCeiling — the
	// hard database CHECK ceiling — is rejected at load. Reloadable.
	MaxNote int `toml:"max_note"`
	// ListLimit caps how many items a single List/ListAll returns, so an in-scope
	// caller can't force an unbounded allocation or a long store-mutex hold. Values
	// < 1 fall back to the default (TodoListLimitDefault); a value above
	// TodoListLimitCeiling is rejected at load. Restart-only (fixed at store open).
	ListLimit int `toml:"list_limit"`
	// SweepInterval is how often the lease/retention sweep loop runs. Empty,
	// unparseable, or non-positive uses the default (TodoSweepIntervalDefault); a
	// zero cadence would busy-loop. Restart-only (the loop ticker is built once).
	SweepInterval string `toml:"sweep_interval"`
	// BusyTimeout is the SQLite busy_timeout for the todos database. The claim
	// contract ("loser gets zero rows") relies on a contended writer waiting rather
	// than erroring with SQLITE_BUSY, so this is load-bearing. Empty/unset uses the
	// default (TodoBusyTimeoutDefault, 5s). An explicit value must parse and fall
	// in [SQLiteBusyTimeoutResolution, TodoBusyTimeoutCeiling] (1ms–5m): SQLite's
	// busy_timeout has millisecond resolution, so a positive sub-1ms value would
	// collapse to busy_timeout(0) and disable the wait the claim contract depends
	// on, and it — along with any unparseable, non-positive, or above-ceiling
	// value — is rejected at load. Restart-only.
	BusyTimeout string `toml:"busy_timeout"`
}

// Task-list ([todo]) operational-limit defaults, mirroring the fixed literals
// that governed the store before issue #1249 made them configurable.
const (
	TodoMaxTitleDefault      = 500
	TodoMaxNoteDefault       = 2000
	TodoListLimitDefault     = 2000
	TodoSweepIntervalDefault = time.Minute
	TodoBusyTimeoutDefault   = 5 * time.Second
)

// Hard safety ceilings for the [todo] operational limits. TodoMaxTitleCeiling
// and TodoMaxNoteCeiling equal the database CHECK constraints baked into the
// schema at creation — config may tighten below them but never past them, so a
// configured limit can never exceed what the database will accept. The others
// bound allocation and lock-wait time.
const (
	TodoMaxTitleCeiling    = 500
	TodoMaxNoteCeiling     = 2000
	TodoListLimitCeiling   = 100_000
	TodoBusyTimeoutCeiling = 5 * time.Minute
)

// EmitMode resolves the emit-events mode, defaulting to "scenario".
func (t TodoConfig) EmitMode() string {
	switch t.EmitEvents {
	case TodoEmitAll, TodoEmitOff:
		return t.EmitEvents
	default:
		return TodoEmitScenario
	}
}

// ClaimLeaseDuration resolves the claim-lease window. Unset (or, as a fail-safe,
// unparseable — though Validate rejects that at startup) defaults to 30m; an
// explicit "0" disables the lease sweep.
func (t TodoConfig) ClaimLeaseDuration() time.Duration {
	if t.ClaimLease == "" {
		return DefaultTodoClaimLease
	}

	d, err := ParseDurationWithDays(t.ClaimLease)
	if err != nil {
		return DefaultTodoClaimLease
	}

	return d
}

// RetentionDuration resolves the done-item retention window. Unset or zero
// keeps done items indefinitely (returns 0).
func (t TodoConfig) RetentionDuration() time.Duration {
	if t.Retention == "" {
		return 0
	}

	d, _ := ParseDurationWithDays(t.Retention)

	return d
}

// MaxTitleOrDefault returns the maximum title length. A non-positive value means
// "use the default".
func (t TodoConfig) MaxTitleOrDefault() int {
	if t.MaxTitle < 1 {
		return TodoMaxTitleDefault
	}

	return t.MaxTitle
}

// MaxNoteOrDefault returns the maximum note length. A non-positive value means
// "use the default".
func (t TodoConfig) MaxNoteOrDefault() int {
	if t.MaxNote < 1 {
		return TodoMaxNoteDefault
	}

	return t.MaxNote
}

// ListLimitOrDefault returns the List/ListAll row cap. A non-positive value
// means "use the default".
func (t TodoConfig) ListLimitOrDefault() int {
	if t.ListLimit < 1 {
		return TodoListLimitDefault
	}

	return t.ListLimit
}

// SweepIntervalDuration returns the lease/retention sweep cadence, or the
// default when unset, unparseable, or non-positive (a zero cadence would
// busy-loop the sweep timer).
func (t TodoConfig) SweepIntervalDuration() time.Duration {
	return positiveDurationOrDefault(t.SweepInterval, TodoSweepIntervalDefault)
}

// BusyTimeoutDuration returns the todos-database SQLite busy_timeout, or the
// default when unset, unparseable, or non-positive (a zero/negative timeout
// would break the claim contract by failing a contended writer immediately).
func (t TodoConfig) BusyTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(t.BusyTimeout, TodoBusyTimeoutDefault)
}

func ParseDurationWithDays(s string) (time.Duration, error) {
	var total time.Duration

	// Trim once here — the shared parser is the single normalization point, so a
	// whitespace-padded value such as "12h " parses identically wherever it is
	// read. Without this, validation (which pre-trims) accepts the value while a
	// direct accessor parses the untrimmed string, fails, and silently falls back
	// to its zero/default (e.g. messages.max_age → 0 = retain forever) (#1321).
	s = strings.TrimSpace(s)

	if i := strings.Index(s, "d"); i > 0 {
		var days int
		if _, err := fmt.Sscanf(s[:i+1], "%dd", &days); err == nil {
			total = time.Duration(days) * 24 * time.Hour
			s = s[i+1:]
		}
	}

	if s != "" {
		d, err := time.ParseDuration(s)
		if err != nil {
			return 0, fmt.Errorf("invalid duration: %w", err)
		}

		total += d
	}

	if total < 0 {
		return 0, errors.New("negative duration not allowed")
	}

	return total, nil
}

type Keybindings struct {
	Prefix              string `toml:"prefix"`
	NewSession          string `toml:"new_session"`
	ForkSession         string `toml:"fork_session"`
	DeleteSession       string `toml:"delete_session"`
	Detach              string `toml:"detach"`
	SessionNavigator    string `toml:"session_navigator"`
	NextSession         string `toml:"next_session"`
	PrevSession         string `toml:"prev_session"`
	LastSession         string `toml:"last_session"`
	ResumeSession       string `toml:"resume_session"`
	RenameSession       string `toml:"rename_session"`
	Search              string `toml:"search"`
	ScrollMode          string `toml:"scroll_mode"`
	Shell               string `toml:"shell"`
	OrchestratorSession string `toml:"orchestrator_session"`
	// Prefix-action commands issued from an attached session (prefix key then
	// one of these). Previously hard-coded as m/r (issue #1233).
	Messages       string `toml:"messages"`
	RestartSession string `toml:"restart_session"`
	// TUI holds the keys used inside the full-screen terminal TUIs (message
	// viewer and scroll pager). See #1233.
	TUI TUIKeybindings `toml:"tui"`
}

const DefaultPrefixByte byte = 0x02

type keybindingField struct {
	name  string
	value func(Keybindings) string
}

var passthroughKeybindingActionOrder = []keybindingField{
	{"detach", func(k Keybindings) string { return k.Detach }},
	{"session_navigator", func(k Keybindings) string { return k.SessionNavigator }},
	{"messages", func(k Keybindings) string { return k.Messages }},
	{"shell", func(k Keybindings) string { return k.Shell }},
	{"next_session", func(k Keybindings) string { return k.NextSession }},
	{"prev_session", func(k Keybindings) string { return k.PrevSession }},
	{"restart_session", func(k Keybindings) string { return k.RestartSession }},
	{"last_session", func(k Keybindings) string { return k.LastSession }},
	{"new_session", func(k Keybindings) string { return k.NewSession }},
	{"fork_session", func(k Keybindings) string { return k.ForkSession }},
	{"orchestrator_session", func(k Keybindings) string { return k.OrchestratorSession }},
	{"rename_session", func(k Keybindings) string { return k.RenameSession }},
	{"scroll_mode", func(k Keybindings) string { return k.ScrollMode }},
}

var sessionNavigatorKeybindingFields = []keybindingField{
	{"delete_session", func(k Keybindings) string { return k.DeleteSession }},
	{"resume_session", func(k Keybindings) string { return k.ResumeSession }},
	{"search", func(k Keybindings) string { return k.Search }},
}

var tuiKeybindingFields = []keybindingField{
	{"up", func(k Keybindings) string { return k.TUI.Up }},
	{"down", func(k Keybindings) string { return k.TUI.Down }},
	{"page_up", func(k Keybindings) string { return k.TUI.PageUp }},
	{"page_down", func(k Keybindings) string { return k.TUI.PageDown }},
	{"top", func(k Keybindings) string { return k.TUI.Top }},
	{"bottom", func(k Keybindings) string { return k.TUI.Bottom }},
	{"cancel", func(k Keybindings) string { return k.TUI.Cancel }},
	{"message_pin", func(k Keybindings) string { return k.TUI.MessagePin }},
	{"message_expand_all", func(k Keybindings) string { return k.TUI.MessageExpandAll }},
	{"message_collapse_all", func(k Keybindings) string { return k.TUI.MessageCollapseAll }},
	{"message_next_conversation", func(k Keybindings) string { return k.TUI.MessageNextConv }},
	{"message_prev_conversation", func(k Keybindings) string { return k.TUI.MessagePrevConv }},
	{"message_topics", func(k Keybindings) string { return k.TUI.MessageTopics }},
	{"message_direct", func(k Keybindings) string { return k.TUI.MessageDirect }},
}

var supportedTUIKeyNames = map[string]struct{}{
	"space":     {},
	"enter":     {},
	"esc":       {},
	"up":        {},
	"down":      {},
	"left":      {},
	"right":     {},
	"pgup":      {},
	"pgdown":    {},
	"home":      {},
	"end":       {},
	"tab":       {},
	"shift+tab": {},
	"backspace": {},
	"delete":    {},
	"insert":    {},
}

// PassthroughKeybindingActionOrder returns the prefix-command action names in
// the exact order used by the passthrough runtime. Earlier actions win when a
// user configures duplicate keys.
func PassthroughKeybindingActionOrder() []string {
	out := make([]string, len(passthroughKeybindingActionOrder))
	for i, action := range passthroughKeybindingActionOrder {
		out[i] = action.name
	}

	return out
}

func ParseKeybindingPrefixByte(value string) (byte, error) {
	if b, ok := parseCtrlLetter(strings.TrimSpace(value)); ok {
		return b, nil
	}

	if len(value) == 1 && isPrintableASCII(value[0]) {
		return value[0], nil
	}

	return 0, errors.New("must be ctrl+a through ctrl+z, or exactly one printable ASCII byte")
}

func ParseKeybindingActionByte(value string) (byte, error) {
	if len(value) != 1 {
		return 0, errors.New("must be exactly one printable ASCII byte")
	}

	if !isPrintableASCII(value[0]) {
		return 0, errors.New("must be exactly one printable ASCII byte")
	}

	return value[0], nil
}

func NormalizeTUIKeyName(value string) string {
	if value == " " {
		return "space"
	}

	if len(value) > 1 {
		return strings.ToLower(value)
	}

	return value
}

func ValidateTUIKeyName(value string) error {
	value = NormalizeTUIKeyName(value)
	if value == "" || strings.TrimSpace(value) != value || strings.ContainsAny(value, " \t\r\n") {
		return errors.New("must be one supported Bubble Tea key name, without surrounding whitespace")
	}

	if len(value) == 1 && isPrintableASCII(value[0]) {
		return nil
	}

	if _, ok := supportedTUIKeyNames[value]; ok {
		return nil
	}

	if _, ok := parseCtrlLetter(value); ok {
		return nil
	}

	if strings.HasPrefix(value, "f") {
		n, err := strconv.Atoi(strings.TrimPrefix(value, "f"))
		if err == nil && n >= 1 && n <= 12 {
			return nil
		}
	}

	return errors.New("must be a supported Bubble Tea key name (single printable ASCII key, space, enter, esc, arrows, pgup/pgdown, home/end, tab/shift+tab, f1..f12, or ctrl+a through ctrl+z)")
}

func parseCtrlLetter(value string) (byte, bool) {
	value = strings.ToLower(value)
	if strings.HasPrefix(value, "ctrl+") && len(value) == len("ctrl+a") {
		ch := value[len("ctrl+"):]
		if ch[0] >= 'a' && ch[0] <= 'z' {
			return ch[0] - 'a' + 1, true
		}
	}

	return 0, false
}

func isPrintableASCII(b byte) bool {
	return b >= 0x20 && b < 0x7f
}

func keybindingLabel(b byte) string {
	if b == ' ' {
		return "space"
	}

	if isPrintableASCII(b) {
		return string(b)
	}

	return fmt.Sprintf("0x%02x", b)
}

func (k Keybindings) Validate() error {
	var errs []error

	// Programmatic Config values in tests may leave Keybindings at zero. Real
	// config loads start from Default(), so user-provided partial tables are
	// validated after defaults have filled every action field.
	if k == (Keybindings{}) {
		return nil
	}

	if _, err := ParseKeybindingPrefixByte(k.Prefix); err != nil {
		errs = append(errs, fmt.Errorf("keybindings.prefix %q: %w", k.Prefix, err))
	}

	for _, field := range passthroughKeybindingActionOrder {
		if _, err := ParseKeybindingActionByte(field.value(k)); err != nil {
			errs = append(errs, fmt.Errorf("keybindings.%s %q: %w", field.name, field.value(k), err))
		}
	}

	for _, field := range sessionNavigatorKeybindingFields {
		if err := ValidateTUIKeyName(field.value(k)); err != nil {
			errs = append(errs, fmt.Errorf("keybindings.%s %q: %w", field.name, field.value(k), err))
		}
	}

	for _, field := range tuiKeybindingFields {
		for _, key := range strings.Fields(field.value(k)) {
			if err := ValidateTUIKeyName(key); err != nil {
				errs = append(errs, fmt.Errorf("keybindings.tui.%s %q: %w", field.name, key, err))
			}
		}
	}

	return errors.Join(errs...)
}

// Conflicts reports keybinding collisions among the prefix-action commands —
// the keys pressed after the prefix while attached to a session. Two commands
// bound to the same key mean only the first (in the passthrough switch order)
// ever fires, so the config is almost certainly a mistake. Navigator/TUI keys
// operate in separate modes and may legitimately reuse a prefix-command key, so
// they are not compared here. Each returned string names one collision; an empty
// slice means no conflicts. The result feeds a warning, not an error, so a
// misconfiguration is surfaced without refusing to start (issue #1233).
func (k Keybindings) Conflicts() []string {
	var conflicts []string

	prefix, prefixErr := ParseKeybindingPrefixByte(k.Prefix)
	seen := map[byte]string{}

	for _, action := range passthroughKeybindingActionOrder {
		b, err := ParseKeybindingActionByte(action.value(k))
		if err != nil {
			continue
		}

		label := keybindingLabel(b)
		if prefixErr == nil && b == prefix {
			conflicts = append(conflicts, fmt.Sprintf(
				"keybinding %q is both the prefix and %s; pressing the prefix twice sends a literal prefix byte, so %s is unreachable",
				label, action.name, action.name))
		}

		if winner, ok := seen[b]; ok {
			conflicts = append(conflicts, fmt.Sprintf(
				"keybinding %q is bound to both %s and %s; %s wins because passthrough handles prefix commands in runtime order",
				label, winner, action.name, winner))

			continue
		}

		seen[b] = action.name
	}

	conflicts = append(conflicts, k.sessionNavigatorConflicts()...)

	return conflicts
}

func (k Keybindings) sessionNavigatorConflicts() []string {
	var conflicts []string

	seen := map[string]string{}
	add := func(action, value string) {
		key := NormalizeTUIKeyName(value)
		if err := ValidateTUIKeyName(key); err != nil {
			return
		}

		if winner, ok := seen[key]; ok {
			if winner != action {
				conflicts = append(conflicts, fmt.Sprintf(
					"Session Navigator key %q is bound to both %s and %s; %s wins in Navigator list mode",
					key, winner, action, winner))
			}

			return
		}

		seen[key] = action
	}

	for _, key := range strings.Fields(k.TUI.Cancel) {
		add("tui.cancel", key)
	}

	add("navigator view previous", "h")
	add("navigator view previous", "left")
	add("navigator view next", "l")
	add("navigator view next", "right")
	add("navigator attach/restore", "enter")
	add("delete_session", k.DeleteSession)
	add("navigator restart session", "r")
	add("resume_session", k.ResumeSession)
	add("search", k.Search)
	add("navigator stop", "S")
	add("navigator star", "s")
	add("navigator fold", "space")
	add("navigator fold all", "C")
	add("navigator move down", "j")
	add("navigator move down", "down")
	add("navigator move up", "k")
	add("navigator move up", "up")
	add("navigator next group", "tab")

	return conflicts
}

// TUIKeybindings configures the keys used inside terminal TUIs.
// Every value is a space-separated list of bubbletea key names (single letters,
// "up", "down", "enter", "esc", "pgup", "ctrl+d", ...); pressing any listed key
// triggers the action. Empty fields fall back to the built-in defaults, so a
// partial [keybindings.tui] table only overrides the keys it names.
type TUIKeybindings struct {
	// Shared navigation, applied across TUIs.
	Up       string `toml:"up"`
	Down     string `toml:"down"`
	PageUp   string `toml:"page_up"`
	PageDown string `toml:"page_down"`
	Top      string `toml:"top"`
	Bottom   string `toml:"bottom"`
	Cancel   string `toml:"cancel"`
	// Message viewer actions.
	MessagePin         string `toml:"message_pin"`
	MessageExpandAll   string `toml:"message_expand_all"`
	MessageCollapseAll string `toml:"message_collapse_all"`
	MessageNextConv    string `toml:"message_next_conversation"`
	MessagePrevConv    string `toml:"message_prev_conversation"`
	MessageTopics      string `toml:"message_topics"`
	MessageDirect      string `toml:"message_direct"`
}

type Notifications struct {
	Enabled   bool   `toml:"enabled"`
	OnStopped bool   `toml:"on_stopped"`
	Command   string `toml:"command"`
	// Backend selects how proactive `gr notify` push notifications are delivered:
	// "macos" (GraithNotifier.app; the default when unset) or
	// "command" (run [notifications] command with GRAITH_NOTIFY_* env vars). Other
	// backends (ntfy/pushover/slack) are planned follow-ups and rejected for now.
	Backend string `toml:"backend"`
	// MaxPerHour rate-limits low/normal push notifications over a rolling hour so a
	// misbehaving trigger can't storm the user. <=0 uses DefaultNotifyMaxPerHour.
	// High-priority notifications bypass this limit.
	MaxPerHour int `toml:"max_per_hour"`
	// QuietHoursStart / QuietHoursEnd define a daily window ("HH:MM", 24-hour) in
	// which low/normal push notifications are suppressed. The window may wrap past
	// midnight (start > end, e.g. 22:00-07:00). Both must be set to take effect.
	// High-priority notifications bypass quiet hours.
	QuietHoursStart string `toml:"quiet_hours_start"`
	QuietHoursEnd   string `toml:"quiet_hours_end"`
	// Timing carries the low-level coalescing, dispatch, and PTY-injection
	// timing knobs under [notifications.timing]. Every field is optional and
	// resolves to its documented default through the NotificationTiming accessors,
	// so leaving the table out preserves the historical behaviour (issue #1245).
	Timing NotificationTiming `toml:"timing"`
}

// NotificationTiming gathers the notification timing policy that was previously
// spread as fixed constants across the daemon's push (pushnotify.go) and
// inbox-notification (notify.go) paths (issue #1245). Every field is optional:
// an empty or unparseable value falls back to the matching default constant,
// preserving the historical behaviour.
type NotificationTiming struct {
	// CoalesceWindow is how long an identical (title+message+priority) push
	// notification is dropped as a duplicate, coalescing rapid-fire events. Empty
	// uses the default (NotifyCoalesceWindowDefault); "0" disables coalescing.
	CoalesceWindow string `toml:"coalesce_window"`
	// DispatchTimeout bounds a single backend dispatch (notifier app / command) so
	// a hung helper can't block the caller. Empty or non-positive uses
	// the default (NotifyDispatchTimeoutDefault).
	DispatchTimeout string `toml:"dispatch_timeout"`
	// InboxIdleTimeout is how long an attached session's PTY must be free of user
	// input before an inbox notification or `gr type` input is injected, so it
	// doesn't land mid-type. Empty or non-positive uses the default
	// (NotifyInboxIdleTimeoutDefault).
	InboxIdleTimeout string `toml:"inbox_idle_timeout"`
	// InboxMaxWait caps the total wait for user idle before an inbox notification
	// or `gr type` input is injected regardless. Empty or non-positive uses the
	// default (NotifyInboxMaxWaitDefault).
	InboxMaxWait string `toml:"inbox_max_wait"`
	// InboxCooldown is the minimum interval between unread-inbox notifications to
	// one session, throttling repeat nudges. Empty uses the default
	// (NotifyInboxCooldownDefault); "0" disables the cooldown.
	InboxCooldown string `toml:"inbox_cooldown"`
	// InboxDetachedDelay is the settle delay before notifying a session with no
	// attached client (no user-idle signal to wait on). Empty uses the default
	// (NotifyInboxDetachedDelayDefault); "0" notifies immediately.
	InboxDetachedDelay string `toml:"inbox_detached_delay"`
}

// Notification timing defaults. Each mirrors the fixed constant that governed the
// behaviour before issue #1245 made the policy configurable.
const (
	NotifyCoalesceWindowDefault     = 30 * time.Second
	NotifyDispatchTimeoutDefault    = 15 * time.Second
	NotifyInboxIdleTimeoutDefault   = 10 * time.Second
	NotifyInboxMaxWaitDefault       = 2 * time.Minute
	NotifyInboxCooldownDefault      = 30 * time.Second
	NotifyInboxDetachedDelayDefault = 5 * time.Second
)

// CoalesceWindowDuration returns the push-notification coalescing window, or the
// default when unset or unparseable. A "0" disables coalescing.
func (t NotificationTiming) CoalesceWindowDuration() time.Duration {
	return durationOrDefault(t.CoalesceWindow, NotifyCoalesceWindowDefault)
}

// DispatchTimeoutDuration returns the per-backend dispatch timeout, or the
// default when unset, unparseable, or non-positive (a zero timeout would fail
// every dispatch instantly).
func (t NotificationTiming) DispatchTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(t.DispatchTimeout, NotifyDispatchTimeoutDefault)
}

// InboxIdleTimeoutDuration returns the user-idle wait before an inbox
// notification or `gr type` input is injected, or the default when unset,
// unparseable, or non-positive.
func (t NotificationTiming) InboxIdleTimeoutDuration() time.Duration {
	return positiveDurationOrDefault(t.InboxIdleTimeout, NotifyInboxIdleTimeoutDefault)
}

// InboxMaxWaitDuration returns the cap on the shared inbox-notification and
// `gr type` user-idle wait, or the default when unset, unparseable, or
// non-positive.
func (t NotificationTiming) InboxMaxWaitDuration() time.Duration {
	return positiveDurationOrDefault(t.InboxMaxWait, NotifyInboxMaxWaitDefault)
}

// InboxCooldownDuration returns the minimum interval between unread-inbox
// notifications to one session, or the default when unset or unparseable. A "0"
// disables the cooldown.
func (t NotificationTiming) InboxCooldownDuration() time.Duration {
	return durationOrDefault(t.InboxCooldown, NotifyInboxCooldownDefault)
}

// InboxDetachedDelayDuration returns the settle delay before notifying a
// detached session, or the default when unset or unparseable. A "0" notifies
// immediately.
func (t NotificationTiming) InboxDetachedDelayDuration() time.Duration {
	return durationOrDefault(t.InboxDetachedDelay, NotifyInboxDetachedDelayDefault)
}

// Notification priority levels for `gr notify`.
const (
	NotifyPriorityLow    = "low"
	NotifyPriorityNormal = "normal"
	NotifyPriorityHigh   = "high"
)

// DefaultNotifyMaxPerHour is the rolling-hour cap on low/normal push
// notifications used when [notifications] max_per_hour is unset.
const DefaultNotifyMaxPerHour = 12

// NotifyBackendName returns the effective push-notification backend, defaulting
// to "macos" when unset.
func (n Notifications) NotifyBackendName() string {
	if strings.TrimSpace(n.Backend) == "" {
		return "macos"
	}

	return strings.TrimSpace(n.Backend)
}

// MaxPerHourValue returns the effective rolling-hour push-notification cap,
// defaulting to DefaultNotifyMaxPerHour when unset (<=0).
func (n Notifications) MaxPerHourValue() int {
	if n.MaxPerHour <= 0 {
		return DefaultNotifyMaxPerHour
	}

	return n.MaxPerHour
}

// NormalizeNotifyPriority resolves a user-supplied priority to a canonical
// level, defaulting an empty value to "normal". It reports ok=false for an
// unrecognised value so callers can reject it.
func NormalizeNotifyPriority(p string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "", NotifyPriorityNormal:
		return NotifyPriorityNormal, true
	case NotifyPriorityLow:
		return NotifyPriorityLow, true
	case NotifyPriorityHigh:
		return NotifyPriorityHigh, true
	default:
		return "", false
	}
}

// QuietHoursConfigured reports whether a quiet-hours window is fully set.
func (n Notifications) QuietHoursConfigured() bool {
	return strings.TrimSpace(n.QuietHoursStart) != "" && strings.TrimSpace(n.QuietHoursEnd) != ""
}

// parseClock parses a 24-hour "H:MM"/"HH:MM" time into minutes-since-midnight.
// It requires exactly two colon-separated all-digit fields with no trailing
// content, so "22:00:59", "09:00abc" and "7:5 " are rejected (fmt.Sscanf would
// have silently accepted a prefix and ignored the rest). Non-zero-padded hours
// (e.g. "9:00") are allowed for convenience.
func parseClock(s string) (int, bool) {
	s = strings.TrimSpace(s)

	hh, mm, ok := strings.Cut(s, ":")
	if !ok {
		return 0, false
	}

	h, err := strconv.Atoi(hh)
	if err != nil {
		return 0, false
	}

	m, err := strconv.Atoi(mm)
	if err != nil {
		return 0, false
	}

	if h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}

	return h*60 + m, true
}

// InQuietHours reports whether the local time t falls within the configured
// quiet-hours window. It supports a window that wraps past midnight (start >
// end). An unset or unparseable window returns false (fail-open: a typo mutes
// nothing rather than everything — Validate rejects a malformed window at load).
func (n Notifications) InQuietHours(t time.Time) bool {
	if !n.QuietHoursConfigured() {
		return false
	}

	start, ok1 := parseClock(n.QuietHoursStart)
	end, ok2 := parseClock(n.QuietHoursEnd)

	if !ok1 || !ok2 {
		return false
	}

	cur := t.Hour()*60 + t.Minute()

	if start == end {
		// Degenerate zero-length window: never quiet.
		return false
	}

	if start < end {
		return cur >= start && cur < end
	}

	// Wrap-around window (e.g. 22:00-07:00): quiet if before end OR at/after start.
	return cur >= start || cur < end
}

// knownNotifyBackend reports whether name is an implemented push backend.
func knownNotifyBackend(name string) bool {
	switch name {
	case "macos", "command":
		return true
	default:
		return false
	}
}

// Validate checks the [notifications] block for static errors: an unknown push
// backend, a malformed quiet-hours window, or a "command" backend with no
// command set. It fails closed so a typo surfaces at config-load rather than as
// a silent no-op notification.
func (n Notifications) Validate() error {
	backend := n.NotifyBackendName()
	if !knownNotifyBackend(backend) {
		return fmt.Errorf("[notifications] backend %q is not supported (want \"macos\" or \"command\"; ntfy/pushover/slack are not yet implemented)", backend)
	}

	if backend == "command" && strings.TrimSpace(n.Command) == "" {
		return errors.New("[notifications] backend=\"command\" requires a non-empty command")
	}

	if strings.TrimSpace(n.QuietHoursStart) != "" || strings.TrimSpace(n.QuietHoursEnd) != "" {
		if !n.QuietHoursConfigured() {
			return errors.New("[notifications] quiet_hours_start and quiet_hours_end must both be set")
		}

		if _, ok := parseClock(n.QuietHoursStart); !ok {
			return fmt.Errorf("[notifications] quiet_hours_start %q is invalid (want \"HH:MM\", 24-hour)", n.QuietHoursStart)
		}

		if _, ok := parseClock(n.QuietHoursEnd); !ok {
			return fmt.Errorf("[notifications] quiet_hours_end %q is invalid (want \"HH:MM\", 24-hour)", n.QuietHoursEnd)
		}
	}

	return nil
}

type StatusConfig struct {
	TTL string `toml:"ttl"`
}

func (s StatusConfig) TTLDuration() time.Duration {
	if s.TTL == "" {
		return 5 * time.Minute
	}

	d, err := ParseDurationWithDays(s.TTL)
	if err != nil {
		return 5 * time.Minute
	}

	return d
}

const AgentInfoCacheTTLDefault = time.Hour

// AgentInfoConfig is the daemon-wide provider-info policy. Results are cached
// only in daemon memory, so a daemon restart intentionally starts with an empty
// agent-info cache.
type AgentInfoConfig struct {
	// CacheTTL controls how long a successful `gr agent info` result remains
	// fresh. Empty uses AgentInfoCacheTTLDefault. "0" disables caching.
	CacheTTL string `toml:"cache_ttl"`
}

// CacheTTLDuration returns the configured provider-info cache TTL. Empty uses
// the default; an explicit zero disables caching. Invalid values fall back to
// the default here, while Validate rejects them during config load/reload.
func (a AgentInfoConfig) CacheTTLDuration() time.Duration {
	if strings.TrimSpace(a.CacheTTL) == "" {
		return AgentInfoCacheTTLDefault
	}

	d, err := ParseDurationWithDays(a.CacheTTL)
	if err != nil {
		return AgentInfoCacheTTLDefault
	}

	return d
}

type Agent struct {
	Command string `json:"command" toml:"command"`
	// DefaultModel is the model used when a session does not supply --model. It
	// becomes TemplateVars.Model, so each agent's configured option_args (or
	// another {model} template) owns the agent-native flag syntax. An explicit
	// --model always takes precedence. Keeping this value separate from Args
	// prevents a configured default and a per-session override from emitting two
	// model flags.
	DefaultModel string `json:"default_model,omitempty" toml:"default_model"`
	// RequireExplicitModel rejects a new session unless its creation input
	// supplies a model. DefaultModel remains an intentional fallback and does
	// not satisfy this policy. A pointer preserves the distinction between an
	// unset value and an explicit false override when agent configuration is
	// merged with bundled defaults.
	RequireExplicitModel *bool             `json:"require_explicit_model,omitempty" toml:"require_explicit_model"`
	Args                 []string          `json:"args,omitempty"                   toml:"args"`
	ResumeArgs           []string          `json:"resume_args,omitempty"            toml:"resume_args"`
	ForkArgs             []string          `json:"fork_args,omitempty"              toml:"fork_args"`
	Env                  map[string]string `json:"env,omitempty"                    toml:"env"`
	IdleTimeout          string            `json:"idle_timeout,omitempty"           toml:"idle_timeout"`
	InjectPrompt         *bool             `json:"inject_prompt,omitempty"          toml:"inject_prompt"`
	// PromptInjection selects HOW graith delivers its operating prompt to this
	// agent (append_system_prompt / cursor_rules / developer_instructions /
	// none). It is distinct from InjectPrompt, which is the on/off switch. An
	// empty value falls back to name-based detection so the built-in claude,
	// cursor, and codex agents work without explicit config; a custom agent
	// must set this to receive a prompt at all. Validated in Config.Validate.
	// See issue #1232.
	PromptInjection   string        `json:"prompt_injection,omitempty"    toml:"prompt_injection"`
	PreTrustWorkspace *bool         `json:"pre_trust_workspace,omitempty" toml:"pre_trust_workspace"`
	Sandbox           SandboxConfig `json:"sandbox"                       toml:"sandbox"`
	ValidateModel     string        `json:"validate_model,omitempty"      toml:"validate_model"`
	// InterruptCount is how many times the interrupt byte (Ctrl-C, 0x03) is sent
	// to interrupt this agent, and InterruptDelayMs is the pause in milliseconds
	// between successive sends. Some agent TUIs ignore a single Ctrl-C and need
	// two rapid presses to actually interrupt (Claude's TUI wants ~200ms apart),
	// so both are configurable per agent. Unset means the built-in defaults
	// (count 1, delay 0). See issue #620.
	InterruptCount   *int `json:"interrupt_count,omitempty"    toml:"interrupt_count"`
	InterruptDelayMs *int `json:"interrupt_delay_ms,omitempty" toml:"interrupt_delay_ms"`
	// HeadlessCapable marks an agent as supporting headless stream-json mode
	// (issue #1075). Unset means not capable — only agents explicitly flagged
	// (Claude Code in v1) may run headless, so a --headless request against an
	// unsupported agent fails closed rather than silently downgrading.
	HeadlessCapable *bool `json:"headless_capable,omitempty" toml:"headless_capable"`
	// AddDirArgs is the flag template graith uses to grant the agent access to an
	// additional directory — each included repo's co-located worktree. It is
	// expanded once per directory with {dir} bound to that path (see
	// AddDirArgsFor). An empty AddDirArgs means the agent's CLI has no such flag,
	// so its included worktrees are exposed only via the GRAITH_INCLUDE_*_PATH env
	// vars; this replaces the former hard-coded agentSupportsAddDir allowlist so a
	// custom agent can opt in from config alone (issue #1236). Built-in
	// claude/codex/cursor set ["--add-dir", "{dir}"].
	AddDirArgs []string `json:"add_dir_args,omitempty" toml:"add_dir_args"`
	// NonInteractiveArgs is an optional argv prefix for disabling the agent's
	// native permission prompts. Nil or empty leaves the agent's native behavior
	// unchanged; Graith does not participate in those prompts. Bundled agents set
	// this for unattended operation, and users may clear it for manual approval.
	NonInteractiveArgs []string `json:"non_interactive_args" toml:"non_interactive_args"`
	// HeadlessArgs is the argv prefix graith prepends when launching this agent in
	// headless stream-json mode (issue #1075); the agent's own template-expanded
	// args follow it. Only consulted for a headless session. Moving it here (from
	// the former hard-coded headlessArgs) lets a custom headless_capable agent
	// define its own control-channel flags (issue #1236). Built-in claude sets the
	// `-p --output-format stream-json …` flags.
	HeadlessArgs []string `json:"headless_args,omitempty" toml:"headless_args"`
	// Input overrides the global [input] gesture policy for this agent. Only the
	// semantic gesture/action mapping is configurable; graith never accepts raw
	// terminal escape-code bindings from config.
	Input AgentInputConfig `json:"input,omitempty" toml:"input"`
	// OptionArgs are conditional argv groups appended after the base args on every
	// launch (create/resume/fork). Each group's Args are template-expanded and
	// appended only when its When template variable resolves non-empty, so an
	// unset option leaves the agent's own default untouched — e.g. codex's
	// ["--model", "{model}"] gated on `when = "model"`. This moves the formerly
	// hard-coded codex adapter (model / profile / reasoning-effort / service-tier
	// / search flags) into config so custom agents can define their own
	// conditional flags (issue #1236).
	OptionArgs []AgentOptionArg `json:"option_args,omitempty" toml:"option_args"`
	// Info maps provider-neutral info keys to agent-native commands. Graith runs
	// these as `<command> <info[key].args...>` in a daemon-owned provider context
	// with the agent's sandbox settings, so callers do not need the provider CLI on
	// their own PATH. The TOML parser accepts both the legacy argv array and the
	// richer table form with args/format/cache_ttl.
	Info AgentInfoCommands `json:"info,omitempty" toml:"info"`
}

// ModelFor returns the session's effective model. A caller-provided value wins
// over the agent default so the same config works for every agent adapter.
func (a Agent) ModelFor(requested string) string {
	if requested != "" {
		return requested
	}

	return a.DefaultModel
}

// SupportsModelOption reports whether the agent has an option_args template for
// passing a session model to the provider.
func (a Agent) SupportsModelOption(vars TemplateVars) bool {
	lookup := vars.toMap()

	for _, option := range a.OptionArgs {
		if !option.enabled(lookup) {
			continue
		}

		for _, arg := range option.Args {
			if strings.Contains(arg, "{model}") {
				return true
			}
		}
	}

	return false
}

// RequiresExplicitModel reports whether new sessions must supply a model in
// their creation input. It deliberately does not consider DefaultModel.
func (a Agent) RequiresExplicitModel() bool {
	return a.RequireExplicitModel != nil && *a.RequireExplicitModel
}

func (o AgentOptionArg) enabled(lookup map[string]string) bool {
	return o.When == "" || lookup[o.When] != ""
}

// AgentOptionArg is one conditional argv group for an agent (see Agent.OptionArgs).
type AgentOptionArg struct {
	// When names the template variable that gates this group: the args are
	// emitted only when the variable resolves to a non-empty value ("true" for a
	// boolean such as web_search). An empty When emits the group unconditionally.
	When string `json:"when,omitempty" toml:"when"`
	// Args are the argv templates emitted when the gate passes. They are expanded
	// with the same TemplateVars as the base args plus the option variables.
	Args []string `json:"args" toml:"args"`
}

const (
	AgentInfoFormatRaw          = "raw"
	AgentInfoFormatLines        = "lines"
	AgentInfoFormatModelList    = "model_list"
	AgentInfoFormatCodexCatalog = "codex_model_catalog"
)

// AgentInfoCommand is one configured provider-info command. The legacy TOML
// form `version = ["--version"]` decodes as Args only; the table form supports
// `args`, `format`, and an optional per-key cache_ttl override.
type AgentInfoCommand struct {
	Args     []string `json:"args"                toml:"args"`
	Format   string   `json:"format,omitempty"    toml:"format"`
	CacheTTL string   `json:"cache_ttl,omitempty" toml:"cache_ttl"`
}

func (c AgentInfoCommand) FormatOrDefault() string {
	format := strings.TrimSpace(c.Format)
	if format == "" {
		return AgentInfoFormatRaw
	}

	return format
}

func (c AgentInfoCommand) CacheTTLDuration(defaultTTL time.Duration) time.Duration {
	if strings.TrimSpace(c.CacheTTL) == "" {
		return defaultTTL
	}

	d, err := ParseDurationWithDays(c.CacheTTL)
	if err != nil {
		return defaultTTL
	}

	return d
}

// AgentInfoCommands accepts both the legacy TOML argv-array form and the rich
// table form:
//
//	[agents.cursor.info]
//	model = ["--list-models"]
//
//	[agents.cursor.info.model]
//	args = ["--list-models"]
//	format = "model_list"
type AgentInfoCommands map[string]any

func (info AgentInfoCommands) Command(key string) (AgentInfoCommand, bool, error) {
	raw, ok := info[key]
	if !ok {
		return AgentInfoCommand{}, false, nil
	}

	command, err := agentInfoCommandFromValue(raw)
	if err != nil {
		return AgentInfoCommand{}, true, fmt.Errorf("decode info command %q: %w", key, err)
	}

	return command, true, nil
}

func (info AgentInfoCommands) Commands() (map[string]AgentInfoCommand, error) {
	commands := make(map[string]AgentInfoCommand, len(info))
	for _, key := range sortedStringMapKeys(info) {
		command, _, err := info.Command(key)
		if err != nil {
			return nil, err
		}

		commands[key] = command
	}

	return commands, nil
}

func agentInfoCommandFromValue(raw any) (AgentInfoCommand, error) {
	switch v := raw.(type) {
	case AgentInfoCommand:
		return v, nil
	case []string:
		return AgentInfoCommand{Args: append([]string(nil), v...)}, nil
	case []any:
		args, err := stringSliceFromAny(v)
		if err != nil {
			return AgentInfoCommand{}, err
		}

		return AgentInfoCommand{Args: args}, nil
	case map[string]any:
		return agentInfoCommandFromMap(v)
	default:
		return AgentInfoCommand{}, fmt.Errorf("unsupported value type %T", raw)
	}
}

func agentInfoCommandFromMap(raw map[string]any) (AgentInfoCommand, error) {
	var command AgentInfoCommand

	for _, key := range sortedStringMapKeys(raw) {
		value := raw[key]
		switch key {
		case "args":
			switch v := value.(type) {
			case []string:
				command.Args = append([]string(nil), v...)
			case []any:
				args, err := stringSliceFromAny(v)
				if err != nil {
					return AgentInfoCommand{}, fmt.Errorf("args: %w", err)
				}

				command.Args = args
			default:
				return AgentInfoCommand{}, fmt.Errorf("args has unsupported value type %T", value)
			}
		case "format":
			s, ok := value.(string)
			if !ok {
				return AgentInfoCommand{}, fmt.Errorf("format has unsupported value type %T", value)
			}

			command.Format = s
		case "cache_ttl":
			s, ok := value.(string)
			if !ok {
				return AgentInfoCommand{}, fmt.Errorf("cache_ttl has unsupported value type %T", value)
			}

			command.CacheTTL = s
		default:
			return AgentInfoCommand{}, fmt.Errorf("unknown field %q", key)
		}
	}

	return command, nil
}

func stringSliceFromAny(values []any) ([]string, error) {
	out := make([]string, 0, len(values))
	for i, value := range values {
		s, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("item %d has unsupported value type %T", i, value)
		}

		out = append(out, s)
	}

	return out, nil
}

// AddDirArgsFor builds the add-directory flags granting the agent access to each
// of dirs, expanding a.AddDirArgs once per directory with {dir} bound to it (the
// rest of base is carried through so a template may also reference the usual
// vars). Empty AddDirArgs — or no directories — yields nil, so an agent whose
// CLI has no add-dir flag never has an unknown flag injected. Empty directory
// entries are skipped defensively.
func (a Agent) AddDirArgsFor(base TemplateVars, dirs []string) ([]string, error) {
	if len(a.AddDirArgs) == 0 || len(dirs) == 0 {
		return nil, nil
	}

	var out []string

	for _, d := range dirs {
		if d == "" {
			continue
		}

		v := base
		v.Dir = d

		expanded, err := ExpandSlice(a.AddDirArgs, v)
		if err != nil {
			return nil, err
		}

		out = append(out, expanded...)
	}

	return out, nil
}

// OptionArgsFor expands the agent's conditional option-arg groups against vars,
// appending each group only when its When gate resolves non-empty (an empty When
// always emits). Returns nil when no group fires, so it is safe to append
// unconditionally on every launch path. This is the config-driven replacement
// for the hard-coded codex flag adapter (issue #1236).
func (a Agent) OptionArgsFor(vars TemplateVars) ([]string, error) {
	if len(a.OptionArgs) == 0 {
		return nil, nil
	}

	lookup := vars.toMap()

	var out []string

	for _, opt := range a.OptionArgs {
		if !opt.enabled(lookup) {
			continue
		}

		expanded, err := ExpandSlice(opt.Args, vars)
		if err != nil {
			return nil, err
		}

		out = append(out, expanded...)
	}

	return out, nil
}

// CodexOptions holds typed per-session options for the Codex CLI (issue #1186).
// Each maps to a Codex flag or `-c` config override and is emitted only when set,
// so an unset field leaves Codex's own default untouched. The session model is
// tracked separately (SessionState.Model / CreateOpts.Model) and is not repeated
// here. These are Codex-specific: setting any against a non-codex agent is an
// error rather than a silent no-op. Reasoning effort and service tier are passed
// as `-c model_reasoning_effort=…` / `-c service_tier=…` because Codex has no
// dedicated flag for them; profile and web search have flags.
type CodexOptions struct {
	Profile         string `json:"profile,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	ServiceTier     string `json:"service_tier,omitempty"`
	WebSearch       bool   `json:"web_search,omitempty"`
}

// IsZero reports whether no Codex option is set.
func (o CodexOptions) IsZero() bool {
	return o == CodexOptions{}
}

// Values are validated at create time against Codex's runtime model catalog
// when available. Codex remains the final authority when the catalog is
// unavailable, because these enums are version- and model-dependent.

// HeadlessCapableEnabled reports whether this agent may run in headless
// stream-json mode. Defaults to false when unset.
func (a Agent) HeadlessCapableEnabled() bool {
	return a.HeadlessCapable != nil && *a.HeadlessCapable
}

func (a Agent) PromptInjectionEnabled() bool {
	if a.InjectPrompt != nil {
		return *a.InjectPrompt
	}

	return true
}

func (a Agent) PreTrustWorkspaceEnabled() bool {
	if a.PreTrustWorkspace != nil {
		return *a.PreTrustWorkspace
	}

	return true
}

// Valid values for [agents.<name>].prompt_injection. Each names a prompt
// delivery mechanism graith owns: append_system_prompt is Claude's
// --append-system-prompt flag, cursor_rules writes a .cursor/rules file,
// developer_instructions is Codex's -c developer_instructions override, and
// none suppresses injection. graith owns this enum (it maps to graith's own
// launch behaviour), so an unknown value is a config error rather than a
// silent no-op. See issue #1232.
const (
	PromptInjectionAppendSystemPrompt    = "append_system_prompt"
	PromptInjectionCursorRules           = "cursor_rules"
	PromptInjectionDeveloperInstructions = "developer_instructions"
	PromptInjectionNone                  = "none"
)

// ValidPromptInjection reports whether s is empty (name-based fallback) or one
// of the known prompt_injection method names.
func ValidPromptInjection(s string) bool {
	switch s {
	case "",
		PromptInjectionAppendSystemPrompt,
		PromptInjectionCursorRules,
		PromptInjectionDeveloperInstructions,
		PromptInjectionNone:
		return true
	default:
		return false
	}
}

// InterruptCountValue returns how many times the interrupt byte (Ctrl-C, 0x03)
// should be sent to interrupt this agent. Defaults to 1 when unset; a value
// below 1 is clamped to 1 so an interrupt always sends at least once.
func (a Agent) InterruptCountValue() int {
	if a.InterruptCount == nil || *a.InterruptCount < 1 {
		return 1
	}

	return *a.InterruptCount
}

// InterruptDelay returns the pause between successive interrupt bytes. Defaults
// to 0 (send back-to-back) when unset; a negative value is treated as 0.
func (a Agent) InterruptDelay() time.Duration {
	if a.InterruptDelayMs == nil || *a.InterruptDelayMs < 0 {
		return 0
	}

	return time.Duration(*a.InterruptDelayMs) * time.Millisecond
}

func (a Agent) IdleTimeoutDuration() time.Duration {
	if a.IdleTimeout == "" {
		if len(a.ResumeArgs) > 0 {
			return time.Hour
		}

		return 0
	}

	d, err := time.ParseDuration(a.IdleTimeout)
	if err != nil {
		return 0
	}

	return d
}

type SandboxConfig struct {
	Enabled  bool  `json:"enabled"            toml:"enabled"`
	Disabled *bool `json:"disabled,omitempty" toml:"disabled,omitempty"`
	// Backend selects the sandbox backend: "safehouse" (macOS only) or "nono"
	// (Linux + macOS). The embedded configuration explicitly selects nono; an
	// empty value in any loaded configuration fails closed rather than choosing
	// an implicit platform fallback.
	Backend string `json:"backend,omitempty" toml:"backend"`
	Command string `json:"command,omitempty" toml:"command"`
	// Profile (nono only) is the base profile graith's generated profile
	// extends. Empty means nono's built-in "default" (its audited deny groups +
	// base system paths). Set it to a maintained registry profile — e.g.
	// "always-further/claude" — to inherit that agent's upstream file grants
	// (its ~/.claude, ~/.claude.json, versioned binary dir, …) instead of
	// hand-listing them via write_files.
	//
	// nono resolves "extends" by MERGING the base profile with graith's
	// generated one. Collection fields (filesystem.allow/read,
	// environment.allow_vars, network.allow_domain, …) are UNIONED (append +
	// dedup) — graith's grants are added to, not substituted for, the base's;
	// only scalar fields (e.g. workdir.access, security.signal_mode) are
	// child-overridden. So graith's filesystem grants are always present, but
	// graith's env allowlist can only WIDEN the base profile's, it cannot narrow
	// it. A base profile that allows extra env vars, network
	// domains, set_vars, command policies, or session hooks (which run outside
	// the sandbox) therefore relaxes graith's baseline — so a custom profile is
	// only as tight as the operator has audited it to be. Choose a trusted,
	// least-privilege profile. nono's audited deny groups (deny_credentials, …)
	// are marked required and merged into every resolved profile regardless of
	// this field, so a custom base cannot silently drop the credential-deny
	// baseline. The safehouse backend has no profile concept and ignores it.
	Profile   string   `json:"profile,omitempty"    toml:"profile"`
	Features  []string `json:"features,omitempty"   toml:"features"`
	ReadDirs  []string `json:"read_dirs,omitempty"  toml:"read_dirs"`
	WriteDirs []string `json:"write_dirs,omitempty" toml:"write_dirs"`
	// ReadFiles / WriteFiles grant access to individual files rather than whole
	// directories. They exist for paths that can't be expressed as a directory
	// grant without over-sharing — most importantly single files that live
	// directly in $HOME (e.g. an agent's ~/.claude.json login file), where
	// granting the parent directory would expose unrelated secrets (.env, ssh
	// keys, tfvars). ReadFiles is read-only; WriteFiles is read+write, mirroring
	// the read_dirs / write_dirs convention (where "write" means read+write, not
	// nono's write-only mode). They map to the nono profile's
	// filesystem.read_file / filesystem.allow_file; the safehouse backend folds
	// them into its read-only / read-write path lists.
	ReadFiles  []string `json:"read_files,omitempty"  toml:"read_files"`
	WriteFiles []string `json:"write_files,omitempty" toml:"write_files"`
	// UnixSockets grants connect access to specific Unix-domain sockets.
	// Connecting to a socket may give the agent the authority exposed by its service.
	UnixSockets []string `json:"unix_sockets,omitempty" toml:"unix_sockets"`
	// SignalMode controls whether the sandboxed process may signal other
	// processes. It maps to nono's security.signal_mode ("isolated",
	// "allow_same_sandbox", "allow_all"). Empty inherits nono's base-profile
	// default (allow_same_sandbox). safehouse ignores it. Setting "isolated"
	// makes graith's `process-control` semantics meaningful under nono (Phase 1
	// left it a no-op). See the nono sandbox design doc §C5.
	SignalMode string `json:"signal_mode,omitempty" toml:"signal_mode"`
	// Network is an optional egress policy. It maps to the nono profile's
	// network section (network.block / network.allow_domain). safehouse has no
	// network primitive and only warns. A network policy also raises the
	// enforcement floor: nono needs Landlock ABI v4 (kernel 6.7+) to filter
	// network, so a requested policy on an older kernel fails closed.
	Network *SandboxNetworkConfig `json:"network,omitempty" toml:"network"`
}

// SandboxNetworkConfig is graith's egress policy. It maps directly onto nono
// v0.66.0's profile network section: Block -> network.block, AllowDomains ->
// network.allow_domain (an L7 proxy allowlist; a plain hostname allows the
// host, a URL glob restricts to matching endpoints).
type SandboxNetworkConfig struct {
	// Block denies all outbound network access (nono is network-allowed by
	// default). Maps to network.block = true.
	Block bool `json:"block,omitempty" toml:"block"`
	// AllowDomains is the proxy allowlist. Maps to network.allow_domain. When
	// set, nono runs its L7 filtering proxy and only these domains are
	// reachable. Entries are plain hostnames or URL globs.
	AllowDomains []string `json:"allow_domains,omitempty" toml:"allow_domains"`
}

// IsSet reports whether this network policy requests any egress restriction.
// A nil or empty config requests nothing (matches nono's allow-by-default).
func (n *SandboxNetworkConfig) IsSet() bool {
	return n != nil && (n.Block || len(n.AllowDomains) > 0)
}

func (s SandboxConfig) Merge(agent SandboxConfig) SandboxConfig {
	merged := SandboxConfig{
		Enabled:    s.Enabled || agent.Enabled,
		Backend:    s.Backend,
		Command:    s.Command,
		Profile:    strings.TrimSpace(s.Profile),
		SignalMode: s.SignalMode,
		Network:    s.Network,
	}

	if agent.Disabled != nil && *agent.Disabled {
		merged.Enabled = false
		return merged
	}

	merged.Features = dedup(append(s.Features, agent.Features...))
	merged.ReadDirs = dedup(append(s.ReadDirs, agent.ReadDirs...))
	merged.WriteDirs = dedup(append(s.WriteDirs, agent.WriteDirs...))
	merged.ReadFiles = dedup(append(s.ReadFiles, agent.ReadFiles...))
	merged.WriteFiles = dedup(append(s.WriteFiles, agent.WriteFiles...))
	merged.UnixSockets = dedup(append(s.UnixSockets, agent.UnixSockets...))

	if agent.Backend != "" {
		merged.Backend = agent.Backend
	}

	if agent.Command != "" {
		merged.Command = agent.Command
	}

	// Trim so a whitespace-only per-agent value is treated as unset (inherit the
	// global profile) rather than clobbering it — matching buildNonoProfile,
	// which trims at emission. Without this, " " would win here then silently
	// fall back to "default", discarding a valid global profile.
	if p := strings.TrimSpace(agent.Profile); p != "" {
		merged.Profile = p
	}

	if agent.SignalMode != "" {
		merged.SignalMode = agent.SignalMode
	}

	// An agent-level network policy overrides the global one wholesale (like
	// Backend/Command), rather than being merged element-wise. A network policy
	// is a single coherent posture; interleaving global+agent domains would be
	// surprising.
	if agent.Network != nil {
		merged.Network = agent.Network
	}

	return merged
}

// SandboxSignalModes are the accepted values for [sandbox] signal_mode. They
// mirror nono v0.66.0's security.signal_mode enum. Empty is also valid (inherit
// nono's base-profile default).
var SandboxSignalModes = []string{"isolated", "allow_same_sandbox", "allow_all"}

// validateSignalMode rejects an unknown signal_mode value. Empty is allowed.
func (s SandboxConfig) validateSignalMode(where string) error {
	if s.SignalMode == "" {
		return nil
	}

	for _, m := range SandboxSignalModes {
		if s.SignalMode == m {
			return nil
		}
	}

	return fmt.Errorf("%s.signal_mode %q is invalid (want one of %s)", where, s.SignalMode, strings.Join(SandboxSignalModes, ", "))
}

func (c *Config) OrchestratorSandboxMerged(agentName string) SandboxConfig {
	merged := c.Sandbox.Merge(c.Agents[agentName].Sandbox)
	orch := c.Orchestrator.Sandbox
	merged.ReadDirs = dedup(append(merged.ReadDirs, orch.ReadDirs...))
	merged.WriteDirs = dedup(append(merged.WriteDirs, orch.WriteDirs...))
	merged.ReadFiles = dedup(append(merged.ReadFiles, orch.ReadFiles...))
	merged.WriteFiles = dedup(append(merged.WriteFiles, orch.WriteFiles...))

	return merged
}

func dedup(ss []string) []string {
	if len(ss) == 0 {
		return nil
	}

	seen := make(map[string]struct{}, len(ss))

	out := make([]string, 0, len(ss))
	for _, s := range ss {
		if _, ok := seen[s]; ok {
			continue
		}

		seen[s] = struct{}{}
		out = append(out, s)
	}

	return out
}

func ExpandPath(p string) string {
	if strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}

	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}

	return filepath.Clean(p)
}

func (rc RepoConfig) Validate() error {
	if rc.Singleton && rc.AllowConcurrent {
		return fmt.Errorf("repo %q: singleton and allow_concurrent cannot both be set", rc.Path)
	}

	if err := ValidateIncludes(rc.Path, rc.Includes); err != nil {
		return fmt.Errorf("repo %q: %w", rc.Path, err)
	}

	return nil
}

// ValidateIncludes checks a set of include paths against the main repo for the
// collisions that would break the worktree/env-var layout: an include equal to
// the main repo, duplicate basenames (across the main repo and the includes),
// and generated GRAITH_INCLUDE_* env-var name collisions. Included worktrees and
// their env vars are keyed by basename, so these must be unique. Used both by
// repo-config validation and by the session-create path for scenario-supplied
// includes (issue #1046), so both surfaces reject the same footguns up front
// rather than failing with a low-level git error mid-setup.
func ValidateIncludes(mainRepoPath string, includes []string) error {
	if len(includes) == 0 {
		return nil
	}

	mainResolved := ResolvePath(mainRepoPath)
	mainBase := strings.ToLower(filepath.Base(mainResolved))
	basenames := map[string]string{mainBase: mainRepoPath}
	envNames := map[string]string{}

	for _, inc := range includes {
		resolved := ResolvePath(inc)
		if resolved == mainResolved {
			return errors.New("cannot include itself")
		}

		base := strings.ToLower(filepath.Base(resolved))
		if prev, ok := basenames[base]; ok {
			return fmt.Errorf("duplicate basename %q from %q and %q", base, prev, inc)
		}

		basenames[base] = inc

		envName := IncludeEnvVarName(filepath.Base(resolved))
		if prev, ok := envNames[envName]; ok {
			return fmt.Errorf("env var collision %s from %q and %q", envName, prev, inc)
		}

		envNames[envName] = inc
	}

	return nil
}

// validateMessagesLimits checks the [messages] operational limits (issue #1249):
// each configured cap must be positive and at or below its hard safety ceiling,
// and the busy timeout must be a positive duration within its ceiling. A
// non-positive (or, for durations, unparseable/empty) value is left to the
// accessor default — only an explicitly-out-of-range value fails loudly.
//
// The conversation_page_size vs conversation_max_limit contradiction is NOT
// checked here: this operates on the merged struct, where an unset page size is
// indistinguishable from an explicit one (both resolve to the embedded default).
// Lowering conversation_max_limit alone must not reject a config — the inherited
// page size is silently clamped to the max by the accessor — so the contradiction
// is checked raw-data-aware at load instead (validateConversationPageSizeOverride,
// issue #1314).
func (c *Config) validateMessagesLimits() []error {
	var errs []error

	m := c.Messages

	for _, f := range []struct {
		name    string
		val     int
		ceiling int
	}{
		{"messages.conversation_page_size", m.ConversationPageSize, MessagesConversationMaxLimitCeiling},
		{"messages.conversation_max_limit", m.ConversationMaxLimit, MessagesConversationMaxLimitCeiling},
		{"messages.jail_list_limit", m.JailListLimit, MessagesJailListLimitCeiling},
		{"messages.subscriber_buffer", m.SubscriberBuffer, MessagesSubscriberBufferCeiling},
	} {
		if f.val > f.ceiling {
			errs = append(errs, fmt.Errorf("%s %d: must be at most %d", f.name, f.val, f.ceiling))
		}
	}

	// max_age retention (issue #1321): empty or an explicit zero is the intended
	// "retain forever" sentinel and is accepted; a non-empty unparseable or
	// negative value would silently disable age-based cleanup (MaxAgeDuration
	// falls back to 0) and let messages and jailed comments accumulate forever,
	// so it must fail loudly at load and reload.
	if s := strings.TrimSpace(m.MaxAge); s != "" {
		if d, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("messages.max_age %q: %w", s, err))
		} else if d < 0 {
			errs = append(errs, fmt.Errorf("messages.max_age %q: must not be negative (use \"\" or \"0\" to retain forever)", s))
		}
	}

	if s := strings.TrimSpace(m.BusyTimeout); s != "" {
		if d, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("messages.busy_timeout %q: %w", s, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("messages.busy_timeout %q: must be a positive duration", s))
		} else if d < SQLiteBusyTimeoutResolution {
			errs = append(errs, fmt.Errorf("messages.busy_timeout %q: must be at least %s (SQLite busy_timeout has millisecond resolution; a smaller value would disable lock waiting)", s, SQLiteBusyTimeoutResolution))
		} else if d > MessagesBusyTimeoutCeiling {
			errs = append(errs, fmt.Errorf("messages.busy_timeout %q: must be at most %s", s, MessagesBusyTimeoutCeiling))
		}
	}

	return errs
}

// validateConversationPageSizeOverride rejects a config that *explicitly* sets
// messages.conversation_page_size to a value larger than the effective
// conversation_max_limit — a genuine contradiction of intent (a page could never
// be served in full).
//
// It is raw-data-aware on purpose (issue #1314). Load starts from the embedded
// defaults, so after unmarshal an unset page size is indistinguishable from an
// explicit one: both hold MessagesConversationPageSizeDefault (500). A struct-only
// check therefore rejected a config that lowered conversation_max_limit alone,
// even though the user never touched the page size and the accessor already clamps
// the inherited page size down to the max (ConversationPageSizeOrDefault). Gating
// on the raw key means lowering the max alone loads and clamps, while an explicit
// oversized page-size override still fails loudly — even when it equals the
// default, which a value comparison could not detect.
func validateConversationPageSizeOverride(cfg *Config, data []byte) error {
	if !tomlHasKey(data, "messages", "conversation_page_size") {
		return nil
	}

	page := cfg.Messages.ConversationPageSize
	if page < 1 {
		// An explicit non-positive page size means "use the default", which the
		// accessor clamps to the max — never contradictory.
		return nil
	}

	if maxLimit := cfg.Messages.ConversationMaxLimitOrDefault(); page > maxLimit {
		return fmt.Errorf("messages.conversation_page_size %d: must not exceed conversation_max_limit %d", page, maxLimit)
	}

	return nil
}

// validateTodoLimits checks the [todo] operational limits (issue #1249). The
// title/note ceilings equal the database CHECK constraints, so a configured
// value above them would be silently rejected by the database; failing at load
// makes that misconfiguration loud. Durations must be positive and within their
// ceiling.
func (c *Config) validateTodoLimits() []error {
	var errs []error

	t := c.Todo

	for _, f := range []struct {
		name    string
		val     int
		ceiling int
	}{
		{"todo.max_title", t.MaxTitle, TodoMaxTitleCeiling},
		{"todo.max_note", t.MaxNote, TodoMaxNoteCeiling},
		{"todo.list_limit", t.ListLimit, TodoListLimitCeiling},
	} {
		if f.val > f.ceiling {
			errs = append(errs, fmt.Errorf("%s %d: must be at most %d", f.name, f.val, f.ceiling))
		}
	}

	if s := strings.TrimSpace(t.SweepInterval); s != "" {
		if d, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("todo.sweep_interval %q: %w", s, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("todo.sweep_interval %q: must be a positive duration", s))
		}
	}

	if s := strings.TrimSpace(t.BusyTimeout); s != "" {
		if d, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("todo.busy_timeout %q: %w", s, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("todo.busy_timeout %q: must be a positive duration", s))
		} else if d < SQLiteBusyTimeoutResolution {
			errs = append(errs, fmt.Errorf("todo.busy_timeout %q: must be at least %s (SQLite busy_timeout has millisecond resolution; a smaller value would disable the wait the claim contract depends on)", s, SQLiteBusyTimeoutResolution))
		} else if d > TodoBusyTimeoutCeiling {
			errs = append(errs, fmt.Errorf("todo.busy_timeout %q: must be at most %s", s, TodoBusyTimeoutCeiling))
		}
	}

	return errs
}

// validateSearchLimits checks the [search] resource bounds. Non-positive values
// are left to the runtime default accessors; values above the hard ceilings are
// rejected so a typo cannot request an unbounded result window or cache.
func (c *Config) validateSearchLimits() []error {
	var errs []error

	s := c.Search

	for _, f := range []struct {
		name    string
		val     int
		ceiling int
	}{
		{"search.default_limit", s.DefaultLimit, SearchMaxLimitCeiling},
		{"search.max_limit", s.MaxLimit, SearchMaxLimitCeiling},
		{"search.max_window", s.MaxWindow, SearchMaxWindowCeiling},
		{"search.snippet_runes", s.SnippetRunes, SearchSnippetRunesCeiling},
		{"search.snippet_context", s.SnippetContext, SearchSnippetContextCeiling},
		{"search.max_turn_runes", s.MaxTurnRunes, SearchMaxTurnRunesCeiling},
		{"search.max_source_bytes", s.MaxSourceBytes, SearchMaxSourceBytesCeiling},
		{"search.max_source_turns", s.MaxSourceTurns, SearchMaxSourceTurnsCeiling},
		{"search.max_cache_bytes", s.MaxCacheBytes, SearchMaxCacheBytesCeiling},
		{"search.max_cache_entry_bytes", s.MaxCacheEntryBytes, SearchMaxCacheEntryBytesCeiling},
	} {
		if f.val > f.ceiling {
			errs = append(errs, fmt.Errorf("%s %d: must be at most %d", f.name, f.val, f.ceiling))
		}
	}

	return errs
}

func (c *Config) Validate() error {
	var errs []error

	configuredAgents := make(map[string]struct{}, len(c.Agents))
	for name := range c.Agents {
		configuredAgents[name] = struct{}{}
	}

	if err := c.DependencyHealth.Validate(ParseDurationWithDays, configuredAgents); err != nil {
		errs = append(errs, err)
	}

	if c.DataDir != "" && !filepath.IsAbs(c.DataDir) && !strings.HasPrefix(c.DataDir, "~/") {
		errs = append(errs, fmt.Errorf("data_dir %q must be an absolute path or start with ~/", c.DataDir))
	}

	for _, r := range c.Repos {
		if err := r.Validate(); err != nil {
			errs = append(errs, err)
		}
	}

	if err := c.Sandbox.validateSignalMode("sandbox"); err != nil {
		errs = append(errs, err)
	}

	if err := c.Notifications.Validate(); err != nil {
		errs = append(errs, err)
	}

	errs = append(errs, validateNotificationInstructionRules(c.NotificationRules)...)

	if err := c.DaemonService.Validate(); err != nil {
		errs = append(errs, err)
	}

	if err := c.Telemetry.Validate(); err != nil {
		errs = append(errs, err)
	}

	if s := strings.TrimSpace(c.AgentInfo.CacheTTL); s != "" {
		if _, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("agent_info.cache_ttl %q: %w", s, err))
		}
	}

	// Validate the [remote] block statically (fail-closed when enabled). Runtime
	// listener provisioning (tailnet IP, TLS cert) is deferred to the daemon.
	if err := c.Remote.Validate(); err != nil {
		errs = append(errs, err)
	}

	if err := c.Keybindings.Validate(); err != nil {
		errs = append(errs, err)
	}

	if err := c.SessionNavigator.Validate(); err != nil {
		errs = append(errs, err)
	}

	if err := c.Input.Validate(); err != nil {
		errs = append(errs, err)
	}

	for _, agentName := range sortedStringMapKeys(c.Agents) {
		agent := c.Agents[agentName]
		if strings.TrimSpace(agent.DefaultModel) != agent.DefaultModel {
			errs = append(errs, fmt.Errorf("agents.%s.default_model must not have leading or trailing whitespace", agentName))
		}

		for _, args := range []struct {
			name  string
			value []string
		}{
			{"args", agent.Args},
			{"resume_args", agent.ResumeArgs},
			{"fork_args", agent.ForkArgs},
			{"non_interactive_args", agent.NonInteractiveArgs},
			{"headless_args", agent.HeadlessArgs},
		} {
			for i, arg := range args.value {
				if arg == "--model" || strings.HasPrefix(arg, "--model=") || arg == "-m" {
					errs = append(errs, fmt.Errorf("agents.%s.%s[%d] configures a raw model flag; use default_model for the agent default and an option_args group gated on {model} for the agent flag", agentName, args.name, i))
				}
			}
		}

		if err := agent.Sandbox.validateSignalMode("agents." + agentName + ".sandbox"); err != nil {
			errs = append(errs, err)
		}

		if err := agent.Input.Validate("agents." + agentName + ".input"); err != nil {
			errs = append(errs, err)
		}

		if !ValidPromptInjection(agent.PromptInjection) {
			errs = append(errs, fmt.Errorf("agents.%s.prompt_injection %q: must be one of %q, %q, %q, %q (or empty for name-based detection)",
				agentName, agent.PromptInjection,
				PromptInjectionAppendSystemPrompt, PromptInjectionCursorRules,
				PromptInjectionDeveloperInstructions, PromptInjectionNone))
		}

		for i, opt := range agent.OptionArgs {
			if len(opt.Args) == 0 {
				errs = append(errs, fmt.Errorf("agents.%s.option_args[%d]: args must not be empty", agentName, i))
			}

			if opt.When != "" && !IsTemplateVar(opt.When) {
				errs = append(errs, fmt.Errorf("agents.%s.option_args[%d].when %q: not a known template variable", agentName, i, opt.When))
			}
		}

		for _, key := range sortedStringMapKeys(agent.Info) {
			info := agent.Info[key]
			if strings.TrimSpace(key) == "" {
				errs = append(errs, fmt.Errorf("agents.%s.info: key must not be empty", agentName))
			}

			if key != strings.TrimSpace(key) {
				errs = append(errs, fmt.Errorf("agents.%s.info[%q]: key must not have leading or trailing whitespace", agentName, key))
			}

			command, err := agentInfoCommandFromValue(info)
			if err != nil {
				errs = append(errs, fmt.Errorf("agents.%s.info[%q]: %w", agentName, key, err))
				continue
			}

			if len(command.Args) == 0 {
				errs = append(errs, fmt.Errorf("agents.%s.info[%q]: args must not be empty", agentName, key))
			}

			switch command.FormatOrDefault() {
			case AgentInfoFormatRaw, AgentInfoFormatLines, AgentInfoFormatModelList, AgentInfoFormatCodexCatalog:
			default:
				errs = append(errs, fmt.Errorf("agents.%s.info[%q].format %q: must be one of %q, %q, %q, %q", agentName, key, command.Format,
					AgentInfoFormatRaw, AgentInfoFormatLines, AgentInfoFormatModelList, AgentInfoFormatCodexCatalog))
			}

			if s := strings.TrimSpace(command.CacheTTL); s != "" {
				if _, err := ParseDurationWithDays(s); err != nil {
					errs = append(errs, fmt.Errorf("agents.%s.info[%q].cache_ttl %q: %w", agentName, key, s, err))
				}
			}
		}
	}

	if c.GitPull.Interval != "" {
		d, err := ParseDurationWithDays(c.GitPull.Interval)
		if err != nil {
			errs = append(errs, fmt.Errorf("git_pull.interval %q: %w", c.GitPull.Interval, err))
		} else if d < time.Minute {
			errs = append(errs, fmt.Errorf("git_pull.interval %q: must be at least 1 minute", c.GitPull.Interval))
		}
	}

	// A non-empty but unparseable retention must fail loudly rather than
	// silently falling back to the 24h default (the accessor's fail-safe): a
	// typo should tell the user, not quietly pick a window they didn't ask for.
	if strings.TrimSpace(c.Delete.Retention) != "" {
		if _, err := ParseDurationWithDays(c.Delete.Retention); err != nil {
			errs = append(errs, fmt.Errorf("delete.retention %q: %w", c.Delete.Retention, err))
		}
	}

	// Purge-loop cadence: reject an unparseable value (fail loudly rather than
	// silently using the default) and a non-positive one (a zero/negative delay
	// or interval would busy-spin the timer or defeat the coarse cadence).
	if s := strings.TrimSpace(c.Delete.PurgeStartupDelay); s != "" {
		if d, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("delete.purge_startup_delay %q: %w", s, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("delete.purge_startup_delay %q: must be a positive duration", s))
		}
	}

	if s := strings.TrimSpace(c.Delete.PurgeInterval); s != "" {
		if d, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("delete.purge_interval %q: %w", s, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("delete.purge_interval %q: must be a positive duration", s))
		}
	}

	// [gc] orphan_min_age: reject an unparseable or negative value. "0" is
	// allowed (explicit opt-out of the age floor).
	if s := strings.TrimSpace(c.GC.OrphanMinAge); s != "" {
		if d, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("gc.orphan_min_age %q: %w", s, err))
		} else if d < 0 {
			errs = append(errs, fmt.Errorf("gc.orphan_min_age %q: must not be negative", s))
		}
	}

	// [todo]: reject an unknown emit_events mode and an unparseable duration so a
	// typo surfaces at startup rather than silently changing retention/lease
	// behaviour (mirrors delete.retention).
	if m := strings.TrimSpace(c.Todo.EmitEvents); m != "" && m != TodoEmitScenario && m != TodoEmitAll && m != TodoEmitOff {
		errs = append(errs, fmt.Errorf("todo.emit_events %q: must be one of %q, %q, %q", m, TodoEmitScenario, TodoEmitAll, TodoEmitOff))
	}

	for _, f := range []struct{ name, val string }{
		{"todo.claim_lease", c.Todo.ClaimLease},
		{"todo.retention", c.Todo.Retention},
	} {
		if strings.TrimSpace(f.val) != "" {
			if _, err := ParseDurationWithDays(f.val); err != nil {
				errs = append(errs, fmt.Errorf("%s %q: %w", f.name, f.val, err))
			}
		}
	}

	errs = append(errs, c.validateMessagesLimits()...)
	errs = append(errs, c.validateTodoLimits()...)
	errs = append(errs, c.validateSearchLimits()...)

	for _, f := range []struct {
		name, val string
	}{
		{"pr_watch.poll_pending", c.PRWatch.PollPending},
		{"pr_watch.poll_terminal", c.PRWatch.PollTerminal},
		{"pr_watch.poll_merged", c.PRWatch.PollMerged},
		{"pr_watch.debounce", c.PRWatch.Debounce},
	} {
		if f.val == "" {
			continue
		}

		if _, err := ParseDurationWithDays(f.val); err != nil {
			errs = append(errs, fmt.Errorf("%s %q: %w", f.name, f.val, err))
		}
	}

	if size := c.PRWatch.Advanced.KickChannelSize; size > PRWatchKickChannelSizeMax {
		errs = append(errs, fmt.Errorf(
			"pr_watch.advanced.kick_channel_size %d: must be at most %d",
			size,
			PRWatchKickChannelSizeMax,
		))
	}

	if secret := c.PRWatch.Push.Secret; secret != "" && len([]byte(secret)) < PRWatchPushSecretMinLen {
		errs = append(errs, fmt.Errorf("pr_watch.push.secret: must be at least %d bytes", PRWatchPushSecretMinLen))
	}

	// default_agent is resolved when a caller omits --agent and is also inherited
	// by an orchestrator without an explicit agent. Validate the reference while
	// loading the complete, merged agent map so a typo or removed custom agent
	// cannot become a delayed session-creation failure (#1288). Empty remains
	// valid for directly constructed and explicitly empty configurations.
	if name := c.DefaultAgent; name != "" {
		if _, ok := c.Agents[name]; !ok {
			errs = append(errs, fmt.Errorf("default_agent %q: not a configured agent (define it under [agents.%s] or choose a configured agent)", name, name))
		}
	}

	// [orchestrator] agent: an explicit agent must name a configured agent
	// (built-in or user-defined). By the time Validate runs in Load the built-in
	// and user agents are already merged into c.Agents, so this checks the final
	// resolved map — the same guarantee session-create relies on. An empty value
	// is left alone: the orchestrator inherits default_agent (or "claude") at
	// runtime via AgentName. Without this, a typo'd agent passes load and reload
	// and only fails when the daemon first tries to create the orchestrator
	// session, long after startup (#1305).
	if name := c.Orchestrator.Agent; name != "" {
		if _, ok := c.Agents[name]; !ok {
			errs = append(errs, fmt.Errorf("orchestrator.agent %q: not a configured agent (define it under [agents.%s] or use a built-in agent)", name, name))
		}
	}

	// [orchestrator.restart]: every configured duration must be a positive value
	// so a crash-looping orchestrator can never be rescheduled with a zero or
	// negative delay (a restart storm) or kept at the shortest retry by a
	// non-positive stable_reset (#1303). A non-empty but unparseable duration
	// still fails loudly rather than silently falling back to the accessor
	// default (mirrors delete.retention). Accessors retain positive fallbacks for
	// directly-constructed configs.
	rc := c.Orchestrator.Restart
	for _, f := range []struct{ name, val string }{
		{"orchestrator.restart.initial_backoff", rc.InitialBackoff},
		{"orchestrator.restart.max_backoff", rc.MaxBackoff},
		{"orchestrator.restart.stable_reset", rc.StableReset},
	} {
		validatePositiveDurationField(&errs, f.name, f.val)
	}

	// The geometric multiplier must be a finite number. A NaN slips past the
	// DelayForLevel guards (every NaN comparison is false), so the delay never
	// caps and time.Duration(NaN) collapses the retry to the supervisor safety
	// floor rather than the configured backoff; ±Inf is equally meaningless. A
	// finite value <= 1 remains legal — it documents fall-back to the default
	// multiplier (#1303).
	if math.IsNaN(rc.Multiplier) || math.IsInf(rc.Multiplier, 0) {
		errs = append(errs, fmt.Errorf("orchestrator.restart.multiplier %v: must be a finite number", rc.Multiplier))
	}

	// The initial delay cannot exceed its cap, or backoff would start above the
	// maximum and every attempt would clamp to it. This only matters in geometric
	// mode (no valid schedule), where the two knobs are actually consumed — an
	// explicit schedule makes them inert, so a contradiction there is harmless and
	// must not error. Compare the *effective* values (each explicit value or its
	// default) so a single explicit key can't silently contradict the other's
	// default and get clamped at runtime — e.g. initial_backoff="10m" with an
	// omitted max (default 300s), or an omitted initial (default 2s) with
	// max_backoff="1s". Skip a field already flagged unparseable or non-positive
	// above so its own error stands without a duplicate contradiction error.
	initialSet := strings.TrimSpace(rc.InitialBackoff) != ""
	maxSet := strings.TrimSpace(rc.MaxBackoff) != ""
	initialDur, initialErr := ParseDurationWithDays(rc.InitialBackoff)
	maxDur, maxErr := ParseDurationWithDays(rc.MaxBackoff)
	initialValid := !initialSet || (initialErr == nil && initialDur > 0)
	maxValid := !maxSet || (maxErr == nil && maxDur > 0)

	if initialValid && maxValid && rc.parsedSchedule() == nil {
		effInitial := positiveDurationOrDefault(rc.InitialBackoff, OrchestratorInitialBackoffDefault)
		effMax := positiveDurationOrDefault(rc.MaxBackoff, OrchestratorMaxBackoffDefault)

		if effInitial > effMax {
			errs = append(errs, fmt.Errorf("orchestrator.restart.initial_backoff effective delay %s must not exceed max_backoff %s (in geometric mode)", effInitial, effMax))
		}
	}

	// Explicit schedule entries must each be positive and nondecreasing so a
	// later crash never reduces the restart floor below an earlier attempt.
	var previous time.Duration

	havePrevious := false

	for i, s := range rc.Schedule {
		d, err := ParseDurationWithDays(s)
		if err != nil {
			errs = append(errs, fmt.Errorf("orchestrator.restart.schedule[%d] %q: %w", i, s, err))
			continue
		}

		if d <= 0 {
			errs = append(errs, fmt.Errorf("orchestrator.restart.schedule[%d] %q: must be greater than zero", i, s))
			continue
		}

		if havePrevious && d < previous {
			errs = append(errs, fmt.Errorf("orchestrator.restart.schedule[%d] %q: must not be less than the previous delay %s", i, s, previous))
		}

		previous = d
		havePrevious = true
	}

	// [updates]: a non-empty but unparseable interval/timeout must fail loudly
	// rather than silently falling back to the accessor default (mirrors
	// git_pull.interval and delete.retention). A repository that is set but not
	// in "owner/repo" form is rejected so a typo can't send the check at a
	// URL the user didn't intend.
	for _, f := range []struct{ name, val string }{
		{"updates.interval", c.Updates.Interval},
		{"updates.timeout", c.Updates.Timeout},
	} {
		if strings.TrimSpace(f.val) == "" {
			continue
		}

		if d, err := ParseDurationWithDays(f.val); err != nil {
			errs = append(errs, fmt.Errorf("%s %q: %w", f.name, f.val, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("%s %q: must be greater than zero", f.name, f.val))
		}
	}

	if repo := strings.TrimSpace(c.Updates.Repository); repo != "" {
		if owner, name, ok := strings.Cut(repo, "/"); !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			errs = append(errs, fmt.Errorf("updates.repository %q: must be in \"owner/repo\" form", c.Updates.Repository))
		}
	}

	// [status] ttl and [config] reload_debounce: a non-empty but unparseable
	// value must fail loudly rather than silently falling back to the accessor
	// default (mirrors delete.retention). reload_debounce must also be positive —
	// a zero/negative debounce would busy-loop the config watcher.
	if s := strings.TrimSpace(c.Status.TTL); s != "" {
		if _, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("status.ttl %q: %w", s, err))
		}
	}

	if s := strings.TrimSpace(c.ConfigReload.ReloadDebounce); s != "" {
		if d, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("config.reload_debounce %q: %w", s, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("config.reload_debounce %q: must be a positive duration", s))
		}
	}

	// [terminal] refresh_interval: a non-empty but unparseable value must fail
	// loudly rather than silently falling back to the accessor default, and it
	// must be positive — a zero/negative cadence would busy-loop the refresh
	// tick. The integer summary_width and history_rows fields self-clamp in
	// their accessors (a non-positive value simply means "use the default"), so
	// they need no load-time rejection.
	if s := strings.TrimSpace(c.Terminal.RefreshInterval); s != "" {
		if d, err := ParseDurationWithDays(s); err != nil {
			errs = append(errs, fmt.Errorf("terminal.refresh_interval %q: %w", s, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("terminal.refresh_interval %q: must be a positive duration", s))
		}
	}

	// [git] operation timeouts: a non-empty but unparseable or non-positive
	// value must fail loudly rather than silently falling back to the accessor
	// default (mirrors updates.interval). A zero/negative timeout would cancel
	// the operation immediately.
	for _, f := range []struct{ name, val string }{
		{"git.fetch_timeout", c.Git.FetchTimeout},
		{"git.merge_timeout", c.Git.MergeTimeout},
		{"git.username_timeout", c.Git.UsernameTimeout},
	} {
		if strings.TrimSpace(f.val) == "" {
			continue
		}

		if d, err := ParseDurationWithDays(f.val); err != nil {
			errs = append(errs, fmt.Errorf("%s %q: %w", f.name, f.val, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("%s %q: must be greater than zero", f.name, f.val))
		}
	}

	// [headless] control_timeout / interrupt_timeout and [migration]
	// health_window: a non-empty but unparseable or non-positive duration must
	// fail loudly rather than silently falling back to its accessor default
	// (issue #1250). A zero/negative timeout or health window has no sensible
	// meaning for these round-trips/waits.
	for _, f := range []struct{ name, val string }{
		{"headless.control_timeout", c.Headless.ControlTimeout},
		{"headless.interrupt_timeout", c.Headless.InterruptTimeout},
		{"migration.health_window", c.Migration.HealthWindow},
	} {
		if strings.TrimSpace(f.val) == "" {
			continue
		}

		if d, err := ParseDurationWithDays(f.val); err != nil {
			errs = append(errs, fmt.Errorf("%s %q: %w", f.name, f.val, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("%s %q: must be a positive duration", f.name, f.val))
		}
	}

	// [headless] and [transcript] byte-size limits: a negative value is a config
	// error (a zero means "use the default"). Guards against a typo silently
	// disabling a safety cap (issue #1250).
	for _, f := range []struct {
		name string
		val  int
	}{
		{"headless.max_line_bytes", c.Headless.MaxLineBytes},
		{"headless.preview_bytes", c.Headless.PreviewBytes},
		{"transcript.max_context_bytes", c.Transcript.MaxContextBytes},
		{"transcript.max_tool_output_bytes", c.Transcript.MaxToolOutputBytes},
		{"transcript.max_line_bytes", c.Transcript.MaxLineBytes},
		{"transcript.max_metadata_line_bytes", c.Transcript.MaxMetadataLineBytes},
	} {
		if f.val < 0 {
			errs = append(errs, fmt.Errorf("%s %d: must not be negative", f.name, f.val))
		}
	}

	// [tools]: validate explicit executable overrides so a bad path/name fails
	// at startup, not at the first git/gh/notification call. Unset defaults are
	// skipped (they keep PATH-lookup semantics).
	if err := c.Tools.Validate(c.SourceDir); err != nil {
		errs = append(errs, err)
	}

	// [connection] deadlines/intervals: a non-empty but unparseable or
	// non-positive value must fail loudly rather than silently falling back to
	// the accessor default (mirrors git timeouts). A zero/negative dial or
	// handshake timeout would abort the connection immediately; a zero poll
	// interval would busy-loop.
	for _, f := range []struct{ name, val string }{
		{"connection.dial_timeout", c.Connection.DialTimeout},
		{"connection.handshake_timeout", c.Connection.HandshakeTimeout},
		{"connection.start_timeout", c.Connection.StartTimeout},
		{"connection.start_poll_interval", c.Connection.StartPollInterval},
		{"connection.reconnect_timeout", c.Connection.ReconnectTimeout},
		{"connection.reconnect_interval", c.Connection.ReconnectInterval},
		{"connection.remote_dial_timeout", c.Connection.RemoteDialTimeout},
		{"connection.remote_handshake_timeout", c.Connection.RemoteHandshakeTimeout},
		{"connection.remote_pairing_timeout", c.Connection.RemotePairingTimeout},
	} {
		if strings.TrimSpace(f.val) == "" {
			continue
		}

		if d, err := ParseDurationWithDays(f.val); err != nil {
			errs = append(errs, fmt.Errorf("%s %q: %w", f.name, f.val, err))
		} else if d <= 0 {
			errs = append(errs, fmt.Errorf("%s %q: must be greater than zero", f.name, f.val))
		}
	}

	// [launch] watchdog/slot cadences and [lifecycle] escalation waits: a
	// non-empty but unparseable or non-positive value must fail loudly rather than
	// silently falling back to the accessor default. The signal-escalation ORDER
	// is a code invariant; these only bound the waits between steps. A zero/
	// negative wait would either escalate instantly (skipping a gentler stop) or
	// busy-loop a poll.
	for _, f := range []struct{ name, val string }{
		{"launch.watchdog_interval", c.Launch.WatchdogInterval},
		{"launch.slot_poll_interval", c.Launch.SlotPollInterval},
		{"lifecycle.convert_settle_timeout", c.Lifecycle.ConvertSettleTimeout},
		{"lifecycle.convert_kill_timeout", c.Lifecycle.ConvertKillTimeout},
		{"lifecycle.convert_force_kill_timeout", c.Lifecycle.ConvertForceKillTimeout},
		{"lifecycle.mass_exit_window", c.Lifecycle.MassExitWindow},
		{"lifecycle.process_kill_grace", c.Lifecycle.ProcessKillGrace},
		{"lifecycle.adopted_timeout", c.Lifecycle.AdoptedTimeout},
		{"lifecycle.adopted_poll_interval", c.Lifecycle.AdoptedPollInterval},
		{"lifecycle.input_delay", c.Lifecycle.InputDelay},
	} {
		validatePositiveDurationField(&errs, f.name, f.val)
	}

	// [lifecycle] default geometry must fit a terminal winsize (uint16). A value
	// beyond that would silently wrap when narrowed, so reject it at load.
	for _, f := range []struct {
		name string
		val  int
	}{
		{"lifecycle.default_cols", c.Lifecycle.DefaultCols},
		{"lifecycle.default_rows", c.Lifecycle.DefaultRows},
	} {
		if f.val > 65535 {
			errs = append(errs, fmt.Errorf("%s %d: must be at most 65535", f.name, f.val))
		}
	}

	errs = append(errs, c.validateTriggers()...)

	return errors.Join(errs...)
}

func IncludeEnvVarName(repoBasename string) string {
	name := strings.ToUpper(repoBasename)
	name = strings.NewReplacer("-", "_", ".", "_").Replace(name)

	var clean []rune

	for _, r := range name {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' {
			clean = append(clean, r)
		}
	}

	return "GRAITH_INCLUDE_" + string(clean) + "_PATH"
}

func (c *Config) FindRepo(repoPath string) (RepoConfig, bool) {
	repoPath = ResolvePath(repoPath)
	for _, r := range c.Repos {
		if ResolvePath(r.Path) == repoPath {
			return r, true
		}
	}

	return RepoConfig{}, false
}

func (c *Config) RepoPathAllowed(repoPath string) bool {
	if len(c.AllowedRepoPaths) == 0 {
		return true
	}

	repoPath = ResolvePath(repoPath)
	for _, allowed := range c.AllowedRepoPaths {
		prefix := ResolvePath(allowed)
		if repoPath == prefix || strings.HasPrefix(repoPath, prefix+string(filepath.Separator)) {
			return true
		}
	}

	return false
}

// AvailableRepoPaths returns the repo paths the orchestrator may use, combining
// the allowed_repo_paths list and the [[repos]] entries with ~ expanded, in
// config order and de-duplicated. It returns nil when none are configured.
func (c *Config) AvailableRepoPaths() []string {
	var paths []string

	seen := make(map[string]bool)

	add := func(p string) {
		if p == "" {
			return
		}

		expanded := ExpandPath(p)
		if seen[expanded] {
			return
		}

		seen[expanded] = true
		paths = append(paths, expanded)
	}

	for _, p := range c.AllowedRepoPaths {
		add(p)
	}

	for _, r := range c.Repos {
		add(r.Path)
	}

	return paths
}

func ResolvePath(p string) string {
	p = ExpandPath(p)
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		p = resolved
	}

	return p
}

func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}

	return LoadBytes(path, data)
}

// LoadBytes validates an exact configuration snapshot while preserving path-
// relative semantics. Upgrade adoption uses it to avoid reopening a path that
// may have changed after the old daemon's final pre-exec validation.
func LoadBytes(path string, data []byte) (*Config, error) {
	cfg := Default()

	defaultAgents := cfg.Agents
	if err := toml.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}

	// Compose every removed security/process namespace from the same raw
	// snapshot so a mixed legacy configuration reports all required migration
	// work without ever rendering its values.
	if err := errors.Join(rejectRemovedToolServerConfig(data), checkRemovedConfigKeys(data), rejectUnknownNotificationInstructionKeys(data)); err != nil {
		return nil, fmt.Errorf("config validation: %w", err)
	}

	cfg.Agents = mergeAgents(defaultAgents, cfg.Agents)

	// Record the absolute directory of the config file so relative [tools] paths
	// resolve against it consistently for both validation (below) and execution.
	// Must be set before Validate so a relative override is checked at the same
	// location it will later run from (issue #1293).
	if abs, err := filepath.Abs(path); err == nil {
		cfg.SourceDir = filepath.Dir(abs)
	} else {
		cfg.SourceDir = filepath.Dir(path)
	}

	applyPRWatchCommentCompat(cfg, data)

	// Raw-data-aware: only an explicit page-size override that contradicts the
	// (possibly lowered) max fails; lowering the max alone is clamped, not
	// rejected (issue #1314). Must see the raw file, so it runs here rather than
	// in the struct-only Validate.
	if err := validateConversationPageSizeOverride(cfg, data); err != nil {
		return nil, fmt.Errorf("config validation: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("config validation: %w", err)
	}

	cfg.Warnings = append(cfg.Warnings, cfg.Keybindings.Conflicts()...)

	return cfg, nil
}

// rejectRemovedToolServerConfig detects former Graith-owned tool-server keys after
// they have left the typed schema. go-toml otherwise ignores unknown keys,
// which would make security and process-management policy appear active after
// upgrading. Native integration configuration supplied directly to an agent
// runtime is outside this schema and is not inspected here.
func rejectRemovedToolServerConfig(data []byte) error {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil // the typed decode above reports structural TOML errors
	}

	var removed []string

	for key, value := range raw {
		switch strings.ToLower(key) {
		case "mcp_servers":
			removed = append(removed, "mcp_servers")
		case "limits":
			if table, ok := value.(map[string]any); ok && mapHasKeyFold(table, "mcp_log_read_bytes") {
				removed = append(removed, "limits.mcp_log_read_bytes")
			}
		case "agents":
			agents, ok := value.(map[string]any)
			if !ok {
				continue
			}

			for name, agentValue := range agents {
				agent, ok := agentValue.(map[string]any)
				if ok && mapHasKeyFold(agent, "mcp_servers") {
					removed = append(removed, "agents."+name+".mcp_servers")
				}
			}
		}
	}

	if len(removed) == 0 {
		return nil
	}

	sort.Strings(removed)

	return fmt.Errorf("graith tool-server management was removed; delete obsolete config key(s): %s; configure native integrations in the agent runtime instead", strings.Join(removed, ", "))
}

func mapHasKeyFold(table map[string]any, want string) bool {
	for key := range table {
		if strings.EqualFold(key, want) {
			return true
		}
	}

	return false
}

// applyPRWatchCommentCompat preserves the pre-split meaning of
// notify_review_comments for existing configs. Before notify_pr_comments
// existed, notify_review_comments gated BOTH inline review comments and
// issue-style PR conversation comments. So that upgrading doesn't silently drop
// a whole notification class, a config that enables notify_review_comments but
// never mentions notify_pr_comments keeps delivering conversation comments. A
// config that sets notify_pr_comments explicitly (to either value) has opted
// into the granular gates and is left untouched — including the fresh-install
// default, where the embedded default TOML sets the key.
func applyPRWatchCommentCompat(cfg *Config, data []byte) {
	if !cfg.PRWatch.NotifyReviewComments {
		return
	}

	if tomlHasKey(data, "pr_watch", "notify_pr_comments") {
		return
	}

	cfg.PRWatch.NotifyPRComments = true
}

// tomlHasKey reports whether the raw TOML sets table.key. It distinguishes an
// explicitly-set value from an absent one, which a typed unmarshal into a plain
// bool cannot. Structural errors are ignored here — they surface from the typed
// Unmarshal in Load instead.
func tomlHasKey(data []byte, table, key string) bool {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return false
	}

	t, ok := raw[table].(map[string]any)
	if !ok {
		return false
	}

	_, ok = t[key]

	return ok
}

// checkRemovedConfigKeys rejects security-adjacent namespaces which no longer
// have an enforcement path. It checks table presence only and never formats a
// child key or value, so a migration diagnostic cannot disclose policy rules,
// paths, commands, or embedded secrets.
func checkRemovedConfigKeys(data []byte) error {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil // structural errors surface from the typed Unmarshal instead
	}

	var errs []error
	if _, ok := raw["approvals"]; ok {
		errs = append(errs, errors.New("[approvals] was removed; use agent-native approvals and sandboxing, or configure Graith [sandbox] for OS isolation"))
	}

	if _, ok := raw["command_policy"]; ok {
		errs = append(errs, errors.New("[command_policy] was removed; use an agent-native hook or external policy tool for semantic command filtering, and Graith [sandbox] for OS isolation"))
	}

	return errors.Join(errs...)
}

// UnknownKey is a config key that graith's schema does not recognise. It is a
// diagnostic aid (surfaced by `gr doctor`), not a load error: the runtime load
// stays lenient so an older daemon won't refuse a config written for a newer
// graith, and a typo silently drops the key rather than bricking startup. See
// issue #720.
type UnknownKey struct {
	// Table is the dotted parent-table path, e.g. "agents.claude.sandbox".
	// Empty for top-level keys.
	Table string
	// Name is the unrecognised leaf key, e.g. "read_dir".
	Name string
	// Suggestion is the closest known key in the same table, or "" if none is
	// close enough to be worth a "did you mean".
	Suggestion string
}

// FullKey renders the key with its table prefix, e.g. "sandbox.read_dir".
func (u UnknownKey) FullKey() string {
	if u.Table == "" {
		return u.Name
	}

	return u.Table + "." + u.Name
}

// UnknownKeys parses the TOML at path and reports keys that don't map to any
// field in the Config schema — typos (read_dir vs read_dirs), keys under the
// wrong table, or options from a newer graith than this binary. Unknown keys
// are never returned as an error; the returned error is only for a missing,
// unreadable, or unparseable file.
func UnknownKeys(path string) ([]UnknownKey, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading config: %w", err)
	}

	return unknownKeysFromTOML(data)
}

func unknownKeysFromTOML(data []byte) ([]UnknownKey, error) {
	var raw map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	var found []UnknownKey

	collectUnknownKeys(reflect.TypeOf(Config{}), raw, "", &found)

	// Array-of-tables entries share a table path, so the same key can surface
	// more than once (e.g. a typo repeated across [[repos]] blocks). Dedupe by
	// full key so doctor reports each unknown key once.
	seen := make(map[string]bool, len(found))
	out := found[:0]

	for _, u := range found {
		if seen[u.FullKey()] {
			continue
		}

		seen[u.FullKey()] = true

		out = append(out, u)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].FullKey() < out[j].FullKey() })

	return out, nil
}

var renamedConfigKeySuggestions = map[string]string{
	"overlay":                  "session_navigator",
	"keybindings.overlay":      "tui",
	"keybindings.session_list": "session_navigator",
}

// collectUnknownKeys walks a decoded TOML table against the struct type that
// models it, recording keys that have no matching field and recursing into
// nested tables, arrays of tables, and dynamic-key maps (e.g. [agents.<name>]).
func collectUnknownKeys(t reflect.Type, raw map[string]any, table string, out *[]UnknownKey) {
	t = derefType(t)
	if t.Kind() != reflect.Struct {
		return
	}

	fields, known := tomlFields(t)

	for key, val := range raw {
		ft, ok := fields[strings.ToLower(key)]
		if !ok {
			*out = append(*out, UnknownKey{
				Table:      table,
				Name:       key,
				Suggestion: configKeySuggestion(table, key, known),
			})

			continue
		}

		recurseUnknownKeys(ft, val, joinTable(table, key), out)
	}
}

func configKeySuggestion(table, key string, known []string) string {
	if suggestion, ok := renamedConfigKeySuggestions[joinTable(table, key)]; ok {
		return suggestion
	}

	return closestKey(key, known)
}

func recurseUnknownKeys(ft reflect.Type, val any, table string, out *[]UnknownKey) {
	switch derefType(ft).Kind() {
	case reflect.Struct:
		if m, ok := val.(map[string]any); ok {
			collectUnknownKeys(ft, m, table, out)
		}
	case reflect.Map:
		// Dynamic keys (e.g. agents.<name>): the key itself is user-defined, so
		// recurse into the map's value type for each entry.
		if m, ok := val.(map[string]any); ok {
			for k, v := range m {
				recurseUnknownKeys(derefType(ft).Elem(), v, joinTable(table, k), out)
			}
		}
	case reflect.Slice, reflect.Array:
		// Arrays of tables ([[repos]]) decode to a slice of tables. Iterate
		// reflectively so both []any and []map[string]any element shapes work.
		rv := reflect.ValueOf(val)
		if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
			return
		}

		for i := 0; i < rv.Len(); i++ {
			recurseUnknownKeys(derefType(ft).Elem(), rv.Index(i).Interface(), table, out)
		}
	}
}

// tomlFields returns, for a struct type, a lookup from lowercased TOML key to
// field type (matching is case-insensitive, mirroring go-toml's leniency so we
// don't flag a key the loader would actually accept) and the canonical key
// names for "did you mean" suggestions.
func tomlFields(t reflect.Type) (map[string]reflect.Type, []string) {
	lookup := make(map[string]reflect.Type, t.NumField())
	names := make([]string, 0, t.NumField())

	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.PkgPath != "" { // unexported
			continue
		}

		name := strings.Split(f.Tag.Get("toml"), ",")[0]
		if name == "-" {
			continue
		}

		if name == "" {
			name = f.Name
		}

		lookup[strings.ToLower(name)] = f.Type
		names = append(names, name)
	}

	return lookup, names
}

func joinTable(table, key string) string {
	if table == "" {
		return key
	}

	return table + "." + key
}

func derefType(t reflect.Type) reflect.Type {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	return t
}

// closestKey returns the known key nearest to key by edit distance, or "" if
// none is close enough to be a plausible typo.
func closestKey(key string, known []string) string {
	lowKey := strings.ToLower(key)
	best := ""
	bestDist := -1

	for _, k := range known {
		d := levenshtein(lowKey, strings.ToLower(k))
		if bestDist == -1 || d < bestDist {
			bestDist = d
			best = k
		}
	}

	// Only offer a suggestion when the nearest key is a plausible typo: up to a
	// third of the key's length in edits, floored at 2 (so short keys like
	// "arg"/"args" still match) and capped at 3. The cap matters for forward
	// compatibility — a genuinely new, long key from a newer graith should warn
	// as unknown without a misleading "did you mean" pointing at an unrelated
	// existing key. Length is measured in runes to match levenshtein's unit.
	maxDist := len([]rune(key)) / 3
	if maxDist < 2 {
		maxDist = 2
	}

	if maxDist > 3 {
		maxDist = 3
	}

	if bestDist >= 0 && bestDist <= maxDist {
		return best
	}

	return ""
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	curr := make([]int, len(rb)+1)

	for j := range prev {
		prev[j] = j
	}

	for i := 1; i <= len(ra); i++ {
		curr[0] = i

		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}

			curr[j] = min(prev[j]+1, curr[j-1]+1, prev[j-1]+cost)
		}

		prev, curr = curr, prev
	}

	return prev[len(rb)]
}

func mergeAgents(defaults, user map[string]Agent) map[string]Agent {
	merged := make(map[string]Agent, len(defaults)+len(user))
	for name, def := range defaults {
		merged[name] = def
	}

	for name, usr := range user {
		def, hasDefault := merged[name]
		if !hasDefault {
			merged[name] = usr
			continue
		}

		merged[name] = mergeAgent(def, usr)
	}

	return merged
}

func mergeAgent(def, usr Agent) Agent {
	if usr.Command != "" {
		def.Command = usr.Command
	}

	if usr.DefaultModel != "" {
		def.DefaultModel = usr.DefaultModel
	}

	if usr.RequireExplicitModel != nil {
		def.RequireExplicitModel = usr.RequireExplicitModel
	}

	if usr.Args != nil {
		def.Args = usr.Args
	}

	if usr.ResumeArgs != nil {
		def.ResumeArgs = usr.ResumeArgs
	}

	if usr.ForkArgs != nil {
		def.ForkArgs = usr.ForkArgs
	}

	if usr.Env != nil {
		def.Env = usr.Env
	}

	if usr.IdleTimeout != "" {
		def.IdleTimeout = usr.IdleTimeout
	}

	// A whitespace-only Profile is treated as unset here too, matching
	// SandboxConfig.Merge and buildNonoProfile. Otherwise a whitespace typo would
	// trip this override predicate and replace the embedded default sandbox
	// (dropping default grants like Claude's ~/.claude), even though the profile
	// itself is later trimmed to unset — a fail-closed but surprising regression.
	if usr.Sandbox.Enabled || usr.Sandbox.Disabled != nil || usr.Sandbox.Backend != "" ||
		usr.Sandbox.Command != "" || strings.TrimSpace(usr.Sandbox.Profile) != "" || usr.Sandbox.Features != nil ||
		usr.Sandbox.ReadDirs != nil || usr.Sandbox.WriteDirs != nil ||
		usr.Sandbox.ReadFiles != nil || usr.Sandbox.WriteFiles != nil || usr.Sandbox.UnixSockets != nil ||
		usr.Sandbox.SignalMode != "" || usr.Sandbox.Network != nil {
		def.Sandbox = usr.Sandbox
	}

	if usr.InjectPrompt != nil {
		def.InjectPrompt = usr.InjectPrompt
	}

	if usr.PromptInjection != "" {
		def.PromptInjection = usr.PromptInjection
	}

	if usr.PreTrustWorkspace != nil {
		def.PreTrustWorkspace = usr.PreTrustWorkspace
	}

	if usr.ValidateModel != "" {
		def.ValidateModel = usr.ValidateModel
	}

	if usr.InterruptCount != nil {
		def.InterruptCount = usr.InterruptCount
	}

	if usr.InterruptDelayMs != nil {
		def.InterruptDelayMs = usr.InterruptDelayMs
	}

	if usr.HeadlessCapable != nil {
		def.HeadlessCapable = usr.HeadlessCapable
	}

	if usr.AddDirArgs != nil {
		def.AddDirArgs = usr.AddDirArgs
	}

	if usr.HeadlessArgs != nil {
		def.HeadlessArgs = usr.HeadlessArgs
	}

	def.Input = mergeAgentInput(def.Input, usr.Input)

	if usr.NonInteractiveArgs != nil {
		def.NonInteractiveArgs = usr.NonInteractiveArgs
	}

	if usr.OptionArgs != nil {
		def.OptionArgs = usr.OptionArgs
	}

	if usr.Info != nil {
		def.Info = usr.Info
	}

	return def
}

func mergeAgentInput(def, usr AgentInputConfig) AgentInputConfig {
	if usr.MouseWheelPolicy != "" {
		def.MouseWheelPolicy = usr.MouseWheelPolicy
	}

	if usr.Bindings != nil {
		merged := cloneStringMap(def.Bindings)
		if merged == nil {
			merged = make(map[string]string, len(usr.Bindings))
		}

		for gesture, action := range usr.Bindings {
			merged[gesture] = action
		}

		def.Bindings = merged
	}

	return def
}

func cloneStringMap(in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}

	out := make(map[string]string, len(in))
	for k, v := range in {
		out[k] = v
	}

	return out
}

func sortedStringMapKeys[M ~map[string]V, V any](m M) []string {
	if len(m) == 0 {
		return nil
	}

	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}

	sort.Strings(keys)

	return keys
}

func Default() *Config {
	cfg := &Config{}
	if err := toml.Unmarshal(defaultConfigTOML, cfg); err != nil {
		panic("invalid embedded default config: " + err.Error())
	}

	return cfg
}

func DefaultAgentPrompt() string {
	return Default().AgentPrompt
}

func DefaultTOML() []byte {
	out := make([]byte, len(defaultConfigTOML))
	copy(out, defaultConfigTOML)

	return out
}

func LoadOrDefault(path string) (*Config, error) {
	profile, _, err := ResolveProfile()
	if err != nil {
		return nil, err
	}

	if path == "" {
		p, err := ResolvePaths()
		if err != nil {
			return nil, err
		}

		path = p.ConfigFile
	}

	cfg, err := Load(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if profile == "" {
				if legacy := legacyConfigFile(); legacy != "" {
					lcfg, lerr := Load(legacy)
					if lerr == nil {
						return lcfg, nil
					}

					// A missing legacy file means there is no user config and the
					// embedded defaults apply. Any other error belongs to a config the
					// user actually has, so surface it instead of silently discarding
					// malformed or invalid settings during startup (#1288).
					if !errors.Is(lerr, os.ErrNotExist) {
						return nil, fmt.Errorf("loading legacy config: %w", lerr)
					}
				}
			}

			return Default(), nil
		}

		return nil, err
	}

	return cfg, nil
}

// ResolveConfigPath returns the config file that LoadOrDefault(explicit) would
// read and whether that file exists on disk. When explicit is set it is used
// verbatim. When empty, resolution mirrors LoadOrDefault: the profile/XDG path,
// falling back to the legacy macOS path only when the XDG file is absent and no
// profile is active. Diagnostics (e.g. gr doctor) use this so the reported and
// inspected file is the same one the CLI/daemon actually load.
func ResolveConfigPath(explicit string) (path string, exists bool, err error) {
	if explicit != "" {
		_, statErr := os.Stat(explicit)
		return explicit, statErr == nil, nil
	}

	profile, _, err := ResolveProfile()
	if err != nil {
		return "", false, err
	}

	p, err := ResolvePaths()
	if err != nil {
		return "", false, err
	}

	if _, statErr := os.Stat(p.ConfigFile); statErr == nil {
		return p.ConfigFile, true, nil
	}

	if profile == "" {
		if legacy := legacyConfigFile(); legacy != "" {
			if _, statErr := os.Stat(legacy); statErr == nil {
				return legacy, true, nil
			}
		}
	}

	return p.ConfigFile, false, nil
}

// legacyConfigFile returns the old macOS config path (~/Library/Application
// Support/graith/config.toml) if it differs from the current path.
func legacyConfigFile() string {
	legacy := filepath.Join(xdg.ConfigHome, baseAppName, "config.toml")

	current := filepath.Join(configHome(), baseAppName, "config.toml")
	if legacy == current {
		return ""
	}

	return legacy
}
