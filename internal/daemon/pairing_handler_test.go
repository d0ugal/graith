package daemon

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/d0ugal/graith/internal/protocol"
)

// remoteConn drives HandleConnection with a remote (tailnet) origin over an
// in-memory pipe, for exercising the pairing / proof-of-possession / Gate-A
// flow end to end at the handler level.
type remoteConn struct {
	conn   net.Conn
	reader *protocol.FrameReader
	writer *protocol.FrameWriter
}

func newRemoteConn(t *testing.T, sm *SessionManager, identity TailnetIdentity) *remoteConn {
	t.Helper()

	client, server := net.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})

	go func() {
		defer close(done)

		HandleConnection(ctx, server, ConnOrigin{
			Remote:       true,
			Identity:     &identity,
			RemoteTLSPin: sm.RemoteTLSPin(),
		}, sm, sm.log)
	}()

	t.Cleanup(func() {
		cancel()

		_ = client.Close()
		_ = server.Close()

		<-done
	})

	return &remoteConn{
		conn:   client,
		reader: protocol.NewFrameReader(client),
		writer: protocol.NewFrameWriter(client),
	}
}

func TestPairResponseWriteIsOwnedByMutationDrain(t *testing.T) {
	sm := newPairingSM(t)
	pub, _, _ := ed25519.GenerateKey(nil)
	rc := newRemoteConn(t, sm, TailnetIdentity{User: "speir@example.com", Node: "ben"})
	rc.handshake(t, sm)
	rc.send(t, "pair_request", protocol.PairRequestMsg{
		DeviceLabel: "bairn", DevicePubKey: base64.StdEncoding.EncodeToString(pub),
	}, "")

	var requestID string

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if pending, _ := sm.ListPairings(); len(pending) == 1 {
			requestID = pending[0].RequestID
			break
		}

		time.Sleep(5 * time.Millisecond)
	}

	if requestID == "" {
		t.Fatal("pending pairing never appeared")
	}
	// Seeing the pending request alone is insufficient: AddPendingPairing runs
	// before the handler admits the background delivery mutation. A subsequent
	// handshake proves pair_request dispatch completed and the read loop resumed.
	rc.handshake(t, sm)

	if _, _, err := sm.ApprovePairing(requestID, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	// net.Pipe has no buffering: until the client reads, pair_response remains
	// inside the tracked writer and the delivery mutation must stay admitted.
	if err := sm.beginUpgradeReservation(); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(sm.endUpgradeReservation)

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	err := sm.waitMutationIdle(ctx)

	cancel()

	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("mutation drain crossed blocked pair_response write: %v", err)
	}

	if env := rc.read(t); env.Type != "pair_response" {
		t.Fatalf("response type = %q", env.Type)
	}

	ctx, cancel = context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := sm.waitMutationIdle(ctx); err != nil {
		t.Fatalf("delivery mutation did not release after response write: %v", err)
	}
}

func TestPairResponseWriteFailureRollsBackPersistedDevice(t *testing.T) {
	sm := newPairingSM(t)
	pub, _, _ := ed25519.GenerateKey(nil)
	rc := newRemoteConn(t, sm, TailnetIdentity{User: "speir@example.com", Node: "ben"})
	rc.handshake(t, sm)
	rc.send(t, "pair_request", protocol.PairRequestMsg{
		DeviceLabel: "bairn", DevicePubKey: base64.StdEncoding.EncodeToString(pub),
	}, "")

	var requestID string

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if pending, _ := sm.ListPairings(); len(pending) == 1 {
			requestID = pending[0].RequestID
			break
		}

		time.Sleep(5 * time.Millisecond)
	}

	if requestID == "" {
		t.Fatal("pending pairing never appeared")
	}

	deviceID, token, err := sm.ApprovePairing(requestID, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	_ = rc.conn.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	if err := sm.waitMutationIdle(ctx); err != nil {
		t.Fatal(err)
	}

	sm.mu.RLock()
	device := sm.DeviceForToken(token)
	_, persisted := sm.state.PairedDevices[deviceID]
	sm.mu.RUnlock()

	if device != nil || persisted {
		t.Fatal("failed pair_response left an unusable persisted device")
	}
}

