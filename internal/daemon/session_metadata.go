package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/d0ugal/graith/internal/config"
	"github.com/d0ugal/graith/internal/dependencyhealth"
	"github.com/d0ugal/graith/internal/protocol"
	grpty "github.com/d0ugal/graith/internal/pty"
	"github.com/d0ugal/graith/internal/sessionlabel"
)

var errParentChangedSinceAuthorization = errors.New("parent changed since authorization")

func sanitizeSummaryText(text string) string {
	var b strings.Builder

	for _, r := range text {
		if r >= 32 && r != 127 {
			b.WriteRune(r)
		}
	}

	return strings.TrimSpace(b.String())
}

func (sm *SessionManager) SetSummary(sessionID, text string, ttlSeconds int) error {
	text = sanitizeSummaryText(text)
	if len(text) > 100 {
		return errors.New("summary text exceeds 100 bytes")
	}

	sm.mu.Lock()
	defer sm.mu.Unlock()

	s, ok := sm.state.Sessions[sessionID]
	if !ok {
		return fmt.Errorf("session %q not found", sessionID)
	}

	// A soft-deleted session's summary is the "recoverable until …" trash marker;
	// a lingering background `gr status` must not overwrite it and mask the
	// session's deleted state in the overlay/logs.
	if s.IsSoftDeleted() {
		return errSoftDeleted(s.Name)
	}

	now := time.Now()
	s.SummaryText = text
	s.SummarySetAt = &now
	s.SummaryTTL = ttlSeconds

	if text == "" {
		s.SummaryText = ""
		s.SummarySetAt = nil
		s.SummaryTTL = 0
	}

	return sm.saveState()
}

func (sm *SessionManager) ClearSummary(sessionID string) error {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	s, ok := sm.state.Sessions[sessionID]
	if !ok {
		return fmt.Errorf("session %q not found", sessionID)
	}

	if s.IsSoftDeleted() {
		return errSoftDeleted(s.Name)
	}

	s.SummaryText = ""
	s.SummarySetAt = nil
	s.SummaryTTL = 0

	return sm.saveState()
}

// SessionUpdate is an atomic delta over mutable session metadata. Nil scalar
// fields are left unchanged; labels are individual add/remove operations so a
// stale client never replaces another client's complete set.
type SessionUpdate struct {
	Name     *string
	Model    *string
	ParentID *string
	// ExpectedParentID requires the current parent to match while sm.mu is held.
	// This binds safe orphan authorization to the parent edge being cleared.
	ExpectedParentID *string
	Starred          *bool
	AddLabels        []string
	RemoveLabels     []string
}

// Update preserves the pre-label call shape for internal lifecycle callers.
func (sm *SessionManager) Update(id string, name *string, parentID *string, starred *bool) (SessionState, error) {
	return sm.UpdateMetadata(id, SessionUpdate{Name: name, ParentID: parentID, Starred: starred})
}

// UpdateMetadata atomically validates, applies, and persists the requested
// session metadata fields. A failed save restores the complete in-memory
// snapshot, so callers never observe a mutation that exists only in RAM.
func (sm *SessionManager) UpdateMetadata(id string, update SessionUpdate) (SessionState, error) {
	return sm.updateMetadata(context.Background(), id, update, nil)
}

