package daemon

// This file implements Gate A of the design's §B.4 authorization matrix: the
// per-message policy for REMOTE (tailnet) connections. Local Unix-socket
// connections (roleLocalHuman) are the existing 0700 trust boundary and are
// never gated by this table — the established handler checks (checkTarget,
// the self/descendant rules, the local-only `authenticated` guards) continue to
// govern them unchanged. This table governs only what a remote caller may reach.

// remotePolicy classifies how a control message may be used over a remote
// connection.
type remotePolicy int

const (
	// remoteDenied: never allowed over the network, even for a paired user or a
	// session — local Unix socket only (e.g. upgrade, reload, pairing approval,
	// and, until redaction lands, diagnostics). This is the zero value so any
	// message missing from the table fails closed.
	remoteDenied remotePolicy = iota
	// remotePreAuth: the pairing lane — allowed for a roleNone remote connection
	// that has not yet completed pairing/PoP (handshake + pair_request +
	// auth_proof).
	remotePreAuth
	// remoteReadOnly: observational; allowed for a read-only guest, a paired
	// user, and sessions.
	remoteReadOnly
	// remoteHumanRW: mutating/operator actions; allowed for a paired user and
	// sessions, but not a read-only guest.
	remoteHumanRW
	// remoteSessionOnly: session-originated messages (a session acting on
	// itself — e.g. reporting hook status). Allowed for
	// sessions/orchestrator only; NOT paired users (who could otherwise
	// impersonate a session) or guests.
	remoteSessionOnly
)

