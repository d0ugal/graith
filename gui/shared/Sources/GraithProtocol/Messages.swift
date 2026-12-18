import Foundation

// Wire message types for the graith control protocol.
//
// These mirror `internal/protocol/messages.go` field-for-field, with explicit
// `CodingKeys` so the JSON keys match the Go `json:"…"` tags exactly (no
// reliance on Swift's snake-case conversion heuristics, which mangle
// acronym-heavy names like `tls_pin_spki`). Only fields the apps actually use
// are modelled; optional wire fields are `Optional` so partial payloads decode.

// MARK: - Handshake

public struct HandshakeMsg: Codable, Sendable {
    public var version: String
    public var clientID: String
    /// `[cols, rows]` — the daemon reads index 0 as cols, index 1 as rows.
    public var terminalSize: [UInt16]
    public var cwd: String
    public var profile: String?

    public init(version: String = protocolVersion, clientID: String,
                terminalSize: [UInt16], cwd: String, profile: String? = nil) {
        self.version = version
        self.clientID = clientID
        self.terminalSize = terminalSize
        self.cwd = cwd
        self.profile = profile
    }

    enum CodingKeys: String, CodingKey {
        case version
        case clientID = "client_id"
        case terminalSize = "terminal_size"
        case cwd
        case profile
    }
}

public struct HandshakeOkMsg: Codable, Sendable {
    public var version: String
    public var daemonVersion: String
    // Optional: a per-process daemon boot nonce used by the CLI's upgrade
    // readiness wait (issue #1319). GUI clients don't need it, so it's optional
    // and simply ignored when absent.
    public var daemonInstanceID: String?

    enum CodingKeys: String, CodingKey {
        case version
        case daemonVersion = "daemon_version"
        case daemonInstanceID = "daemon_instance_id"
    }
}

public struct HandshakeErrMsg: Codable, Sendable {
    public var reason: String
}

// MARK: - Lifecycle / control (client -> daemon)

public struct CreateMsg: Codable, Sendable {
    public var name: String
    public var labels: [String]?
    public var parentID: String?
    public var agent: String
    public var repoPath: String
    public var base: String?
    public var prompt: String?
    public var model: String?
    public var noRepo: Bool?
    public var mirror: String?
    public var readOnly: Bool?
    public var agentHooks: Bool?
    public var inPlace: Bool?
    public var allowConcurrent: Bool?
    public var skipModelValidation: Bool?
    public var followEvents: [String]?

    public init(name: String, labels: [String]? = nil, agent: String, repoPath: String, base: String? = nil,
                prompt: String? = nil, model: String? = nil, parentID: String? = nil,
                noRepo: Bool? = nil, mirror: String? = nil, readOnly: Bool? = nil,
                agentHooks: Bool? = nil, inPlace: Bool? = nil, followEvents: [String]? = nil) {
        self.name = name
        self.labels = labels
        self.agent = agent
        self.repoPath = repoPath
        self.base = base
        self.prompt = prompt
        self.model = model
        self.parentID = parentID
        self.noRepo = noRepo
        self.mirror = mirror
        self.readOnly = readOnly
        self.agentHooks = agentHooks
        self.inPlace = inPlace
        self.followEvents = followEvents
    }

    enum CodingKeys: String, CodingKey {
        case name
        case labels
        case parentID = "parent_id"
        case agent
        case repoPath = "repo_path"
        case base
        case prompt
        case model
        case noRepo = "no_repo"
        case mirror = "mirror"
        case readOnly = "read_only"
        case agentHooks = "agent_hooks"
        case inPlace = "in_place"
        case allowConcurrent = "allow_concurrent"
        case skipModelValidation = "skip_model_validation"
        case followEvents = "follow_events"
    }
}

public struct ForkMsg: Codable, Sendable {
    public var name: String
    public var sourceSessionID: String
    public init(name: String, sourceSessionID: String) {
        self.name = name
        self.sourceSessionID = sourceSessionID
    }
    enum CodingKeys: String, CodingKey {
        case name
        case sourceSessionID = "source_session_id"
    }
}

public struct MigrateMsg: Codable, Sendable {
    public var sessionID: String
    public var agent: String
    public var model: String?
    public init(sessionID: String, agent: String, model: String? = nil) {
        self.sessionID = sessionID
        self.agent = agent
        self.model = model
    }
    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case agent
        case model
    }
}

public struct AttachMsg: Codable, Sendable {
    public var sessionID: String
    public var readOnly: Bool?
    public var terminalOwned: Bool?
    public init(sessionID: String, readOnly: Bool? = nil, terminalOwned: Bool? = nil) {
        self.sessionID = sessionID
        self.readOnly = readOnly
        self.terminalOwned = terminalOwned
    }
    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case readOnly = "read_only"
        case terminalOwned = "terminal_owned"
    }
}