// authorize, when supplied, runs under the manager lock before validation and
// again before commit if model validation released the lock.
func (sm *SessionManager) updateMetadata(ctx context.Context, id string, update SessionUpdate, authorize func() error) (SessionState, error) {
	sm.mu.Lock()
	defer sm.mu.Unlock()

	s, err := sm.updatableSessionLocked(id, authorize)
	if err != nil {
		return SessionState{}, err
	}

	if update.Model != nil {
		if s.Status == StatusCreating {
			return SessionState{}, fmt.Errorf("session %q is launching; retry the model update after launch completes", s.Name)
		}

		cfg := sm.cfg
		agentName := s.Agent
		codex := s.Codex
		options := cloneCodexOptions(codex)
		vars := withCodexOptionVars(config.TemplateVars{
			Username:       "user", // launch always supplies a nonempty username
			AgentSessionID: s.AgentSessionID,
			SessionName:    s.Name,
			SessionID:      s.ID,
			WorktreePath:   s.WorktreePath,
			Model:          *update.Model,
		}, options)
		sm.mu.Unlock()

		err := sm.validateModelUpdate(ctx, cfg, agentName, vars, options)
		sm.mu.Lock()

		if err != nil {
			return SessionState{}, err
		}

		if err := ctx.Err(); err != nil {
			return SessionState{}, err
		}

		// A launch may have started during validation. Reserve the gate without
		// waiting so launch rollback cannot overwrite the model we commit.
		gate := sm.sessionLaunchGate(id)
		select {
		case gate.token <- struct{}{}:
			defer func() { <-gate.token }()
		default:
			return SessionState{}, fmt.Errorf("session %q has a launch operation in progress; retry the model update after it completes", id)
		}

		s, err = sm.updatableSessionLocked(id, authorize)
		if err != nil {
			return SessionState{}, err
		}

		if sm.cfg != cfg || s.Agent != agentName || s.Codex != codex || s.Status == StatusCreating {
			return SessionState{}, fmt.Errorf("session %q or its agent configuration changed during model validation; retry the update", s.Name)
		}
	}

	if update.Name != nil {
		if err := ValidateSessionName(*update.Name); err != nil {
			return SessionState{}, err
		}
	}

	labels := s.Labels

	if len(update.AddLabels) > 0 || len(update.RemoveLabels) > 0 {
		var err error

		labels, err = sessionlabel.Apply(s.Labels, update.AddLabels, update.RemoveLabels)
		if err != nil {
			return SessionState{}, err
		}
	}

	newParentValue := s.ParentID

	if update.ExpectedParentID != nil && s.ParentID != *update.ExpectedParentID {
		return SessionState{}, errParentChangedSinceAuthorization
	}

	if update.ParentID != nil {
		newParent := *update.ParentID
		if newParent == "" {
			newParentValue = ""
		} else {
			if sm.subtreeDeleteActiveLocked(newParent) {
				return SessionState{}, errors.New("parent session is undergoing subtree deletion")
			}

			if newParent == id {
				return SessionState{}, errors.New("cannot set session as its own parent")
			}

			parent, ok := sm.state.Sessions[newParent]
			if !ok {
				return SessionState{}, fmt.Errorf("parent session %q not found", newParent)
			}

			if parent.Status == StatusCreating {
				return SessionState{}, fmt.Errorf("parent session %q is being created", parent.Name)
			}

			if parent.Status == StatusDeleting || parent.IsSoftDeleted() {
				return SessionState{}, fmt.Errorf("parent session %q is being deleted", parent.Name)
			}

			descendants := sm.collectDescendants(id)
			for _, d := range descendants {
				if d == newParent {
					return SessionState{}, fmt.Errorf("cannot set descendant %q as parent (would create cycle)", newParent)
				}
			}

			newParentValue = newParent
		}
	}

	before := cloneSessionState(s)
	beforeFollowRule := cloneEventFollowRule(sm.state.EventFollowRules[id])

	if update.Name != nil {
		s.Name = *update.Name
	}

	if update.Model != nil {
		s.Model = *update.Model
	}

	s.ParentID = newParentValue
	if update.ParentID != nil {
		sm.handleReparentedEventFollowRuleLocked(id, newParentValue)
	}

	if update.Starred != nil {
		s.Starred = *update.Starred
	}

	if len(update.AddLabels) > 0 || len(update.RemoveLabels) > 0 {
		s.Labels = labels
	}

	if err := sm.saveState(); err != nil {
		*s = before

		if beforeFollowRule == nil {
			delete(sm.state.EventFollowRules, id)
		} else {
			sm.state.EventFollowRules[id] = beforeFollowRule
		}

		return SessionState{}, err
	}

	return cloneSessionState(s), nil
}

func (sm *SessionManager) updatableSessionLocked(id string, authorize func() error) (*SessionState, error) {
	if authorize != nil {
		if err := authorize(); err != nil {
			return nil, err
		}
	}

	s, ok := sm.state.Sessions[id]
	if !ok {
		return nil, fmt.Errorf("session %q not found", id)
	}

	if IsSystemSession(s) {
		return nil, fmt.Errorf("cannot update system session %q", s.Name)
	}

	if s.Status == StatusDeleting {
		return nil, fmt.Errorf("session %q is being deleted", id)
	}

	if s.IsSoftDeleted() {
		return nil, errSoftDeleted(s.Name)
	}

	if sm.subtreeDeleteActiveLocked(id) {
		return nil, fmt.Errorf("session %q is undergoing subtree deletion", id)
	}

	return s, nil
}