// remoteMessagePolicy classifies EVERY control message the handler dispatches.
// A message missing here defaults to remoteDenied (fail closed). The
// completeness test in auth_matrix_test.go fails if the handler grows a `case`
// without a matching entry here (or vice versa), so no message can silently
// bypass Gate A. When a new control message is added to HandleConnection, add a
// row here in the same change.
var remoteMessagePolicy = map[string]remotePolicy{
	// Pairing lane (reachable before authentication). The pair_* / auth_proof
	// handler cases are added with the listener work; their policy is fixed here.
	"handshake":    remotePreAuth,
	"pair_request": remotePreAuth,
	"auth_proof":   remotePreAuth,

	// Read-only / observational — the guest subset (design §B.4). Kept tight:
	// only fleet/session observation, no private DMs or scenario/wait targeting.
	"list":              remoteReadOnly,
	"status":            remoteReadOnly,
	"logs":              remoteReadOnly,
	"screen_preview":    remoteReadOnly,
	"screen_snapshot":   remoteReadOnly,
	"dependency_status": remoteReadOnly,

	// Session-originated (a session acting on itself); not users/guests.
	"status_report": remoteSessionOnly,
	// Result publication derives the member from the authenticated session; a
	// remote user must not gain a path that can claim a member's success.
	"scenario_result_publish": remoteSessionOnly,

	// Mutating / operator actions (paired user + sessions; not guests).
	"msg_conversation":       remoteHumanRW,  // reads private DMs — user, not guest
	"msg_jail_list":          remoteReadOnly, // inspect quarantined comments — agents may see, not release
	"msg_jail_show":          remoteReadOnly,
	"msg_jail_release":       remoteHumanRW, // releasing untrusted content: user/orchestrator only (handler re-checks)
	"scenario_status":        remoteHumanRW, // design denies scenario_* to guests
	"scenario_list":          remoteHumanRW,
	"trigger_list":           remoteHumanRW, // triggers gated to users + sessions, not guests
	"trigger_status":         remoteHumanRW,
	"trigger_run":            remoteHumanRW,
	"trigger_pause":          remoteHumanRW,
	"notify":                 remoteHumanRW, // orchestrator/user only; the handler re-checks
	"orchestrator_attention": remoteHumanRW, // orchestrator set, user/orchestrator clear; handler re-checks

	// Read-only host introspection for the paired user/sessions only (not a
	// read-only guest). diagnostics carries only host-shaped detail (PIDs,
	// worktree paths, token-*presence*, never token values). config's secret
	// env-map values are redacted before they cross the wire (config.RedactSecrets),
	// so neither serves a guest a secret the user/guest split would need to guard.
	"config":        remoteHumanRW, // effective config (env secrets redacted) + diff (GUI config viewer, #904)
	"agent_catalog": remoteHumanRW, // configured agent names + default_agent (GUI agent pickers, #1234)
	"agent_info":    remoteHumanRW, // executes configured provider info commands; user/sessions only
	"search":        remoteHumanRW, // transcript bodies are sensitive; handler restricts to users
	"diagnostics":   remoteHumanRW, // health/doctor payload for the GUI diagnostics panel (#904)

	"wait":            remoteHumanRW, // targets arbitrary sessions
	"events_sub":      remoteHumanRW, // streams fleet status + public topic bodies
	"repo_list":       remoteHumanRW, // only useful for create, which guests can't do
	"store_list":      remoteHumanRW, // store contents may be sensitive: user + sessions, not guests
	"store_get":       remoteHumanRW, // reads a document body; same sensitivity as store_list
	"attach":          remoteHumanRW,
	"attach_convert":  remoteHumanRW, // convert a headless session to interactive on attach (#1137)
	"detach":          remoteHumanRW,
	"resize":          remoteHumanRW,
	"type":            remoteHumanRW,
	"create":          remoteHumanRW,
	"delete":          remoteHumanRW,
	"restore":         remoteHumanRW,
	"stop":            remoteHumanRW,
	"resume":          remoteHumanRW,
	"restart":         remoteHumanRW,
	"update":          remoteHumanRW,
	"fork":            remoteHumanRW,
	"migrate":         remoteHumanRW,
	"set_status":      remoteHumanRW,
	"interrupt":       remoteHumanRW,
	"msg_pub":         remoteHumanRW,
	"msg_inbox":       remoteHumanRW,
	"msg_sub":         remoteHumanRW,
	"msg_ack":         remoteHumanRW,
	"msg_topics":      remoteHumanRW,
	"scenario_start":  remoteHumanRW,
	"scenario_stop":   remoteHumanRW,
	"scenario_delete": remoteHumanRW,
	"scenario_resume": remoteHumanRW,
	"scenario_add":    remoteHumanRW,

	// A distinct request lets older daemons reject the whole metadata update.
	"update_with_model": remoteHumanRW,

	// Task-list ops (issue #591). Reads and mutations carry item bodies (free text
	// that may name sensitive work), so like store bodies they are user+session,
	// never a read-only guest. Claiming is session-initiated (a session grabbing
	// work), so it is remoteSessionOnly — a remote user cannot claim as a
	// session; the handler re-checks scope/ownership for every caller.
	"todo_add":        remoteHumanRW,
	"todo_list":       remoteHumanRW,
	"todo_claim":      remoteSessionOnly,
	"todo_transition": remoteHumanRW,
	"todo_update":     remoteHumanRW,
	"todo_assign":     remoteHumanRW,
	"todo_remove":     remoteHumanRW,
	"todo_export":     remoteHumanRW,

	// Local-only — never over the network, for any remote role.
	"upgrade":           remoteDenied,
	"upgrade_preflight": remoteDenied,
	"reload":            remoteDenied,
	"gc":                remoteDenied, // host-level data-dir maintenance; local Unix socket only
	"event_follow":      remoteDenied, // local direct-parent/local-user relationship management
	"event_unfollow":    remoteDenied,
	"event_following":   remoteDenied,
	"pair_approve":      remoteDenied, // pairing approval is an out-of-band local user action
	"pair_list":         remoteDenied,
	"pair_revoke":       remoteDenied,
}

// remoteAllowed reports whether a control message of type msgType may be
// processed for a connection with the given role. It is consulted ONLY for
// remote (tailnet) connections; local connections are never gated here.
//
// roleNone (unpaired remote) may reach only the pairing lane. roleRemoteGuest
// (paired under require_pairing=false) is read-only. roleRemoteHuman and remote
// sessions/orchestrators may reach everything except the local-only messages;
// their finer-grained authorization (self/descendant, etc.) is then applied by
// the existing handler checks.
func remoteAllowed(role authRole, msgType string) bool {
	pol := remoteMessagePolicy[msgType] // unknown → remoteDenied (fail closed)

	switch role {
	case roleNone:
		return pol == remotePreAuth
	case roleRemoteGuest:
		return pol == remotePreAuth || pol == remoteReadOnly
	case roleRemoteHuman:
		// Everything a user may do — but NOT session-only or
		// local-only messages (so a paired user cannot impersonate a session).
		return pol == remotePreAuth || pol == remoteReadOnly || pol == remoteHumanRW
	case roleSession, roleOrchestrator:
		return pol != remoteDenied
	default:
		// roleLocalHuman is never gated here; any other value fails closed.
		return false
	}
}