/// Shared shape for `stop` / `delete` / `restart` / `restore` (all optionally
/// recurse). `purge` is a `delete`-only flag requesting an immediate hard delete
/// (worktree + branch + state) rather than a recoverable soft delete; it is nil
/// for stop/restart/restore, whose Go structs have no such field.
public struct SessionScopeMsg: Codable, Sendable {
    public var sessionID: String
    public var children: Bool?
    public var excludeRoot: Bool?
    public var purge: Bool?
    public init(sessionID: String, children: Bool? = nil, excludeRoot: Bool? = nil, purge: Bool? = nil) {
        self.sessionID = sessionID
        self.children = children
        self.excludeRoot = excludeRoot
        self.purge = purge
    }
    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case children
        case excludeRoot = "exclude_root"
        case purge
    }
}

/// Atomic session metadata update. Nil fields are omitted and left unchanged;
/// `starred: false` is encoded explicitly.
public struct UpdateMsg: Codable, Sendable {
    public var sessionID: String
    public var name: String?
    public var model: String?
    public var parentID: String?
    public var orphan: Bool?
    public var starred: Bool?
    public var addLabels: [String]?
    public var removeLabels: [String]?
    public init(sessionID: String, name: String? = nil, parentID: String? = nil,
                orphan: Bool? = nil, starred: Bool? = nil,
                addLabels: [String]? = nil, removeLabels: [String]? = nil, model: String? = nil) {
        self.sessionID = sessionID
        self.name = name
        self.model = model
        self.parentID = parentID
        self.orphan = orphan
        self.starred = starred
        self.addLabels = addLabels
        self.removeLabels = removeLabels
    }
    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case name
        case model
        case parentID = "parent_id"
        case orphan
        case starred
        case addLabels = "add_labels"
        case removeLabels = "remove_labels"
    }
}

/// The persisted metadata returned by the daemon after an update.
public struct UpdateResultMsg: Codable, Sendable, Equatable {
    public var sessionID: String
    public var name: String
    public var model: String?
    public var parentID: String
    public var starred: Bool
    public var labels: [String]
    public init(sessionID: String, name: String, parentID: String, starred: Bool, labels: [String] = [], model: String? = nil) {
        self.sessionID = sessionID
        self.name = name
        self.model = model
        self.parentID = parentID
        self.starred = starred
        self.labels = labels
    }
    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case name
        case model
        case parentID = "parent_id"
        case starred
        case labels
    }
}

public struct SessionIDMsg: Codable, Sendable {
    public var sessionID: String
    public init(sessionID: String) { self.sessionID = sessionID }
    enum CodingKeys: String, CodingKey { case sessionID = "session_id" }
}

public struct SetStatusMsg: Codable, Sendable {
    public var sessionID: String
    public var text: String
    public var ttlSeconds: Int?
    public var clear: Bool?
    public init(sessionID: String, text: String, ttlSeconds: Int? = nil, clear: Bool? = nil) {
        self.sessionID = sessionID
        self.text = text
        self.ttlSeconds = ttlSeconds
        self.clear = clear
    }
    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case text
        case ttlSeconds = "ttl_seconds"
        case clear
    }
}

public struct ResizeMsg: Codable, Sendable {
    public var cols: UInt16
    public var rows: UInt16
    public init(cols: UInt16, rows: UInt16) {
        self.cols = cols
        self.rows = rows
    }
}

public struct LogsMsg: Codable, Sendable {
    public var sessionID: String
    public var lines: Int
    public var follow: Bool
    public init(sessionID: String, lines: Int, follow: Bool) {
        self.sessionID = sessionID
        self.lines = lines
        self.follow = follow
    }
    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case lines
        case follow
    }
}

// MARK: - Session model (daemon -> client)

/// Canonical session model, matching `protocol.SessionInfo`.
///
/// This is the shared wire model used by both apps (reconciled with the
/// current daemon: the gui-poc's `cost_usd`/`context_percent` are NOT on the
/// wire and have been dropped; the PR/CI/summary/system-kind fields the POC
/// lacked are added). Scenario metadata is deliberately left Go-only because
/// the native apps treat orchestrated members as ordinary sessions.
public struct SessionInfo: Codable, Sendable, Identifiable, Hashable {
    public var id: String
    public var parentID: String?
    public var name: String
    public var labels: [String]?
    public var repoPath: String
    public var repoName: String
    public var worktreePath: String
    public var cwd: String
    public var branch: String
    public var baseBranch: String
    public var agent: String
    public var agentSessionID: String?
    public var status: String
    public var agentStatus: String?
    public var exitCode: Int?
    public var exitSignal: String?
    public var createdAt: String
    public var lastAttachedAt: String?
    public var statusChangedAt: String?
    public var dirty: Bool?
    public var unpushedCount: Int?
    public var sandboxed: Bool?
    public var mirror: Bool?
    public var readOnlyBranch: Bool?
    public var readOnlyRevision: String?
    public var inPlace: Bool?
    public var model: String?
    public var toolName: String?
    public var includes: [IncludedRepoInfo]?
    public var configStale: Bool?
    public var starred: Bool?
    public var systemKind: String?
    public var summaryText: String?
    public var summaryFaded: Bool?
    public var lastOutputAt: String?
    public var migratedFrom: String?
    public var pullRequest: PRInfo?
    public var ci: CIInfo?