func (sm *SessionManager) validateModelUpdate(ctx context.Context, cfg *config.Config, agentName string, vars config.TemplateVars, options *config.CodexOptions) error {
	agent, ok := cfg.Agents[agentName]
	if !ok {
		return fmt.Errorf("agent %q is missing from the daemon configuration; restore its configuration before updating the model", agentName)
	}

	if vars.Model == "" && agent.RequiresExplicitModel() {
		return fmt.Errorf("agent %q requires an explicit model; pass --model <id>", agentName)
	}

	model := agent.ModelFor(vars.Model)
	vars.Model = model

	if model == "" {
		if agent.SupportsModelOption(vars) {
			return fmt.Errorf("agent %q passes an empty model; gate its model option_args with when = \"model\" or supply a model", agentName)
		}

		// Check whether a nonempty model would activate a model argument.
		vars.Model = "{model}"
	}

	if !agent.SupportsModelOption(vars) {
		return fmt.Errorf("agent %q does not support model updates for this session; configure agents.%s.option_args to pass {model}", agentName, agentName)
	}

	if err := validateModel(ctx, agent, model); err != nil {
		return fmt.Errorf("agent %q: %w", agentName, err)
	}

	if agentName == "codex" {
		var codexOpts config.CodexOptions
		if options != nil {
			codexOpts = *options
		}

		return sm.validateCodexLaunchOptions(ctx, cfg, agent, model, codexOpts)
	}

	return nil
}

// List returns copies of all known session states.
func (sm *SessionManager) List() []SessionState {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	list := make([]SessionState, 0, len(sm.state.Sessions))
	for _, s := range sm.state.Sessions {
		list = append(list, cloneSessionState(s))
	}

	return list
}

func (sm *SessionManager) fleetSummary() protocol.FleetSummary {
	sm.mu.RLock()

	var f protocol.FleetSummary

	for _, s := range sm.state.Sessions {
		if s.IsSoftDeleted() {
			continue
		}

		f.Total++

		switch s.Status {
		case StatusRunning:
			switch s.AgentStatus {
			case "error":
				f.Errored++
			case "ready":
				f.Ready++
			default:
				f.Active++
			}
		case StatusCreating:
			f.Active++
		case StatusStopped:
			f.Stopped++
		case StatusErrored:
			f.Errored++
		}
	}

	f.OrchestratorAttention = sm.visibleOrchestratorAttentionLocked()
	sm.addDependencyHealthSummaryLocked(&f)

	messages := sm.messages
	sm.mu.RUnlock()

	if messages != nil {
		summary, err := messages.JailedSummary()
		if err != nil {
			if sm.log != nil {
				sm.log.Debug("failed to summarize jailed comments for status bar", "err", err)
			}
		} else {
			f.JailedComments = summary.Count
			f.JailedNewestAuthor = summary.NewestAuthor
			f.JailedNewestRepo = summary.NewestRepo
			f.JailedNewestPR = summary.NewestPR
		}
	}

	return f
}

// DependencyStatus returns the configured services joined with their last
// persisted observations. It deliberately does not poll or mutate state.
func (sm *SessionManager) DependencyStatus() protocol.DependencyStatusResponseMsg {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	services := make([]protocol.DependencyStatusService, 0, len(sm.cfg.DependencyHealth.Services))
	for _, configured := range sm.cfg.DependencyHealth.Services {
		service := protocol.DependencyStatusService{
			Name:          configured.Name,
			Provider:      configured.Provider,
			SourceURL:     configured.BaseURL,
			Global:        configured.Global,
			AgentTypes:    append([]string(nil), configured.AgentTypes...),
			ObservedState: string(dependencyhealth.Unknown),
			SourceHealth:  string(dependencyhealth.Failed),
		}
		if sm.state.DependencyHealth != nil {
			if observed, ok := sm.state.DependencyHealth.Services[configured.Name]; ok {
				service.ObservedState = string(observed.ObservedState)
				service.SourceHealth = string(observed.SourceHealth)
				service.ObservedAt = dependencyStatusTime(observed.ObservedAt)
				service.LastSuccessAt = dependencyStatusTimePtr(observed.LastSuccessAt)
				service.LastFailureAt = dependencyStatusTimePtr(observed.LastFailureAt)
				service.IncidentIDs = append([]string(nil), observed.IncidentIDs...)
			}
		}

		services = append(services, service)
	}

	sort.Slice(services, func(i, j int) bool { return services[i].Name < services[j].Name })

	return protocol.DependencyStatusResponseMsg{SchemaVersion: dependencyhealth.StateSchemaVersion, Services: services}
}

