package access

import (
	"encoding/json"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

func testProcessID() model.ProcessID {
	return model.ProcessID{BootID: "boot-1", PID: 4242, StartTicks: 98765}
}

func testPortScope() model.PortScope {
	return model.PortScope{
		NetNSInode: 4026531840,
		Protocols:  []model.Transport{model.TransportTCP, model.TransportUDP},
		LocalPort:  5353,
		BindAddr:   netip.MustParseAddr("127.0.0.1"),
	}
}

func testContainerID() string {
	return "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
}

func testContainerScope() model.ContainerScope {
	return model.ContainerScope{
		EngineSocket: "/run/user/1000/docker.sock",
		ContainerID:  testContainerID(),
		StartedAt:    time.Date(2026, 12, 23, 1, 2, 3, 0, time.UTC),
		InitProcess:  testProcessID(),
		CgroupID:     77,
		NetNSInode:   88,
	}
}

func validProcessRequest() ScopeRequest {
	id := testProcessID()
	return ScopeRequest{Kind: ScopeProcess, Process: &id}
}

func validPortRequest() ScopeRequest {
	port := testPortScope()
	return ScopeRequest{Kind: ScopePort, Port: &port}
}

func validContainerRequest() ScopeRequest {
	container := testContainerScope()
	return ScopeRequest{Kind: ScopeContainer, Container: &container}
}

func TestScopeRequestHasExactlyOneCompleteTarget(t *testing.T) {
	if got := validProcessRequest().Validate(); got != nil {
		t.Fatalf("valid process request rejected: %v", got)
	}
	if got := validPortRequest().Validate(); got != nil {
		t.Fatalf("valid port request rejected: %v", got)
	}
	if got := validContainerRequest().Validate(); got != nil {
		t.Fatalf("valid container request rejected: %v", got)
	}

	pidOnly := model.ProcessID{PID: 42}
	missingTicks := testProcessID()
	missingTicks.StartTicks = 0
	missingBoot := testProcessID()
	missingBoot.BootID = ""
	badPort := testPortScope()
	badPort.LocalPort = 0
	badPort.NetNSInode = 0
	badPort.Protocols = nil
	badPort.BindAddr = netip.Addr{}
	badContainer := testContainerScope()
	badContainer.StartedAt = time.Time{}
	badContainer.InitProcess = pidOnly
	badContainer.CgroupID = 0
	badContainer.NetNSInode = 0
	badContainer.EngineSocket = "relative/docker.sock"

	both := validProcessRequest()
	port := testPortScope()
	both.Port = &port

	cases := []struct {
		name string
		req  ScopeRequest
	}{
		{"empty", ScopeRequest{}},
		{"unknown kind", ScopeRequest{Kind: "host", Process: func() *model.ProcessID { id := testProcessID(); return &id }()}},
		{"kind mismatch process/port", ScopeRequest{Kind: ScopeProcess, Port: &port}},
		{"kind mismatch port/process", ScopeRequest{Kind: ScopePort, Process: &pidOnly}},
		{"kind mismatch container/process", ScopeRequest{Kind: ScopeContainer, Process: &pidOnly}},
		{"process no target", ScopeRequest{Kind: ScopeProcess}},
		{"port no target", ScopeRequest{Kind: ScopePort}},
		{"container no target", ScopeRequest{Kind: ScopeContainer}},
		{"multiple targets", both},
		{"missing boot id", ScopeRequest{Kind: ScopeProcess, Process: &missingBoot}},
		{"missing start ticks", ScopeRequest{Kind: ScopeProcess, Process: &missingTicks}},
		{"missing pid", ScopeRequest{Kind: ScopeProcess, Process: &pidOnly}},
		{"incomplete port", ScopeRequest{Kind: ScopePort, Port: &badPort}},
		{"incomplete container", ScopeRequest{Kind: ScopeContainer, Container: &badContainer}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.req.Validate(); err == nil {
				t.Fatalf("Validate(%+v) = nil, want error", tc.req)
			}
		})
	}

	// JSON round trip preserves the typed scope and strict decoding accepts it.
	raw, err := json.Marshal(validContainerRequest())
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	req, err := DecodeScopeRequest(raw)
	if err != nil {
		t.Fatalf("DecodeScopeRequest(valid) error = %v", err)
	}
	if req.Kind != ScopeContainer || req.Container == nil || req.Container.ContainerID != testContainerID() {
		t.Fatalf("decoded request = %+v", req)
	}
}