    public static func == (lhs: SessionInfo, rhs: SessionInfo) -> Bool { lhs.id == rhs.id }
    public func hash(into hasher: inout Hasher) { hasher.combine(id) }

    // Public memberwise init so the SwiftUI apps' mocks/previews/tests can build
    // fixtures by hand (the synthesized memberwise init is internal). The daemon
    // path decodes these from JSON and never calls this.
    public init(
        id: String, parentID: String? = nil, name: String, labels: [String]? = nil, repoPath: String = "",
        repoName: String = "", worktreePath: String = "", cwd: String = "", branch: String = "",
        baseBranch: String = "", agent: String = "claude", agentSessionID: String? = nil,
        status: String, agentStatus: String? = nil, exitCode: Int? = nil,
        exitSignal: String? = nil, createdAt: String = "", lastAttachedAt: String? = nil,
        statusChangedAt: String? = nil, dirty: Bool? = nil, unpushedCount: Int? = nil,
        sandboxed: Bool? = nil, mirror: Bool? = nil,
        readOnlyBranch: Bool? = nil, readOnlyRevision: String? = nil,
        inPlace: Bool? = nil,
        model: String? = nil, toolName: String? = nil,
        includes: [IncludedRepoInfo]? = nil, configStale: Bool? = nil, starred: Bool? = nil,
        systemKind: String? = nil,
        summaryText: String? = nil, summaryFaded: Bool? = nil, lastOutputAt: String? = nil,
        migratedFrom: String? = nil, pullRequest: PRInfo? = nil, ci: CIInfo? = nil
    ) {
        self.id = id; self.parentID = parentID; self.name = name; self.labels = labels; self.repoPath = repoPath
        self.repoName = repoName; self.worktreePath = worktreePath; self.cwd = cwd; self.branch = branch
        self.baseBranch = baseBranch; self.agent = agent; self.agentSessionID = agentSessionID
        self.status = status; self.agentStatus = agentStatus; self.exitCode = exitCode
        self.exitSignal = exitSignal; self.createdAt = createdAt; self.lastAttachedAt = lastAttachedAt
        self.statusChangedAt = statusChangedAt; self.dirty = dirty; self.unpushedCount = unpushedCount
        self.sandboxed = sandboxed; self.mirror = mirror
        self.readOnlyBranch = readOnlyBranch; self.readOnlyRevision = readOnlyRevision
        self.inPlace = inPlace
        self.model = model; self.toolName = toolName; self.includes = includes
        self.configStale = configStale; self.starred = starred; self.systemKind = systemKind
        self.summaryText = summaryText
        self.summaryFaded = summaryFaded; self.lastOutputAt = lastOutputAt; self.migratedFrom = migratedFrom
        self.pullRequest = pullRequest; self.ci = ci
    }

    enum CodingKeys: String, CodingKey {
        case id
        case parentID = "parent_id"
        case name
        case labels
        case repoPath = "repo_path"
        case repoName = "repo_name"
        case worktreePath = "worktree_path"
        case cwd
        case branch
        case baseBranch = "base_branch"
        case agent
        case agentSessionID = "agent_session_id"
        case status
        case agentStatus = "agent_status"
        case exitCode = "exit_code"
        case exitSignal = "exit_signal"
        case createdAt = "created_at"
        case lastAttachedAt = "last_attached_at"
        case statusChangedAt = "status_changed_at"
        case dirty
        case unpushedCount = "unpushed_count"
        case sandboxed
        case mirror = "mirror"
        case readOnlyBranch = "read_only_branch"
        case readOnlyRevision = "read_only_revision"
        case inPlace = "in_place"
        case model
        case toolName = "tool_name"
        case includes
        case configStale = "config_stale"
        case starred
        case systemKind = "system_kind"
        case summaryText = "summary_text"
        case summaryFaded = "summary_faded"
        case lastOutputAt = "last_output_at"
        case migratedFrom = "migrated_from"
        case pullRequest = "pull_request"
        case ci
    }
}

public struct PRInfo: Codable, Sendable, Hashable {
    public var number: Int
    public var state: String
    public var url: String?
    public var reviewDecision: String?
    public var conflicting: Bool?
    public init(number: Int, state: String, url: String? = nil,
                reviewDecision: String? = nil, conflicting: Bool? = nil) {
        self.number = number; self.state = state; self.url = url
        self.reviewDecision = reviewDecision; self.conflicting = conflicting
    }
    enum CodingKeys: String, CodingKey {
        case number, state, url
        case reviewDecision = "review_decision"
        case conflicting
    }
}