func dependencyStatusTime(value time.Time) string {
	if value.IsZero() {
		return ""
	}

	return value.UTC().Format(time.RFC3339)
}

func dependencyStatusTimePtr(value *time.Time) string {
	if value == nil {
		return ""
	}

	return dependencyStatusTime(*value)
}

const maxDependencyHealthSummary = 3

// addDependencyHealthSummaryLocked projects the daemon's validated, persisted
// dependency snapshot into the bounded status-bar wire shape. Configuration is
// the source of truth for active services so removed services do not linger in
// the fleet signal.
func (sm *SessionManager) addDependencyHealthSummaryLocked(f *protocol.FleetSummary) {
	if sm.cfg == nil || !sm.cfg.DependencyHealth.Enabled || sm.state == nil || sm.state.DependencyHealth == nil {
		return
	}

	configured := make(map[string]struct{}, len(sm.cfg.DependencyHealth.Services))
	for _, service := range sm.cfg.DependencyHealth.Services {
		configured[service.Name] = struct{}{}
	}

	services := make([]protocol.DependencyHealthSummary, 0, len(configured))
	for name, state := range sm.state.DependencyHealth.Services {
		if _, ok := configured[name]; !ok || (state.ObservedState != dependencyhealth.Down && state.ObservedState != dependencyhealth.Degraded) {
			continue
		}

		services = append(services, protocol.DependencyHealthSummary{
			Name:     name,
			Severity: string(state.ObservedState),
			Stale:    state.SourceHealth != dependencyhealth.Fresh,
		})
	}

	sort.Slice(services, func(i, j int) bool {
		if services[i].Severity != services[j].Severity {
			return services[i].Severity == "down"
		}

		return services[i].Name < services[j].Name
	})

	if len(services) == 0 {
		return
	}

	f.DependencyHealthSeverity = services[0].Severity
	for _, service := range services {
		f.DependencyHealthStale = f.DependencyHealthStale || service.Stale
	}

	if len(services) > maxDependencyHealthSummary {
		services = services[:maxDependencyHealthSummary]
	}

	f.DependencyHealth = services
}