func TestContainerIDMustBeFullHex(t *testing.T) {
	good := testContainerID()
	if !model.ValidContainerID(good) {
		t.Fatal("valid full-hex ID rejected")
	}
	upper := strings.ToUpper(good)
	scope := testContainerScope()
	scope.ContainerID = upper
	if err := (ScopeRequest{Kind: ScopeContainer, Container: &scope}).Validate(); err != nil {
		t.Fatalf("uppercase full-hex ID rejected: %v", err)
	}
	for _, bad := range []string{
		"",
		"abc123",
		good[:63],
		good + "0",
		strings.Repeat("g", 64),
		" " + good[:63],
		good[:63] + "\n",
	} {
		scope := testContainerScope()
		scope.ContainerID = bad
		if err := (ScopeRequest{Kind: ScopeContainer, Container: &scope}).Validate(); err == nil {
			t.Errorf("container ID %q accepted, want rejection", bad)
		}
	}
}

func TestScopeRequestActionValidation(t *testing.T) {
	valid := validActionScopeRequest()
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid action scope rejected: %v", err)
	}
	raw, err := json.Marshal(valid)
	if err != nil {
		t.Fatalf("marshal action scope: %v", err)
	}
	decoded, err := DecodeScopeRequest(raw)
	if err != nil {
		t.Fatalf("DecodeScopeRequest(valid action) error = %v", err)
	}
	if decoded.Kind != ScopeAction || decoded.Action == nil || decoded.Action.Kind != model.ActionSignalProcess ||
		decoded.Action.Process == nil || *decoded.Action.Process != *valid.Action.Process {
		t.Fatalf("decoded action request = %+v", decoded)
	}

	withAction := func(fn func(*model.ActionRequest)) ScopeRequest {
		action := model.ActionRequest{
			Kind:      model.ActionSignalProcess,
			Elevation: model.ActionElevationHelper,
			Process:   t4ActionProcessTarget(),
		}
		if fn != nil {
			fn(&action)
		}
		return ScopeRequest{Kind: ScopeAction, Action: &action}
	}
	process := testProcessID()
	port := testPortScope()
	container := testContainerScope()
	unmanaged := &model.UnmanagedTarget{
		Original:   testProcessID(),
		UID:        1000,
		Executable: "/usr/bin/true",
		Dir:        "/tmp",
	}
	processTarget := t4ActionProcessTarget()

	cases := []struct {
		name string
		req  ScopeRequest
	}{
		{"empty", ScopeRequest{}},
		{"action nil", ScopeRequest{Kind: ScopeAction}},
		{"action kind mismatch", ScopeRequest{Kind: ScopeProcess, Action: valid.Action}},
		{"action with process target", ScopeRequest{Kind: ScopeAction, Action: valid.Action, Process: &process}},
		{"action with port target", ScopeRequest{Kind: ScopeAction, Action: valid.Action, Port: &port}},
		{"action with container target", ScopeRequest{Kind: ScopeAction, Action: valid.Action, Container: &container}},
		{"local elevation", withAction(func(a *model.ActionRequest) { a.Elevation = model.ActionElevationLocal })},
		{"invalid elevation", withAction(func(a *model.ActionRequest) { a.Elevation = model.ActionElevation("root") })},
		{"unmanaged local", ScopeRequest{Kind: ScopeAction, Action: &model.ActionRequest{
			Kind: model.ActionRestartUnmanaged, Elevation: model.ActionElevationLocal, Unmanaged: unmanaged,
		}}},
		{"unmanaged helper", ScopeRequest{Kind: ScopeAction, Action: &model.ActionRequest{
			Kind: model.ActionRestartUnmanaged, Elevation: model.ActionElevationHelper, Unmanaged: unmanaged,
		}}},
		{"unit with process target", withAction(func(a *model.ActionRequest) { a.Kind = model.ActionRestartUnit })},
		{"missing process target", withAction(func(a *model.ActionRequest) { a.Process = nil })},
		{"invalid signal", func() ScopeRequest {
			req := withAction(nil)
			req.Action.Process = processTarget
			req.Action.Process.Signal = "9"
			return req
		}()},
		{"process widens other target", ScopeRequest{Kind: ScopeProcess, Action: valid.Action, Process: &process}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := tc.req.Validate(); err == nil {
				t.Fatalf("Validate(%+v) = nil, want error", tc.req)
			}
		})
	}
}