public struct CIInfo: Codable, Sendable, Hashable {
    public var state: String
    public var failingChecks: [String]?
    /// Pass-like and total check counts, letting the sidebar show progress
    /// ("16/22") while CI runs. `total == 0`/nil means no count is available and
    /// callers fall back to the plain state glyph (mirrors the terminal overlay).
    public var passed: Int?
    public var total: Int?
    public init(state: String, failingChecks: [String]? = nil,
                passed: Int? = nil, total: Int? = nil) {
        self.state = state; self.failingChecks = failingChecks
        self.passed = passed; self.total = total
    }
    enum CodingKeys: String, CodingKey {
        case state
        case failingChecks = "failing_checks"
        case passed
        case total
    }
}

public struct IncludedRepoInfo: Codable, Sendable, Hashable {
    public var repoName: String
    public var worktreePath: String
    public var branch: String
    public var baseBranch: String
    public var dirty: Bool?
    public var unpushed: Int?
    public init(repoName: String, worktreePath: String, branch: String,
                baseBranch: String, dirty: Bool? = nil, unpushed: Int? = nil) {
        self.repoName = repoName; self.worktreePath = worktreePath; self.branch = branch
        self.baseBranch = baseBranch; self.dirty = dirty; self.unpushed = unpushed
    }
    enum CodingKeys: String, CodingKey {
        case repoName = "repo_name"
        case worktreePath = "worktree_path"
        case branch
        case baseBranch = "base_branch"
        case dirty
        case unpushed
    }
}

public struct SessionListMsg: Codable, Sendable {
    public var sessions: [SessionInfo]
}

public struct DetachedMsg: Codable, Sendable {
    public var reason: String
}

public struct ErrorMsg: Codable, Sendable {
    public var message: String
}

// MARK: - Screen peek

public struct ScreenPreviewResponseMsg: Codable, Sendable {
    public var sessionID: String
    public var preview: String
    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case preview
    }
}

public struct ScreenSnapshotRowMsg: Codable, Sendable {
    public var y: Int
    public var frame: String
    public init(y: Int, frame: String) {
        self.y = y
        self.frame = frame
    }
}

public struct TerminalInputModes: Codable, Sendable {
    public var mouseTracking: String
    public var mouseFormat: String
    public var focus: Bool
    public var bracketedPaste: Bool
    public var keyboardLocked: Bool
    public var applicationCursorKeys: Bool
    public var applicationKeypad: Bool
    public var alternateScreen: Bool
    public var alternateScroll: Bool
    public init(mouseTracking: String = "none", mouseFormat: String = "x10",
                focus: Bool = false, bracketedPaste: Bool = false,
                keyboardLocked: Bool = false, applicationCursorKeys: Bool = false,
                applicationKeypad: Bool = false, alternateScreen: Bool = false,
                alternateScroll: Bool = false) {
        self.mouseTracking = mouseTracking; self.mouseFormat = mouseFormat
        self.focus = focus; self.bracketedPaste = bracketedPaste
        self.keyboardLocked = keyboardLocked; self.applicationCursorKeys = applicationCursorKeys
        self.applicationKeypad = applicationKeypad; self.alternateScreen = alternateScreen
        self.alternateScroll = alternateScroll
    }
    enum CodingKeys: String, CodingKey {
        case mouseTracking = "mouse_tracking"
        case mouseFormat = "mouse_format"
        case focus
        case bracketedPaste = "bracketed_paste"
        case keyboardLocked = "keyboard_locked"
        case applicationCursorKeys = "application_cursor_keys"
        case applicationKeypad = "application_keypad"
        case alternateScreen = "alternate_screen"
        case alternateScroll = "alternate_scroll"
    }
}

public struct ScreenSnapshotResponseMsg: Codable, Sendable {
    public var sessionID: String
    public var frame: String
    public var rowDeltas: [ScreenSnapshotRowMsg]?
    public var delta: Bool?
    public var deltaFrom: UInt64?
    public var snapshotID: UInt64?
    public var cursorX: Int
    public var cursorY: Int
    public var cursorVisible: Bool
    public var cols: Int
    public var rows: Int
    public var inputModes: TerminalInputModes?
    public init(sessionID: String, frame: String, cursorX: Int = 0, cursorY: Int = 0,
                cursorVisible: Bool = false, cols: Int = 0, rows: Int = 0,
                rowDeltas: [ScreenSnapshotRowMsg]? = nil, delta: Bool? = nil,
                deltaFrom: UInt64? = nil, snapshotID: UInt64? = nil,
                inputModes: TerminalInputModes? = nil) {
        self.sessionID = sessionID; self.frame = frame; self.rowDeltas = rowDeltas
        self.delta = delta; self.deltaFrom = deltaFrom; self.snapshotID = snapshotID; self.cursorX = cursorX
        self.cursorY = cursorY; self.cursorVisible = cursorVisible; self.cols = cols; self.rows = rows
        self.inputModes = inputModes
    }
    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case frame
        case rowDeltas = "row_deltas"
        case delta
        case deltaFrom = "delta_from"
        case snapshotID = "snapshot_id"
        case cursorX = "cursor_x"
        case cursorY = "cursor_y"
        case cursorVisible = "cursor_visible"
        case cols
        case rows
        case inputModes = "input_modes"
    }
}