// Diagnostics collects runtime health data for gr doctor.
//
//nolint:wsl_v5 // diagnostics assembly keeps related snapshots together.
func (sm *SessionManager) Diagnostics() protocol.DiagnosticsMsg {
	sm.mu.RLock()
	cfg := sm.cfg
	now := time.Now()

	var (
		sessions          []protocol.SessionDiagnostic
		deletedSessionIDs []string
		sbDiag            protocol.ScrollbackDiagnostic
		fleet             protocol.FleetSummary
	)

	for id, s := range sm.state.Sessions {
		// Soft-deleted sessions are hidden trash awaiting purge; exclude them from
		// diagnostics and the fleet tally so `gr doctor` reflects live work only.
		// Keep their IDs as a separate ownership signal so doctor's orphan cleanup
		// does not destroy resources that remain recoverable until purge.
		if s.IsSoftDeleted() {
			deletedSessionIDs = append(deletedSessionIDs, id)
			continue
		}

		sd := protocol.SessionDiagnostic{
			ID:          id,
			Name:        s.Name,
			Status:      string(s.Status),
			AgentStatus: s.AgentStatus,
			PID:         s.PID,
		}

		// Tally fleet summary from the same snapshot as the session list.
		fleet.Total++

		switch s.Status {
		case StatusRunning:
			switch s.AgentStatus {
			case "error":
				fleet.Errored++
			case "ready":
				fleet.Ready++
			default:
				fleet.Active++
			}
		case StatusCreating:
			fleet.Active++
		case StatusStopped:
			fleet.Stopped++
		case StatusErrored:
			fleet.Errored++
		}

		if s.Status == StatusRunning && s.PID > 0 {
			sd.PIDAlive = isProcessAlive(s.PID)
		}

		_, hasPTY := sm.sessions[id]
		hasPTYVal := hasPTY
		sd.HasPTY = &hasPTYVal

		if s.WorktreePath != "" {
			sd.WorktreePath = s.WorktreePath
			if _, err := os.Stat(s.WorktreePath); err == nil {
				sd.WorktreeExists = true
			}
		}

		sd.ConfigStale = reportConfigStale(*s, cfg)
		sd.HasToken = s.Token != ""

		if hr, ok := sm.hookReports[id]; ok && s.Status == StatusRunning {
			sd.HookStale = now.After(hr.AuthoritativeUntil)
		}

		if ptySess, ok := sm.sessions[id]; ok {
			written, maxSize, saturated := ptySess.ScrollbackFile().Stats()
			sd.ScrollbackBytes = written
			sd.ScrollbackMax = maxSize
			sd.Saturated = saturated

			sbDiag.TotalFiles++

			sbDiag.TotalBytes += written
			if saturated {
				sbDiag.SaturatedCount++
			}
		}

		sessions = append(sessions, sd)
	}

	sm.mu.RUnlock()

	var msgDiag protocol.MessagesDiagnostic

	if sm.messages != nil {
		if streams, err := sm.messages.ListStreams("", true); err == nil {
			msgDiag.TotalStreams = len(streams)
			for _, s := range streams {
				msgDiag.TotalMessages += s.Total
			}
		}
	}

	msg := protocol.DiagnosticsMsg{
		DaemonPID:         os.Getpid(),
		DaemonUptime:      now.Sub(sm.startedAt).Truncate(time.Second).String(),
		TerminalBackend:   grpty.TerminalBackend(),
		Fleet:             fleet,
		Sessions:          sessions,
		DeletedSessionIDs: deletedSessionIDs,
		Scrollback:        sbDiag,
		Messages:          msgDiag,
		Triggers:          sm.degradedTriggerDiagnostics(),
		Watchers:          sm.watcherDiagnostic(),
		Purge:             sm.purgeDiagnostic(),
	}
	if sm.prPush != nil {
		stats := sm.prPush.stats.snapshot()

		push := &protocol.PRPushDiagnostic{State: stats.State, LastError: stats.LastError, Accepted: stats.Accepted, Rejected: stats.Rejected, Duplicate: stats.Duplicate, Coalesced: stats.Coalesced, Dropped: stats.Dropped, Kicks: stats.Kicks}
		if !stats.LastDelivery.IsZero() {
			push.LastDelivery = stats.LastDelivery.UTC().Format(time.RFC3339)
		}

		msg.PRPush = push
	}
	return msg
}

// purgeDiagnostic builds the soft-delete purge schedule consumed by gr doctor:
// the configured cadence plus the last/next sweep times once a sweep has run.
func (sm *SessionManager) purgeDiagnostic() *protocol.PurgeDiagnostic {
	sm.mu.RLock()
	del := sm.cfg.Delete
	sm.mu.RUnlock()

	last, next := sm.purgeSweepStats()

	diag := &protocol.PurgeDiagnostic{
		StartupDelay: del.PurgeStartupDelayDuration().String(),
		Interval:     del.PurgeIntervalDuration().String(),
	}

	if !last.IsZero() {
		diag.LastSweep = last.Format(time.RFC3339)
	}

	if !next.IsZero() {
		diag.NextSweep = next.Format(time.RFC3339)
	}

	return diag
}

const watchBudgetNearPercent = 90