func TestReadScopeMethodsExcludeActionExecute(t *testing.T) {
	if MethodActionExecute != "action.execute" {
		t.Fatalf("MethodActionExecute = %q, want action.execute", MethodActionExecute)
	}
	if OperationActionExecute != Operation("action.execute") {
		t.Fatalf("OperationActionExecute = %q, want action.execute", OperationActionExecute)
	}
	if !IsAllowlistedMethod(MethodActionExecute) {
		t.Fatal("action.execute is not wire-allowlisted")
	}
	for _, kind := range []ScopeKind{ScopeProcess, ScopePort, ScopeContainer} {
		ops := OperationsForKind(kind)
		for _, op := range ops {
			if op == OperationActionExecute || string(op) == MethodActionExecute {
				t.Fatalf("%s scope operations include action.execute: %v", kind, ops)
			}
		}
		grant := ScopeGrant{Operations: ops}
		if grant.Allows(MethodActionExecute) {
			t.Fatalf("%s scope grant allows action.execute", kind)
		}
	}
	actionOps := OperationsForKind(ScopeAction)
	if len(actionOps) != 3 ||
		actionOps[0] != OperationActionExecute ||
		actionOps[1] != OperationPing ||
		actionOps[2] != OperationClose {
		t.Fatalf("action scope operations = %v, want [action.execute ping close]", actionOps)
	}
	actionGrant := ScopeGrant{Operations: actionOps}
	if !actionGrant.Allows(MethodActionExecute) || !actionGrant.Allows(MethodPing) || !actionGrant.Allows(MethodClose) {
		t.Fatalf("action grant missing required operations: %v", actionOps)
	}
}

func t4ActionProcessTarget() *model.ProcessTarget {
	return &model.ProcessTarget{
		Process: testProcessID(),
		UID:     1000,
		Signal:  model.SignalTERM,
	}
}

func validActionScopeRequest() ScopeRequest {
	action := model.ActionRequest{
		Kind:      model.ActionSignalProcess,
		Elevation: model.ActionElevationHelper,
		Process:   t4ActionProcessTarget(),
	}
	return ScopeRequest{Kind: ScopeAction, Action: &action}
}

func TestPortScopeNumericBounds(t *testing.T) {
	base := testPortScope()
	if err := base.Validate(); err != nil {
		t.Fatalf("valid port scope rejected: %v", err)
	}
	edge := base
	edge.LocalPort = 65535
	if err := edge.Validate(); err != nil {
		t.Fatalf("port 65535 rejected: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*model.PortScope)
	}{
		{"zero port", func(s *model.PortScope) { s.LocalPort = 0 }},
		{"zero netns", func(s *model.PortScope) { s.NetNSInode = 0 }},
		{"invalid bind address", func(s *model.PortScope) { s.BindAddr = netip.Addr{} }},
		{"zoned bind address", func(s *model.PortScope) { s.BindAddr = netip.MustParseAddr("fe80::1%eth0") }},
		{"no protocols", func(s *model.PortScope) { s.Protocols = nil }},
		{"unknown protocol", func(s *model.PortScope) { s.Protocols = []model.Transport{"icmp"} }},
		{"duplicate protocol", func(s *model.PortScope) {
			s.Protocols = []model.Transport{model.TransportTCP, model.TransportTCP}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scope := base
			scope.Protocols = append([]model.Transport(nil), base.Protocols...)
			tc.mutate(&scope)
			if err := scope.Validate(); err == nil {
				t.Fatal("invalid port scope accepted")
			}
		})
	}

	// JSON numeric bounds: negative, fractional, and overflow values never
	// decode into a usable ScopeRequest.
	badJSON := []string{
		`{"kind":"port","port":{"netns_inode":1,"protocols":["tcp"],"local_port":-1,"bind_addr":"127.0.0.1"}}`,
		`{"kind":"port","port":{"netns_inode":1,"protocols":["tcp"],"local_port":65536,"bind_addr":"127.0.0.1"}}`,
		`{"kind":"port","port":{"netns_inode":-1,"protocols":["tcp"],"local_port":80,"bind_addr":"127.0.0.1"}}`,
		`{"kind":"port","port":{"netns_inode":1,"protocols":["tcp"],"local_port":80,"bind_addr":""}}`,
	}
	for _, raw := range badJSON {
		if _, err := DecodeScopeRequest([]byte(raw)); err == nil {
			t.Errorf("DecodeScopeRequest(%s) accepted invalid numeric bounds", raw)
		}
	}
}