// MARK: - Pairing + proof-of-possession (design §B.2 / §B.2.4)

public struct PairRequestMsg: Codable, Sendable {
    public var deviceLabel: String
    /// base64-std of the raw 32-byte ed25519 public key.
    public var devicePubKey: String
    public init(deviceLabel: String, devicePubKey: String) {
        self.deviceLabel = deviceLabel
        self.devicePubKey = devicePubKey
    }
    enum CodingKeys: String, CodingKey {
        case deviceLabel = "device_label"
        case devicePubKey = "device_pub_key"
    }
}

public struct PairResponseMsg: Codable, Sendable {
    public var deviceID: String
    public var clientToken: String
    public var daemonProfile: String
    public var tlsPinSPKI: String
    public init(deviceID: String, clientToken: String, daemonProfile: String, tlsPinSPKI: String) {
        self.deviceID = deviceID; self.clientToken = clientToken
        self.daemonProfile = daemonProfile; self.tlsPinSPKI = tlsPinSPKI
    }
    enum CodingKeys: String, CodingKey {
        case deviceID = "device_id"
        case clientToken = "client_token"
        case daemonProfile = "daemon_profile"
        case tlsPinSPKI = "tls_pin_spki"
    }
}

/// Daemon -> client, right after `handshake` on remote connections. The client
/// signs `nonce` (verbatim UTF-8 bytes) with its device key.
public struct AuthChallengeMsg: Codable, Sendable {
    public var nonce: String
}

/// Client -> daemon: `signature` is base64-std of the raw 64-byte ed25519
/// signature over the challenge nonce.
public struct AuthProofMsg: Codable, Sendable {
    public var deviceID: String
    public var signature: String
    public init(deviceID: String, signature: String) {
        self.deviceID = deviceID
        self.signature = signature
    }
    enum CodingKeys: String, CodingKey {
        case deviceID = "device_id"
        case signature
    }
}

// MARK: - Remote-create repo picker (design §C.4)

/// `repo_list` has no payload.
public struct RepoListMsg: Codable, Sendable {
    public init() {}
}

public struct RepoListResponseMsg: Codable, Sendable {
    public var repos: [RepoEntry]
}

public struct RepoEntry: Codable, Sendable, Identifiable, Hashable {
    public var path: String
    public var name: String
    public var recent: Bool?
    public var id: String { path }
    public init(path: String, name: String, recent: Bool? = nil) {
        self.path = path; self.name = name; self.recent = recent
    }
}

// MARK: - Document store browser (#902)

/// `store_list` requests document keys. Target resolution mirrors the CLI:
/// `shared` (or `repo == "shared"`) lists the shared store; a non-empty `repo`
/// lists that store (a path or an ID from `gr store ls -a`); both empty lists
/// every store the daemon knows about. `prefix` restricts to keys under a path.
public struct StoreListMsg: Codable, Sendable {
    public var repo: String?
    public var shared: Bool?
    public var prefix: String?
    public init(repo: String? = nil, shared: Bool? = nil, prefix: String? = nil) {
        self.repo = repo; self.shared = shared; self.prefix = prefix
    }
}

/// One document in the store. `repo` is the round-trippable store ID ("shared"
/// or "<reponame>-<hash>"), fed back into ``StoreGetMsg`` to fetch the body.
public struct StoreEntryInfo: Codable, Sendable, Identifiable, Hashable {
    public var key: String
    public var repo: String
    public var updatedAt: String
    public var id: String { "\(repo)/\(key)" }
    public init(key: String, repo: String, updatedAt: String) {
        self.key = key; self.repo = repo; self.updatedAt = updatedAt
    }

    enum CodingKeys: String, CodingKey {
        case key
        case repo
        case updatedAt = "updated_at"
    }
}

public struct StoreListResponseMsg: Codable, Sendable {
    public var entries: [StoreEntryInfo]
    public init(entries: [StoreEntryInfo]) { self.entries = entries }
}

/// `store_get` fetches a single document body. `repo`/`shared` identify the
/// store exactly as in ``StoreListMsg``; `key` is the document key.
public struct StoreGetMsg: Codable, Sendable {
    public var repo: String?
    public var shared: Bool?
    public var key: String
    public init(repo: String? = nil, shared: Bool? = nil, key: String) {
        self.repo = repo; self.shared = shared; self.key = key
    }
}

public struct StoreGetResponseMsg: Codable, Sendable {
    public var key: String
    public var repo: String
    public var body: String
    public init(key: String, repo: String, body: String) {
        self.key = key; self.repo = repo; self.body = body
    }
}