// watcherDiagnostic reports daemon-wide file-watch trigger resource usage for
// gr doctor. It intentionally reuses watchBindingDetail so the per-binding
// accounting is identical to gr trigger status.
func (sm *SessionManager) watcherDiagnostic() *protocol.WatcherDiagnostic {
	budget := sm.Config().TriggersRuntime.WatchMaxDirectories()

	sm.triggers.mu.Lock()
	used := sm.triggers.watchDirs

	bindings := make([]*watchBinding, 0, len(sm.triggers.bindings))
	for _, b := range sm.triggers.bindings {
		bindings = append(bindings, b)
	}
	sm.triggers.mu.Unlock()

	diag := &protocol.WatcherDiagnostic{
		EstimatedDescriptorCost: used,
		Budget:                  budget,
		BudgetPercent:           watchBudgetPercent(used, budget),
		NearBudget:              budget > 0 && used*100 >= budget*watchBudgetNearPercent,
		BudgetExhausted:         budget > 0 && used >= budget,
	}

	for _, b := range bindings {
		detail := sm.watchBindingDetail(b)
		binding := protocol.WatcherBindingDiagnostic{
			TriggerName:                  b.triggerName,
			SessionID:                    detail.SessionID,
			SessionName:                  detail.SessionName,
			WorktreePath:                 detail.WorktreePath,
			State:                        detail.State,
			RegisteredWatchDirectories:   detail.RegisteredWatchDirectories,
			LiveWatchDirectories:         detail.LiveWatchDirectories,
			StaleWatchDirectories:        detail.StaleWatchDirectories,
			EstimatedWatchDescriptorCost: detail.EstimatedWatchDescriptorCost,
			LiveEstimatedWatchCost:       detail.LiveEstimatedWatchCost,
			StaleEstimatedWatchCost:      detail.StaleEstimatedWatchCost,
			WatchBudgetPercent:           detail.WatchBudgetPercent,
			Degraded:                     detail.Degraded,
			RetryCount:                   detail.DegradedRetryCount,
			NextRetryAt:                  detail.DegradedRetryAt,
		}
		diag.LiveWatchDirectories += binding.LiveWatchDirectories
		diag.StaleWatchDirectories += binding.StaleWatchDirectories
		diag.LiveEstimatedDescriptorCost += binding.LiveEstimatedWatchCost
		diag.StaleEstimatedDescriptorCost += binding.StaleEstimatedWatchCost

		if binding.StaleWatchDirectories > 0 || binding.StaleEstimatedWatchCost > 0 {
			diag.HasStaleRegistrations = true
		}

		if strings.Contains(detail.Degraded, "watch backend budget exhausted") ||
			strings.Contains(detail.Degraded, "watch descriptor budget exhausted") {
			diag.BudgetExhausted = true
		}

		diag.Bindings = append(diag.Bindings, binding)
	}

	sort.SliceStable(diag.Bindings, func(i, j int) bool {
		if diag.Bindings[i].TriggerName != diag.Bindings[j].TriggerName {
			return diag.Bindings[i].TriggerName < diag.Bindings[j].TriggerName
		}

		if diag.Bindings[i].SessionName != diag.Bindings[j].SessionName {
			return diag.Bindings[i].SessionName < diag.Bindings[j].SessionName
		}

		return diag.Bindings[i].SessionID < diag.Bindings[j].SessionID
	})

	return diag
}

// degradedTriggerDiagnostics reports the currently-degraded watch-trigger
// bindings for gr doctor. Binding facts are snapshotted under triggers.mu, then
// session names are resolved after releasing it (sessionName takes sm.mu) to
// avoid holding both locks at once.
func (sm *SessionManager) degradedTriggerDiagnostics() []protocol.TriggerDiagnostic {
	sm.triggers.mu.Lock()

	out := make([]protocol.TriggerDiagnostic, 0)

	for _, b := range sm.triggers.bindings {
		if b.degraded == "" {
			continue
		}

		td := protocol.TriggerDiagnostic{
			Name:       b.triggerName,
			SessionID:  b.sessionID,
			Degraded:   b.degraded,
			RetryCount: b.retryCount,
		}
		if !b.nextRetryAt.IsZero() {
			td.NextRetryAt = b.nextRetryAt.Format(time.RFC3339)
		}

		out = append(out, td)
	}
	sm.triggers.mu.Unlock()

	for i := range out {
		out[i].SessionName = sm.sessionName(out[i].SessionID)
	}

	if len(out) == 0 {
		return nil
	}

	return out
}

// Get returns a copy of a session state by ID.
func (sm *SessionManager) Get(id string) (SessionState, bool) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	s, ok := sm.state.Sessions[id]
	if !ok {
		return SessionState{}, false
	}

	return cloneSessionState(s), ok
}

// scrollbackLogPath returns the on-disk scrollback log path for a session ID.
// The file persists after the live PTY is torn down, so it can be read for
// stopped or crashed sessions.
func (sm *SessionManager) scrollbackLogPath(id string) string {
	return filepath.Join(sm.paths.LogDir, id+".log")
}

