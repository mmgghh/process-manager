package access

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func startActionScriptedClient(t *testing.T, result any) (*Client, *scriptedServer) {
	t.Helper()
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	grant := ScopeGrant{
		Session:    "action-session",
		Kind:       ScopeAction,
		ExpiresAt:  now.Add(2 * time.Minute),
		Operations: OperationsForKind(ScopeAction),
	}
	return startScriptedServer(t, func(env Envelope) (any, *RemoteError, *testStream, bool) {
		switch env.Method {
		case MethodPing:
			return PingResult{Version: ProtocolVersion, HelperVersion: "test"}, nil, nil, false
		case MethodOpen:
			req, err := DecodeScopeRequest(env.Params)
			if err != nil || req.Kind != ScopeAction || req.Action == nil {
				return nil, &RemoteError{Code: CodeInvalidParams, Message: "bad open"}, nil, false
			}
			return grant, nil, nil, false
		case MethodActionExecute:
			return result, nil, nil, false
		case MethodClose:
			return CloseResult{Closed: true}, nil, nil, false
		default:
			return nil, &RemoteError{Code: CodeUnknownMethod, Message: "unknown method"}, nil, false
		}
	})
}

func TestClientExecuteActionUsesSessionAndNoParams(t *testing.T) {
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	want := model.ActionResult{
		Kind:       model.ActionSignalProcess,
		State:      model.Measured,
		Accepted:   true,
		Sent:       true,
		ObservedAt: now,
		Presence:   model.ProcessPresence{State: model.Measured, ObservedAt: now},
	}
	client, server := startActionScriptedClient(t, want)
	ctx := context.Background()
	if _, err := client.Ping(ctx); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	opened, err := client.Open(ctx, validActionScopeRequest())
	if err != nil {
		t.Fatalf("Open action scope: %v", err)
	}
	if opened.Kind != ScopeAction || opened.Session != "action-session" {
		t.Fatalf("action grant = %+v", opened)
	}
	got, err := client.ExecuteAction(ctx)
	if err != nil {
		t.Fatalf("ExecuteAction: %v", err)
	}
	if got.Kind != want.Kind || got.State != want.State || got.Accepted != want.Accepted ||
		got.Sent != want.Sent || !got.ObservedAt.Equal(want.ObservedAt) ||
		got.Presence.State != want.Presence.State {
		t.Fatalf("ExecuteAction result = %+v, want %+v", got, want)
	}
	_ = client.Close()

	var actionEnvelope *Envelope
	for _, env := range server.envelopes() {
		if env.Method == MethodActionExecute {
			copyEnv := env
			actionEnvelope = &copyEnv
		}
	}
	if actionEnvelope == nil {
		t.Fatal("action.execute request was not recorded")
	}
	if actionEnvelope.Session != "action-session" {
		t.Fatalf("action.execute session = %q, want action-session", actionEnvelope.Session)
	}
	if len(actionEnvelope.Params) != 0 {
		t.Fatalf("action.execute params = %s, want empty", actionEnvelope.Params)
	}
}

func TestActionExecuteDecodesStrictResult(t *testing.T) {
	now := time.Date(2026, 12, 23, 1, 0, 0, 0, time.UTC)
	validRaw, err := json.Marshal(model.ActionResult{
		Kind:       model.ActionSignalProcess,
		State:      model.Measured,
		Accepted:   true,
		Sent:       true,
		ObservedAt: now,
		Presence:   model.ProcessPresence{State: model.Measured, ObservedAt: now},
	})
	if err != nil {
		t.Fatalf("marshal valid action result: %v", err)
	}
	validClient, _ := startActionScriptedClient(t, json.RawMessage(validRaw))
	defer validClient.Close()
	ctx := context.Background()
	if _, err := validClient.Open(ctx, validActionScopeRequest()); err != nil {
		t.Fatalf("Open valid action: %v", err)
	}
	valid, err := validClient.ExecuteAction(ctx)
	if err != nil || valid.Kind != model.ActionSignalProcess || !valid.Accepted || !valid.Sent {
		t.Fatalf("valid strict result = %+v, %v", valid, err)
	}

	rawCases := []struct {
		name string
		raw  string
	}{
		{"unknown field", `{"Kind":"signal_process","State":0,"Presence":{"State":0},"Extra":1}`},
		{"unknown nested field", `{"Kind":"signal_process","State":0,"Presence":{"State":0,"Extra":1}}`},
		{"malformed state", `{"Kind":"signal_process","State":99,"Presence":{"State":0}}`},
		{"malformed state type", `{"Kind":"signal_process","State":"bad","Presence":{"State":0}}`},
		{"invalid kind", `{"Kind":"bogus","State":0,"Presence":{"State":0}}`},
		{"invalid presence state", `{"Kind":"signal_process","State":0,"Presence":{"State":99}}`},
		{"incomplete presence with id", `{"Kind":"signal_process","State":0,"Presence":{"State":6,"Present":{"boot_id":"boot-1","pid":1234,"start_ticks":100}}}`},
		{"denied presence with id", `{"Kind":"signal_process","State":0,"Presence":{"State":3,"Present":{"boot_id":"boot-1","pid":1234,"start_ticks":100}}}`},
		{"measured presence invalid id", `{"Kind":"signal_process","State":0,"Presence":{"State":0,"Present":{"boot_id":"boot-1","pid":0,"start_ticks":100}}}`},
	}
	for _, tc := range rawCases {
		t.Run(tc.name, func(t *testing.T) {
			client, _ := startActionScriptedClient(t, json.RawMessage(tc.raw))
			defer client.Close()
			ctx := context.Background()
			if _, err := client.Open(ctx, validActionScopeRequest()); err != nil {
				t.Fatalf("Open: %v", err)
			}
			res, err := client.ExecuteAction(ctx)
			if err == nil {
				t.Fatalf("malformed action result accepted: %+v", res)
			}
			if code := ErrorCode(err); code != CodeInvalidResponse {
				t.Fatalf("malformed result error code = %q (%v), want invalid_response", code, err)
			}
		})
	}
}

func TestFakeLauncherServesActionScopeOneShot(t *testing.T) {
	launcher := NewFakeLauncher(FakeAllow)
	client, err := launcher.Open(context.Background(), validActionScopeRequest(), nil)
	if err != nil {
		t.Fatalf("FakeLauncher.Open(action): %v", err)
	}
	defer client.Close()
	grant, ok := client.Grant()
	if !ok || grant.Kind != ScopeAction || len(grant.Operations) != 3 {
		t.Fatalf("fake action grant = %+v, %v", grant, ok)
	}
	result, err := client.ExecuteAction(context.Background())
	if err != nil {
		t.Fatalf("fake ExecuteAction: %v", err)
	}
	if err := result.Validate(); err != nil {
		t.Fatalf("fake action result invalid: %v", err)
	}
	if result.Kind != model.ActionSignalProcess || !result.Accepted || !result.Sent {
		t.Fatalf("fake action result = %+v", result)
	}
	if _, err := client.ExecuteAction(context.Background()); ErrorCode(err) != CodeSessionClosed {
		t.Fatalf("second fake ExecuteAction error = %v, want session_closed", err)
	}
}