// MARK: - Inter-agent messaging (gr msg)

/// `msg_pub` — publish a message to a stream. The GUI addresses a session's
/// inbox via `inbox:<session-id>`; the daemon forces the sender identity by
/// role, so `senderID`/`senderName` are hints the local user may set and a
/// remote user's are overridden server-side. Mirrors `protocol.MsgPubMsg`.
public struct MsgPubMsg: Codable, Sendable {
    public var stream: String
    public var body: String
    public var senderID: String?
    public var senderName: String?
    public var threadID: String?
    public var replyTo: String?
    /// When true, the sender does not expect a reply.
    public var noReply: Bool?
    /// When true, don't type a notification into the target session.
    public var quiet: Bool?

    public init(stream: String, body: String, senderID: String? = nil,
                senderName: String? = nil, threadID: String? = nil,
                replyTo: String? = nil, noReply: Bool? = nil, quiet: Bool? = nil) {
        self.stream = stream
        self.body = body
        self.senderID = senderID
        self.senderName = senderName
        self.threadID = threadID
        self.replyTo = replyTo
        self.noReply = noReply
        self.quiet = quiet
    }

    enum CodingKeys: String, CodingKey {
        case stream
        case body
        case senderID = "sender_id"
        case senderName = "sender_name"
        case threadID = "thread_id"
        case replyTo = "reply_to"
        case noReply = "no_reply"
        case quiet
    }
}

/// `msg_conversation` — request the full direct-message conversation (both
/// directions) for a session. Authorised by the self-or-descendant rule, so the
/// local/remote user may read it. Mirrors `protocol.MsgConversationMsg`.
public struct MsgConversationMsg: Codable, Sendable {
    public var sessionID: String
    /// When > 0, return only the most recent `limit` messages.
    public var limit: Int?
    public init(sessionID: String, limit: Int? = nil) {
        self.sessionID = sessionID
        self.limit = limit
    }
    enum CodingKeys: String, CodingKey {
        case sessionID = "session_id"
        case limit
    }
}

/// A single message in a conversation / inbox. Mirrors
/// `protocol.ConversationMessage` (the daemon's stored message shape on the
/// wire). `Identifiable`/`Hashable` so SwiftUI lists can render it directly.
public struct ConversationMessage: Codable, Sendable, Identifiable, Hashable {
    public var id: String
    public var seq: Int64
    public var stream: String
    public var senderID: String
    public var senderName: String?
    public var body: String
    public var threadID: String?
    public var replyTo: String?
    /// When true, the sender does not expect a reply.
    public var noReply: Bool?
    public var createdAt: String
    /// Marks an automated daemon-authored notification (PR/CI notices) rather
    /// than a session/user message (issue #887).
    public var system: Bool?

    public init(id: String, seq: Int64, stream: String, senderID: String,
                senderName: String? = nil, body: String, threadID: String? = nil,
                replyTo: String? = nil, noReply: Bool? = nil,
                createdAt: String, system: Bool? = nil) {
        self.id = id
        self.seq = seq
        self.stream = stream
        self.senderID = senderID
        self.senderName = senderName
        self.body = body
        self.threadID = threadID
        self.replyTo = replyTo
        self.noReply = noReply
        self.createdAt = createdAt
        self.system = system
    }

    enum CodingKeys: String, CodingKey {
        case id
        case seq
        case stream
        case senderID = "sender_id"
        case senderName = "sender_name"
        case body
        case threadID = "thread_id"
        case replyTo = "reply_to"
        case noReply = "no_reply"
        case createdAt = "created_at"
        case system
    }
}

/// `msg_conversation_list` — the daemon's reply to `msg_conversation`.
/// Mirrors `protocol.MsgConversationListMsg`.
public struct MsgConversationListMsg: Codable, Sendable {
    public var messages: [ConversationMessage]
    public init(messages: [ConversationMessage] = []) { self.messages = messages }
}

/// `msg_ack` — acknowledge (mark read) all messages in a stream for a
/// subscriber. The GUI acks a session's inbox on the session's behalf
/// (`stream: "inbox:<id>"`, `subscriber: <id>`). Mirrors `protocol.MsgAckMsg`.
public struct MsgAckMsg: Codable, Sendable {
    public var stream: String
    public var subscriber: String
    public init(stream: String, subscriber: String) {
        self.stream = stream
        self.subscriber = subscriber
    }
}

// MARK: - Config viewer (#904)

/// `config_response` — the daemon's effective (merged) configuration rendered as
/// TOML plus a unified diff against the built-in defaults, for the read-only
/// config viewer in the GUI Settings. `config` itself has no payload (EmptyMsg).
public struct ConfigResponseMsg: Codable, Sendable {
    /// The fully-merged configuration as TOML (what `gr config show` prints).
    public var effectiveTOML: String
    /// Unified diff (defaults → effective). Empty when the config matches defaults.
    public var diffFromDefaults: String
    /// The config file the daemon loaded (informational; may be absent).
    public var configPath: String?
    /// Whether a config file was present; false means running on pure defaults.
    public var configExists: Bool