// GetPTY returns the live session driver by ID. Named for its historic
// PTY-only past; today it may return any SessionDriver implementation.
func (sm *SessionManager) GetPTY(id string) (sessionDriver, bool) {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	s, ok := sm.sessions[id]

	return s, ok
}

func (sm *SessionManager) getHookReport(sessionID string) *hookReport {
	sm.mu.RLock()
	defer sm.mu.RUnlock()

	if hr, ok := sm.hookReports[sessionID]; ok {
		return &hr
	}

	return nil
}

// StopAll gracefully terminates all running sessions concurrently.
// Each session gets up to 5 seconds to exit after SIGTERM before being
// force-killed. Sessions are waited on in parallel so the total wait
// time is bounded by the slowest session, not the sum.
func (sm *SessionManager) StopAll(ctx context.Context) {
	sm.mu.Lock()
	for id, s := range sm.state.Sessions {
		if s.Status == StatusRunning {
			prevSummary, prevSetAt := sm.prevStopSummaryLocked(s, id)

			prevTTL := sm.cfg.Status.TTLDuration()
			if s.SummaryTTL > 0 {
				prevTTL = time.Duration(s.SummaryTTL) * time.Second
			}

			sm.setStopReasonLocked(id, s, StopReasonShutdown)
			text := formatStopSummary(StopReasonShutdown, nil, "", prevSummary, prevSetAt, prevTTL)
			applyLifecycleSummaryLocked(s, text)
		}
	}

	_ = sm.saveState()

	type snapshot struct {
		id   string
		name string
		sess sessionDriver
	}

	sessions := make([]snapshot, 0, len(sm.sessions))
	for id, sess := range sm.sessions {
		name := ""
		if s, ok := sm.state.Sessions[id]; ok {
			name = s.Name
		}

		sessions = append(sessions, snapshot{id, name, sess})
	}
	sm.mu.Unlock()

	for _, s := range sessions {
		if !s.sess.Exited() {
			sm.logStopping(s.id, s.name, StopReasonShutdown, "shutdown", s.sess)
			_ = s.sess.Kill()
		}
	}

	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Add(1)
		go func(id string, sess sessionDriver) {
			defer wg.Done()

			select {
			case <-sess.Done():
			case <-ctx.Done():
				sm.log.Warn("shutdown context expired, force killing session", "id", id)

				_ = sess.ForceKill()
			case <-time.After(5 * time.Second):
				sm.log.Warn("force killing session", "id", id)

				_ = sess.ForceKill()
			}
		}(s.id, s.sess)
	}

	wg.Wait()

	// Wait for the exit watchers to finish their post-exit work (state writes
	// and status publishes). Every killed session above has now exited, so the
	// watchers can proceed and will not block. This guarantees no watcher is
	// still writing state or publishing to the message store after StopAll
	// returns, which matters when the caller then closes the message store or
	// removes the data dir.
	sm.watchers.Wait()
}

func (sm *SessionManager) RunMessageCleanupLoop(ctx context.Context) {
	if sm.messages == nil {
		return
	}

	runMessageCleanupLoop(ctx, sm.loopTicker, sm.runMessageCleanupFromConfig)
}

func runMessageCleanupLoop(ctx context.Context, newTicker func(time.Duration) loopTicker, cleanup func()) {
	cleanup()

	ticker := newTicker(time.Hour)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C():
			cleanup()
		}
	}
}

func (sm *SessionManager) runMessageCleanupFromConfig() {
	sm.mu.RLock()
	maxAge := sm.cfg.Messages.MaxAgeDuration()
	maxPerStream := sm.cfg.Messages.MaxPerStream
	sm.mu.RUnlock()

	if maxAge == 0 && maxPerStream == 0 {
		return
	}

	sm.runMessageCleanup(maxAge, maxPerStream)
}

func (sm *SessionManager) runMessageCleanup(maxAge time.Duration, maxPerStream int) {
	deleted, err := sm.messages.Cleanup(maxAge, maxPerStream)
	if err != nil {
		sm.log.Error("message cleanup failed", "err", err)
		return
	}

	if deleted > 0 {
		sm.log.Info("message cleanup", "deleted", deleted)
	}
}