func (rc *remoteConn) send(t *testing.T, msgType string, payload any, token string) {
	t.Helper()

	var (
		data []byte
		err  error
	)

	if token != "" {
		data, err = protocol.EncodeControlWithToken(msgType, payload, token)
	} else {
		data, err = protocol.EncodeControl(msgType, payload)
	}

	if err != nil {
		t.Fatal(err)
	}

	if err := rc.writer.WriteFrame(protocol.ChannelControl, data); err != nil {
		t.Fatal(err)
	}
}

func (rc *remoteConn) read(t *testing.T) protocol.Envelope {
	t.Helper()

	for {
		frame, err := rc.reader.ReadFrame()
		if err != nil {
			t.Fatalf("read frame: %v", err)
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

func (rc *remoteConn) readResult() (protocol.Envelope, error) {
	for {
		frame, err := rc.reader.ReadFrame()
		if err != nil {
			return protocol.Envelope{}, err
		}

		if frame.Channel == protocol.ChannelControl {
			return protocol.DecodeControl(frame.Payload)
		}
	}
}

func (rc *remoteConn) handshake(t *testing.T, sm *SessionManager) protocol.AuthChallengeMsg {
	t.Helper()

	rc.send(t, "handshake", protocol.HandshakeMsg{Version: protocol.Version, Profile: sm.paths.Profile}, "")

	if env := rc.read(t); env.Type != "handshake_ok" {
		t.Fatalf("expected handshake_ok, got %q", env.Type)
	}

	// Remote connections then receive a PoP challenge.
	env := rc.read(t)
	if env.Type != "auth_challenge" {
		t.Fatalf("expected auth_challenge, got %q", env.Type)
	}

	var ch protocol.AuthChallengeMsg
	if err := protocol.DecodePayload(env, &ch); err != nil {
		t.Fatal(err)
	}

	return ch
}

// TestPairRequestDeliversTokenOnApproval covers the blocking pair_request flow:
// a new remote device requests pairing, a local user approves it, and the
// device receives the minted token over its held-open connection.
func TestPairRequestDeliversTokenOnApproval(t *testing.T) {
	sm := newPairingSM(t)
	pub, _, _ := ed25519.GenerateKey(nil)
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	rc := newRemoteConn(t, sm, TailnetIdentity{User: "speir@example.com", Node: "ben"})
	rc.handshake(t, sm) // consumes handshake_ok + auth_challenge

	rc.send(t, "pair_request", protocol.PairRequestMsg{DeviceLabel: "bairn", DevicePubKey: pubB64}, "")

	// The handler is now blocked awaiting approval. Find the pending request and
	// approve it locally, which delivers the credentials to the blocked conn.
	var rid string

	deadline := time.Now().Add(2 * time.Second)

	for time.Now().Before(deadline) {
		if pending, _ := sm.ListPairings(); len(pending) == 1 {
			rid = pending[0].RequestID
			break
		}

		time.Sleep(5 * time.Millisecond)
	}

	if rid == "" {
		t.Fatal("pending pairing never appeared")
	}

	wantDevice, wantToken, err := sm.ApprovePairing(rid, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	env := rc.read(t)
	if env.Type != "pair_response" {
		t.Fatalf("expected pair_response, got %q", env.Type)
	}

	var pr protocol.PairResponseMsg
	if err := protocol.DecodePayload(env, &pr); err != nil {
		t.Fatal(err)
	}

	if pr.DeviceID != wantDevice || pr.ClientToken != wantToken {
		t.Errorf("pair_response = {%s,%s}, want {%s,%s}", pr.DeviceID, pr.ClientToken, wantDevice, wantToken)
	}

	if pr.ClientToken == "" {
		t.Error("pair_response carried an empty client token")
	}
}

// TestProofOfPossessionUnlocksRemoteHuman covers the PoP handshake: a paired
// device signs the daemon's challenge, and only then may it reach a
// roleRemoteHuman message like `list`.
func TestProofOfPossessionUnlocksRemoteHuman(t *testing.T) {
	sm := newPairingSM(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	pubB64 := base64.StdEncoding.EncodeToString(pub)
	id := TailnetIdentity{User: "speir@example.com", Node: "ben"}

	rid, _, _, err := sm.AddPendingPairing("bairn", pubB64, id, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	_, token, err := sm.ApprovePairing(rid, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	rc := newRemoteConn(t, sm, id)
	ch := rc.handshake(t, sm)

	// Before PoP, a privileged message is rejected by Gate A.
	rc.send(t, "list", struct{}{}, token)

	if env := rc.read(t); env.Type != "error" {
		t.Fatalf("list before PoP: expected error, got %q", env.Type)
	}

	// Sign the challenge (bound to the daemon's TLS pin, issue #886) and present
	// proof.
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, protocol.PoPSigningInput(ch.Nonce, sm.RemoteTLSPin())))
	rc.send(t, "auth_proof", protocol.AuthProofMsg{Signature: sig}, token)

	if env := rc.read(t); env.Type != "auth_ok" {
		t.Fatalf("expected auth_ok after valid proof, got %q", env.Type)
	}

	// Now `list` succeeds (roleRemoteHuman).
	rc.send(t, "list", struct{}{}, token)

	if env := rc.read(t); env.Type != "session_list" {
		t.Fatalf("list after PoP: expected session_list, got %q", env.Type)
	}
}

func TestProofOfPossessionUsesConnectionTLSGeneration(t *testing.T) {
	sm := newPairingSM(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	id := TailnetIdentity{User: "speir@example.com", Node: "ben"}

	rid, _, _, err := sm.AddPendingPairing("bairn", base64.StdEncoding.EncodeToString(pub), id, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	_, token, err := sm.ApprovePairing(rid, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	connectionPin := sm.RemoteTLSPin()
	rc := newRemoteConn(t, sm, id)
	ch := rc.handshake(t, sm)

	// Simulate publication of a different TLS generation after this connection
	// was accepted. PoP must remain bound to the cert actually terminating this
	// connection, never the mutable daemon-global pin.
	sm.mu.Lock()
	sm.remoteTLSPin = "canny-new-generation-pin"
	sm.mu.Unlock()

	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, protocol.PoPSigningInput(ch.Nonce, connectionPin)))
	rc.send(t, "auth_proof", protocol.AuthProofMsg{Signature: sig}, token)

	if env := rc.read(t); env.Type != "auth_ok" {
		t.Fatalf("proof bound to connection generation = %q, want auth_ok", env.Type)
	}
}

// TestRemoteRoleNoneGateADenies confirms an unpaired remote connection cannot
// reach anything outside the pairing lane, and that pairing approval is
// local-only.
func TestRemoteRoleNoneGateADenies(t *testing.T) {
	sm := newPairingSM(t)
	rc := newRemoteConn(t, sm, TailnetIdentity{User: "speir@example.com", Node: "ben"})
	rc.handshake(t, sm)

	// roleNone remote: list is denied.
	rc.send(t, "list", struct{}{}, "")

	if env := rc.read(t); env.Type != "error" {
		t.Errorf("roleNone list: expected error, got %q", env.Type)
	}

	// pair_approve is local-only — denied over remote even before auth.
	rc.send(t, "pair_approve", protocol.PairApproveMsg{RequestID: "whatever"}, "")

	if env := rc.read(t); env.Type != "error" {
		t.Errorf("remote pair_approve: expected error, got %q", env.Type)
	}
}

// TestRemoteHandshakePairingUnaffectedByHumanToken checks that provisioning a
// human token — which a served daemon always has, and which is what triggers
// PR #1066's local handshake auth-gate exemption — does not disturb the remote
// pairing handshake: a remote tokenless handshake still gets handshake_ok +
// auth_challenge, exactly as before.
//
// Note this asserts the observable remote wire behaviour, not the underlying
// reason it is safe. The handshake exemption at handler.go
// (`authErr != nil && msg.Type != "handshake"`) applies regardless of origin, so
// it is a no-op for remote only because resolveAuth never returns a non-nil error
// for a remote connection. That narrower invariant is locked directly by
// TestResolveAuth_RemoteNoPoPIsRoleNone (and the remote-mismatch cases) in
// auth_test.go, which assert err == nil for an unpaired remote.
func TestRemoteHandshakePairingUnaffectedByHumanToken(t *testing.T) {
	sm := newPairingSM(t)

	sm.mu.Lock()
	sm.humanToken = "human-thrawn"
	sm.mu.Unlock()

	rc := newRemoteConn(t, sm, TailnetIdentity{User: "speir@example.com", Node: "ben"})

	rc.send(t, "handshake", protocol.HandshakeMsg{Version: protocol.Version, Profile: sm.paths.Profile}, "")

	if env := rc.read(t); env.Type != "handshake_ok" {
		t.Fatalf("remote tokenless handshake with a human token set: expected handshake_ok, got %q", env.Type)
	}

	if env := rc.read(t); env.Type != "auth_challenge" {
		t.Fatalf("remote handshake: expected auth_challenge second frame, got %q", env.Type)
	}
}

// TestRemoteGuestReadOnlyEndToEnd: a device paired while require_pairing=false
// (roleRemoteGuest) can observe but not mutate, end to end over the wire.
func TestRemoteGuestReadOnlyEndToEnd(t *testing.T) {
	sm := newPairingSM(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	id := TailnetIdentity{User: "speir@example.com", Node: "ben"}

	rid, _, _, err := sm.AddPendingPairing("bairn", base64.StdEncoding.EncodeToString(pub), id, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	_, token, err := sm.ApprovePairing(rid, true, time.Now()) // readOnly → guest
	if err != nil {
		t.Fatal(err)
	}

	rc := newRemoteConn(t, sm, id)
	ch := rc.handshake(t, sm)

	rc.send(t, "auth_proof", protocol.AuthProofMsg{Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, protocol.PoPSigningInput(ch.Nonce, sm.RemoteTLSPin())))}, token)

	if env := rc.read(t); env.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %q", env.Type)
	}

	// Guest CAN read.
	rc.send(t, "list", struct{}{}, token)

	if env := rc.read(t); env.Type != "session_list" {
		t.Fatalf("guest list: expected session_list, got %q", env.Type)
	}

	// Guest CANNOT mutate.
	rc.send(t, "create", protocol.CreateMsg{Name: "braw"}, token)

	if env := rc.read(t); env.Type != "error" {
		t.Fatalf("guest create: expected error, got %q", env.Type)
	}
}

func TestPairApproveRejectsInactiveRemoteGeneration(t *testing.T) {
	h := newTestHarness(t)

	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}

	requestID, _, _, err := h.sm.AddPendingPairing(
		"bairn",
		base64.StdEncoding.EncodeToString(pub),
		TailnetIdentity{User: "speir@example.com", Node: "ben"},
		time.Now(),
	)
	if err != nil {
		t.Fatal(err)
	}

	// Model the fail-closed interval after a serving daemon invalidates its old
	// generation and before a replacement publishes a new TLS pin.
	h.sm.configReloadMu.Lock()
	h.sm.remote = &remoteController{}
	h.sm.configReloadMu.Unlock()

	h.sendControl(t, "pair_approve", protocol.PairApproveMsg{RequestID: requestID})
	h.expectError(t, "remote listener is unavailable")

	h.sm.mu.RLock()
	_, stillPending := h.sm.pendingPairings[requestID]
	paired := len(h.sm.state.PairedDevices)
	h.sm.mu.RUnlock()

	if !stillPending || paired != 0 {
		t.Fatalf("unavailable-generation approval mutated state: pending=%v paired=%d", stillPending, paired)
	}
}

// TestRevokeDropsLiveRemoteConnection: revoking a device force-closes its live
// authenticated connection (design §B.5), not just future ones.
func TestRevokeDropsLiveRemoteConnection(t *testing.T) {
	sm := newPairingSM(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	id := TailnetIdentity{User: "speir@example.com", Node: "ben"}

	rid, _, _, err := sm.AddPendingPairing("bairn", base64.StdEncoding.EncodeToString(pub), id, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	deviceID, token, err := sm.ApprovePairing(rid, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	rc := newRemoteConn(t, sm, id)
	ch := rc.handshake(t, sm)

	rc.send(t, "auth_proof", protocol.AuthProofMsg{Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, protocol.PoPSigningInput(ch.Nonce, sm.RemoteTLSPin())))}, token)

	if env := rc.read(t); env.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %q", env.Type)
	}

	// The connection is registered; revoking must force-close it.
	if _, err := sm.RevokeDevice(deviceID); err != nil {
		t.Fatal(err)
	}

	if _, err := rc.reader.ReadFrame(); err == nil {
		t.Error("expected the revoked connection to be force-closed (read should error)")
	}
}

// TestRemoteAllowlistReloadRevokesAuthenticatedConnection is the #1316
// regression for the startup allowlist snapshot. A connection that already
// completed WhoIs and PoP must lose access on its very next message.
func TestRemoteAllowlistReloadRevokesAuthenticatedConnection(t *testing.T) {
	sm := newPairingSM(t)
	pub, priv, _ := ed25519.GenerateKey(nil)
	id := TailnetIdentity{User: "speir@example.com", Node: "ben"}

	rid, _, _, err := sm.AddPendingPairing("bairn", base64.StdEncoding.EncodeToString(pub), id, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	_, token, err := sm.ApprovePairing(rid, false, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	rc := newRemoteConn(t, sm, id)
	ch := rc.handshake(t, sm)
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, protocol.PoPSigningInput(ch.Nonce, sm.RemoteTLSPin())))
	rc.send(t, "auth_proof", protocol.AuthProofMsg{Signature: sig}, token)

	if env := rc.read(t); env.Type != "auth_ok" {
		t.Fatalf("expected auth_ok, got %q", env.Type)
	}

	tightened := *sm.Config()
	tightened.Remote = cloneRemoteConfig(sm.Config().Remote)

	tightened.Remote.AllowTailnetUsers = []string{"canny@example.com"}
	if err := sm.applyConfig(&tightened); err != nil {
		t.Fatal(err)
	}

	rc.send(t, "list", struct{}{}, token)

	env, err := rc.readResult()
	if err != nil {
		// A proactive/runtime close is also a valid immediate revocation.
		return
	}

	if env.Type != "error" {
		t.Fatalf("message after allowlist removal = %q, want error or closed connection", env.Type)
	}
}

func TestRemoteAllowlistReloadExpansionAppliesToFutureConnections(t *testing.T) {
	sm := newPairingSM(t)
	denied := *sm.Config()
	denied.Remote = cloneRemoteConfig(sm.Config().Remote)

	denied.Remote.AllowTailnetUsers = []string{"canny@example.com"}
	if err := sm.applyConfig(&denied); err != nil {
		t.Fatal(err)
	}

	id := TailnetIdentity{User: "speir@example.com", Node: "ben"}
	rcDenied := newRemoteConn(t, sm, id)
	rcDenied.send(t, "handshake", protocol.HandshakeMsg{Version: protocol.Version, Profile: sm.paths.Profile}, "")

	if env := rcDenied.read(t); env.Type != "error" {
		t.Fatalf("future connection before expansion = %q, want error", env.Type)
	}

	expanded := denied
	expanded.Remote = cloneRemoteConfig(denied.Remote)

	expanded.Remote.AllowTailnetUsers = []string{"speir@example.com"}
	if err := sm.applyConfig(&expanded); err != nil {
		t.Fatal(err)
	}

	rcAllowed := newRemoteConn(t, sm, id)
	rcAllowed.handshake(t, sm)
}