    public init(effectiveTOML: String, diffFromDefaults: String,
                configPath: String? = nil, configExists: Bool) {
        self.effectiveTOML = effectiveTOML
        self.diffFromDefaults = diffFromDefaults
        self.configPath = configPath
        self.configExists = configExists
    }

    enum CodingKeys: String, CodingKey {
        case effectiveTOML = "effective_toml"
        case diffFromDefaults = "diff_from_defaults"
        case configPath = "config_path"
        case configExists = "config_exists"
    }
}

// MARK: - Agent catalog (#1234)

/// One configured agent in the daemon's catalog. `name` is the `[agents.<name>]`
/// key used verbatim as the `--agent` value; `command` is the launch command
/// (informational, may be empty).
public struct AgentCatalogEntry: Codable, Sendable, Identifiable, Hashable {
    public var name: String
    public var command: String?
    public var infoKeys: [String]?

    public var id: String { name }

    public init(name: String, command: String? = nil, infoKeys: [String]? = nil) {
        self.name = name
        self.command = command
        self.infoKeys = infoKeys
    }

    enum CodingKeys: String, CodingKey {
        case name
        case command
        case infoKeys = "info_keys"
    }
}

/// `agent_catalog_response` — the daemon's effective agent catalog (sorted by
/// name) plus the configured `default_agent`, so GUI pickers present exactly the
/// agents the daemon has configured and preselect the right default instead of
/// hardcoding the list. `agent_catalog` itself has no payload (EmptyMsg).
public struct AgentCatalogResponseMsg: Codable, Sendable {
    public var agents: [AgentCatalogEntry]
    public var defaultAgent: String

    public init(agents: [AgentCatalogEntry], defaultAgent: String) {
        self.agents = agents
        self.defaultAgent = defaultAgent
    }

    enum CodingKeys: String, CodingKey {
        case agents
        case defaultAgent = "default_agent"
    }
}

// MARK: - Diagnostics / health (#904)

/// Aggregate fleet counts. On the Go side (`FleetSummary`) this is embedded in
/// both `DiagnosticsMsg` and `StatusResponseMsg`; the remote boundary also
/// derives it app-side from the session list (the daemon has no dedicated
/// per-session `status` RPC over the wire), hence the defaulted initializer.
public struct DependencyHealthSummary: Codable, Hashable, Sendable {
    public var name: String
    public var severity: String
    public var stale: Bool?

    public init(name: String, severity: String, stale: Bool? = nil) {
        self.name = name
        self.severity = severity
        self.stale = stale
    }
}

public struct FleetSummary: Codable, Hashable, Sendable {
    public var total: Int
    public var active: Int
    public var ready: Int
    public var errored: Int
    public var stopped: Int
    public var jailedComments: Int?
    public var jailedNewestAuthor: String?
    public var jailedNewestRepo: String?
    public var jailedNewestPR: Int?
    public var orchestratorAttention: String?
    public var dependencyHealth: [DependencyHealthSummary]?
    public var dependencyHealthSeverity: String?
    public var dependencyHealthStale: Bool?

    public init(total: Int = 0, active: Int = 0, ready: Int = 0,
                errored: Int = 0, stopped: Int = 0,
                jailedComments: Int? = nil, jailedNewestAuthor: String? = nil,
                jailedNewestRepo: String? = nil, jailedNewestPR: Int? = nil,
                orchestratorAttention: String? = nil,
                dependencyHealth: [DependencyHealthSummary]? = nil,
                dependencyHealthSeverity: String? = nil,
                dependencyHealthStale: Bool? = nil) {
        self.total = total
        self.active = active
        self.ready = ready
        self.errored = errored
        self.stopped = stopped
        self.jailedComments = jailedComments
        self.jailedNewestAuthor = jailedNewestAuthor
        self.jailedNewestRepo = jailedNewestRepo
        self.jailedNewestPR = jailedNewestPR
        self.orchestratorAttention = orchestratorAttention
        self.dependencyHealth = dependencyHealth
        self.dependencyHealthSeverity = dependencyHealthSeverity
        self.dependencyHealthStale = dependencyHealthStale
    }

    enum CodingKeys: String, CodingKey {
        case total
        case active
        case ready
        case errored
        case stopped
        case jailedComments = "jailed_comments"
        case jailedNewestAuthor = "jailed_newest_author"
        case jailedNewestRepo = "jailed_newest_repo"
        case jailedNewestPR = "jailed_newest_pr"
        case orchestratorAttention = "orchestrator_attention"
        case dependencyHealth = "dependency_health"
        case dependencyHealthSeverity = "dependency_health_severity"
        case dependencyHealthStale = "dependency_health_stale"
    }
}

