package protocol

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"testing"
)

var rawMessageType = reflect.TypeOf(json.RawMessage(nil))

// registeredTypes is one zero value per wire struct in messages.go. The payload
// fuzz targets are derived from it, and TestRegisteredTypesComplete keeps it in
// step with messages.go so a new wire struct cannot miss fuzz coverage.
var registeredTypes = []any{
	Envelope{},
	HandshakeMsg{},
	CreateMsg{},
	CodexOptions{},
	ForkMsg{},
	MigrateMsg{},
	AttachMsg{},
	TerminalOwnedAttachSeedMsg{},
	TerminalInputModes{},
	TerminalHistoryMsg{},
	TerminalHistoryLineMsg{},
	AttachConvertMsg{},
	ConvertRequiredMsg{},
	DeleteMsg{},
	ListMsg{},
	RestoreMsg{},
	DeleteResultMsg{},
	RestoreResultMsg{},
	GCMsg{},
	GCOrphanInfo{},
	GCResultMsg{},
	UpdateMsg{},
	UpdateResultMsg{},
	SetStatusMsg{},
	StatusSetMsg{},
	StopMsg{},
	TypeMsg{},
	InterruptMsg{},
	ResumeMsg{},
	RestartMsg{},
	UpgradeMsg{},
	ResizeMsg{},
	LogsMsg{},
	WaitMsg{},
	WaitMatchedMsg{},
	MsgPubMsg{},
	MsgSubMsg{},
	MsgInboxMsg{},
	EventsSubMsg{},
	EventFollowMsg{},
	EventUnfollowMsg{},
	EventFollowingMsg{},
	EventFollowRuleInfo{},
	EventFollowingResponseMsg{},
	EventMsg{},
	MsgAckMsg{},
	MsgTopicsMsg{},
	MsgConversationMsg{},
	ConversationMessage{},
	MsgConversationListMsg{},
	JailedCommentInfo{},
	MsgJailListMsg{},
	MsgJailListResponse{},
	MsgJailShowMsg{},
	MsgJailShowResponse{},
	MsgJailReleaseMsg{},
	MsgJailReleaseResponse{},
	NotifyMsg{},
	NotifyResponse{},
	OrchestratorAttentionMsg{},
	OrchestratorAttentionResponse{},
	StatusReportMsg{},
	HandshakeOkMsg{},
	HandshakeErrMsg{},
	SessionListMsg{},
	SessionInfo{},
	PRInfo{},
	CIInfo{},
	TokenInfo{},
	SearchMsg{},
	SearchMatchRange{},
	SearchResult{},
	SearchUnsupportedAgent{},
	SearchResponseMsg{},
	IncludedRepoInfo{},
	DetachedMsg{},
	ErrorMsg{},
	ReloadedMsg{},
	ScreenPreviewMsg{},
	ScreenPreviewResponseMsg{},
	ScreenSnapshotMsg{},
	ScreenSnapshotRowMsg{},
	ScreenSnapshotResponseMsg{},
	StatusRequestMsg{},
	AgentCatalogMsg{},
	AgentCatalogEntry{},
	AgentCatalogResponseMsg{},
	AgentInfoMsg{},
	AgentInfoCacheMetadata{},
	AgentInfoModel{},
	AgentInfoResult{},
	AgentInfoResponseMsg{},
	DiagnosticsMsg{},
	SessionDiagnostic{},
	TriggerDiagnostic{},
	WatcherDiagnostic{},
	WatcherBindingDiagnostic{},
	PurgeDiagnostic{},
	PRPushDiagnostic{},
	ScrollbackDiagnostic{},
	MessagesDiagnostic{},
	DependencyHealthSummary{},
	DependencyStatusMsg{},
	DependencyStatusService{},
	DependencyStatusResponseMsg{},
	FleetSummary{},
	StatusResponseMsg{},
	ScenarioStartMsg{},
	TriggerConfig{},
	ScheduleConfig{},
	WatchConfig{},
	GCXConfig{},
	CompletionConfig{},
	ActionConfig{},
	DeliverConfig{},
	TrackerConfig{},
	TriggerPolicy{},
	SandboxConfig{},
	SandboxNetworkConfig{},
	ScenarioLifecycleConfig{},
	ScenarioPolicyInput{},
	ScenarioMemberPolicyInput{},
	ScenarioSessionInput{},
	ScenarioResultSpec{},
	ScenarioResultInfo{},
	ScenarioResultPublishMsg{},
	ScenarioResultPublishResponse{},
	ScenarioStopMsg{},
	ScenarioDeleteMsg{},
	ScenarioStatusMsg{},
	ScenarioListMsg{},
	ScenarioRecord{},
	ScenarioRenderInfo{},
	ScenarioRenderIdentityInfo{},
	ScenarioRenderMemberInfo{},
	ScenarioRenderReferenceInfo{},
	ScenarioPolicyInfo{},
	ScenarioMemberPolicyInfo{},
	ScenarioSessionInfo{},
	ScenarioCompletionActionInfo{},
	ScenarioCleanupInfo{},
	ScenarioStatusResponse{},
	ScenarioListResponse{},
	TriggerListMsg{},
	TriggerStatusMsg{},
	TriggerRunMsg{},
	TriggerPauseMsg{},
	TriggerBindingDetail{},
	TriggerRecord{},
	TriggerListResponse{},
	TriggerStatusResponse{},
	ScenarioResumeMsg{},
	ScenarioAddMsg{},
	TodoItemInfo{},
	TodoScope{},
	TodoAddMsg{},
	TodoListMsg{},
	TodoListResponse{},
	TodoClaimMsg{},
	TodoClaimResponse{},
	TodoUpdateMsg{},
	TodoTransitionMsg{},
	TodoAssignMsg{},
	TodoRemoveMsg{},
	TodoExportMsg{},
	TodoExportResponse{},
	TodoResponse{},
	PairRequestMsg{},
	PairResponseMsg{},
	PairApproveMsg{},
	PairListResponseMsg{},
	PairPending{},
	PairedDeviceInfo{},
	PairRevokeMsg{},
	AuthChallengeMsg{},
	AuthProofMsg{},
}