/// `diagnostics` — the daemon's health snapshot for the GUI diagnostics panel
/// (the doctor-equivalent). `diagnostics` itself has no request payload.
public struct DiagnosticsMsg: Codable, Sendable {
    public var daemonPID: Int
    public var daemonVersion: String?
    public var daemonCommit: String?
    public var daemonUptime: String
    public var terminalBackend: String?
    public var fleet: FleetSummary
    public var sessions: [SessionDiagnostic]
    public var deletedSessionIDs: [String]?
    public var scrollback: ScrollbackDiagnostic
    public var messages: MessagesDiagnostic

    public init(daemonPID: Int, daemonVersion: String? = nil, daemonCommit: String? = nil, daemonUptime: String,
                terminalBackend: String? = nil,
                fleet: FleetSummary, sessions: [SessionDiagnostic],
                deletedSessionIDs: [String]? = nil,
                scrollback: ScrollbackDiagnostic, messages: MessagesDiagnostic) {
        self.daemonPID = daemonPID
        self.daemonVersion = daemonVersion
        self.daemonCommit = daemonCommit
        self.daemonUptime = daemonUptime
        self.terminalBackend = terminalBackend
        self.fleet = fleet
        self.sessions = sessions
        self.deletedSessionIDs = deletedSessionIDs
        self.scrollback = scrollback
        self.messages = messages
    }

    enum CodingKeys: String, CodingKey {
        case daemonPID = "daemon_pid"
        case daemonVersion = "daemon_version"
        case daemonCommit = "daemon_commit"
        case daemonUptime = "daemon_uptime"
        case terminalBackend = "terminal_backend"
        case fleet
        case sessions
        case deletedSessionIDs = "deleted_session_ids"
        case scrollback
        case messages
    }
}

/// Per-session health facts the diagnostics panel derives findings from.
public struct SessionDiagnostic: Codable, Sendable, Identifiable, Hashable {
    public var id: String
    public var name: String
    public var status: String
    public var agentStatus: String?
    public var pid: Int?
    public var pidAlive: Bool
    public var hasPTY: Bool?
    public var worktreePath: String?
    public var worktreeExists: Bool
    public var configStale: Bool
    public var hookStale: Bool
    public var scrollbackBytes: Int
    public var scrollbackMax: Int
    public var saturated: Bool
    public var hasToken: Bool

    public init(id: String, name: String, status: String, agentStatus: String? = nil,
                pid: Int? = nil, pidAlive: Bool, hasPTY: Bool? = nil,
                worktreePath: String? = nil, worktreeExists: Bool,
                configStale: Bool, hookStale: Bool,
                scrollbackBytes: Int, scrollbackMax: Int, saturated: Bool, hasToken: Bool) {
        self.id = id
        self.name = name
        self.status = status
        self.agentStatus = agentStatus
        self.pid = pid
        self.pidAlive = pidAlive
        self.hasPTY = hasPTY
        self.worktreePath = worktreePath
        self.worktreeExists = worktreeExists
        self.configStale = configStale
        self.hookStale = hookStale
        self.scrollbackBytes = scrollbackBytes
        self.scrollbackMax = scrollbackMax
        self.saturated = saturated
        self.hasToken = hasToken
    }

    enum CodingKeys: String, CodingKey {
        case id
        case name
        case status
        case agentStatus = "agent_status"
        case pid
        case pidAlive = "pid_alive"
        case hasPTY = "has_pty"
        case worktreePath = "worktree_path"
        case worktreeExists = "worktree_exists"
        case configStale = "config_stale"
        case hookStale = "hook_stale"
        case scrollbackBytes = "scrollback_bytes"
        case scrollbackMax = "scrollback_max"
        case saturated
        case hasToken = "has_token"
    }
}

public struct ScrollbackDiagnostic: Codable, Sendable, Hashable {
    public var totalFiles: Int
    public var totalBytes: Int
    public var saturatedCount: Int

    public init(totalFiles: Int, totalBytes: Int, saturatedCount: Int) {
        self.totalFiles = totalFiles
        self.totalBytes = totalBytes
        self.saturatedCount = saturatedCount
    }

    enum CodingKeys: String, CodingKey {
        case totalFiles = "total_files"
        case totalBytes = "total_bytes"
        case saturatedCount = "saturated_count"
    }
}

public struct MessagesDiagnostic: Codable, Sendable, Hashable {
    public var totalStreams: Int
    public var totalMessages: Int

    public init(totalStreams: Int, totalMessages: Int) {
        self.totalStreams = totalStreams
        self.totalMessages = totalMessages
    }

    enum CodingKeys: String, CodingKey {
        case totalStreams = "total_streams"
        case totalMessages = "total_messages"
    }
}

// MARK: - Empty-payload requests

/// `list` takes no payload. Used as an explicit "no payload" marker.
public struct EmptyMsg: Codable, Sendable {
    public init() {}
}