// TestRegisteredTypesComplete parses messages.go and fails if any exported
// struct is missing from registeredTypes, or if a stale entry lingers.
func TestRegisteredTypesComplete(t *testing.T) {
	declared := exportedStructsInMessagesGo(t)

	registered := map[string]bool{}
	for _, v := range registeredTypes {
		registered[structName(v)] = true
	}

	for name := range declared {
		if !registered[name] {
			t.Errorf("struct %q is declared in messages.go but missing from registeredTypes", name)
		}
	}

	for name := range registered {
		if !declared[name] {
			t.Errorf("registeredTypes has %q with no matching struct in messages.go", name)
		}
	}
}

// exportedStructsInMessagesGo returns the set of exported struct type names
// declared in messages.go (the wire-protocol source of truth). It deliberately
// parses only messages.go: other files in the package hold non-payload structs
// (frame.go's Frame/FrameWriter/FrameReader) that are not wire messages and are
// not registered. A new wire struct must therefore live in messages.go to be
// caught here — the convention this whole file assumes.
func exportedStructsInMessagesGo(t *testing.T) map[string]bool {
	t.Helper()

	fset := token.NewFileSet()

	f, err := parser.ParseFile(fset, "messages.go", nil, 0)
	if err != nil {
		t.Fatalf("parse messages.go: %v", err)
	}

	structs := map[string]bool{}

	ast.Inspect(f, func(n ast.Node) bool {
		ts, ok := n.(*ast.TypeSpec)
		if !ok {
			return true
		}

		if _, ok := ts.Type.(*ast.StructType); !ok {
			return true
		}

		if !ts.Name.IsExported() {
			return true
		}

		structs[ts.Name.Name] = true

		return true
	})

	if len(structs) < 100 {
		t.Fatalf("only found %d exported structs in messages.go — parser likely broken", len(structs))
	}

	return structs
}

// structName returns the type name of a struct value.
func structName(v any) string {
	return reflect.TypeOf(v).Name()
}
