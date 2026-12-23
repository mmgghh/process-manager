package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

const (
	dockerRestartStopGraceSeconds = 10
	// dockerRestartCallTimeout bounds the fixed restart POST separately from
	// the 2-second GET budget: the engine may block for the full 10-second
	// stop grace before returning, so the POST needs that grace plus margin.
	dockerRestartCallTimeout    = 20 * time.Second
	defaultActionPollInterval   = 50 * time.Millisecond
	defaultActionObserveTimeout = 2 * time.Second
)

// RestartObservation is the typed result of one isolated Docker container
// restart and its bounded replacement observation. Accepted reports whether
// the engine accepted the fixed POST; HostPID and StartedAt describe the
// observed replacement only on a Measured observation.
type RestartObservation struct {
	State      model.DataState
	Reason     string
	Accepted   bool
	ObservedAt time.Time
	HostPID    int
	StartedAt  time.Time
}

// ActionRestarter restarts one pinned Docker container through a fixed,
// isolated mutating client. It is separate from the GET-only browsing client.
type ActionRestarter interface {
	RestartContainer(ctx context.Context, target model.ContainerTarget) RestartObservation
}

type actionRestarterOptions struct {
	Now              func() time.Time
	PollInterval     time.Duration
	ObserveTimeout   time.Duration
	CallTimeout      time.Duration
	MaxResponseBytes int64
	ProcRoot         string
	CgroupRoot       string
}

type actionRestarter struct {
	engine           model.DockerEngine
	http             *http.Client
	now              func() time.Time
	pollInterval     time.Duration
	observeTimeout   time.Duration
	callTimeout      time.Duration
	maxResponseBytes int64
	procRoot         string
	cgroupRoot       string
}

// NewActionRestarter returns an isolated Docker action client fixed to one
// engine Unix socket. It never shares state with read-only collectors.
func NewActionRestarter(engine model.DockerEngine) ActionRestarter {
	return newActionRestarterWithOptions(engine, actionRestarterOptions{})
}

func newActionRestarterWithOptions(engine model.DockerEngine, opts actionRestarterOptions) *actionRestarter {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultActionPollInterval
	}
	if opts.ObserveTimeout <= 0 {
		opts.ObserveTimeout = defaultActionObserveTimeout
	}
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = DefaultCallTimeout
	}
	if opts.MaxResponseBytes <= 0 {
		opts.MaxResponseBytes = MaxResponseBytes
	}
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}
	if opts.CgroupRoot == "" {
		opts.CgroupRoot = "/sys/fs/cgroup"
	}
	// GET calls remain bounded by their per-call context; the dialer and
	// header timeouts cover the longer fixed restart POST.
	dialer := &net.Dialer{Timeout: dockerRestartCallTimeout}
	tr := &http.Transport{
		Proxy: nil, // Never consult environment proxy variables.
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", engine.SocketPath)
		},
		DisableCompression: true,
		DisableKeepAlives:  true,
		// GET calls are bounded by their per-call context; the header
		// timeout covers the longer fixed restart POST too.
		ResponseHeaderTimeout: dockerRestartCallTimeout,
	}
	httpClient := &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return errRedirectRefused
		},
	}
	return &actionRestarter{
		engine:           engine,
		http:             httpClient,
		now:              opts.Now,
		pollInterval:     opts.PollInterval,
		observeTimeout:   opts.ObserveTimeout,
		callTimeout:      opts.CallTimeout,
		maxResponseBytes: opts.MaxResponseBytes,
		procRoot:         opts.ProcRoot,
		cgroupRoot:       opts.CgroupRoot,
	}
}

func (r *actionRestarter) nowTime() time.Time {
	if r != nil && r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *actionRestarter) failure(state model.DataState, reason string) RestartObservation {
	if !state.Valid() {
		state = model.Incomplete
	}
	if reason == "" && state != model.Measured {
		reason = "restart failed"
	}
	return RestartObservation{State: state, Reason: reason, ObservedAt: r.nowTime()}
}

func (r *actionRestarter) failureFromError(ctx context.Context, err *Error) RestartObservation {
	if ctx != nil && ctx.Err() != nil {
		return r.failure(model.Incomplete, "cancelled")
	}
	if err == nil {
		return r.failure(model.Incomplete, "restart failed")
	}
	return r.failure(err.State, err.Reason)
}

type actionSocketIdentity struct {
	path    string
	mode    os.FileMode
	dev     uint64
	ino     uint64
	hasStat bool
}

func (id actionSocketIdentity) same(other actionSocketIdentity) bool {
	if id.path != other.path || other.mode&os.ModeSocket == 0 || other.mode&os.ModeSymlink != 0 {
		return false
	}
	if id.hasStat && other.hasStat {
		return id.dev == other.dev && id.ino == other.ino && other.ino != 0
	}
	return id.mode == other.mode
}

func statActionSocket(path string) (actionSocketIdentity, model.DataState, string) {
	info, err := os.Lstat(path)
	if err != nil {
		switch {
		case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
			return actionSocketIdentity{}, model.Denied, "engine socket permission denied"
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOENT):
			return actionSocketIdentity{}, model.Unavailable, "engine socket unavailable"
		default:
			return actionSocketIdentity{}, model.Unavailable, "engine socket unavailable"
		}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return actionSocketIdentity{}, model.Denied, "engine socket must not be a symlink"
	}
	if info.Mode()&os.ModeSocket == 0 {
		return actionSocketIdentity{}, model.Unavailable, "engine socket is not a unix socket"
	}
	id := actionSocketIdentity{path: path, mode: info.Mode()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		id.hasStat = true
		id.dev = uint64(st.Dev)
		id.ino = st.Ino
	}
	return id, model.Measured, ""
}

// RestartContainer validates the pinned target and engine socket identity,
// confirms the current inspect matches the target, sends only the fixed
// restart POST with the fixed 10-second stop grace, and polls fresh inspect
// for a replacement instance. It never uses the browsing client or helper.
func (r *actionRestarter) RestartContainer(ctx context.Context, target model.ContainerTarget) RestartObservation {
	if r == nil {
		return RestartObservation{State: model.Unavailable, Reason: "container restarter unavailable", ObservedAt: time.Now()}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := target.Validate(); err != nil {
		return r.failure(model.Denied, "invalid container target")
	}
	if target.InitProcess == nil || target.CgroupID == 0 || target.NetNSInode == 0 {
		return r.failure(model.Denied, "invalid container target")
	}
	if target.EngineSocket != r.engine.SocketPath {
		return r.failure(model.Denied, "engine socket mismatch")
	}
	if ctx.Err() != nil {
		return r.failure(model.Incomplete, "cancelled")
	}
	socketID, state, reason := statActionSocket(target.EngineSocket)
	if state != model.Measured {
		return r.failure(state, reason)
	}

	id := strings.ToLower(target.ContainerID)
	apiVersion, err := r.negotiate(ctx)
	if err != nil {
		return r.failureFromError(ctx, err)
	}
	container, err := r.inspect(ctx, id, apiVersion)
	if err != nil {
		return r.failureFromError(ctx, err)
	}
	if state, reason, ok := ValidateActionInspect(container, target); !ok {
		return r.failure(state, reason)
	}
	if ctx.Err() != nil {
		return r.failure(model.Incomplete, "cancelled")
	}

	currentID, state, reason := statActionSocket(target.EngineSocket)
	if state != model.Measured {
		return r.failure(state, reason)
	}
	if !socketID.same(currentID) {
		return r.failure(model.Denied, "engine socket identity changed")
	}

	accepted, err := r.postRestart(ctx, apiVersion, id)
	if err != nil {
		if accepted {
			state, reason := err.State, err.Reason
			if ctx.Err() != nil {
				state, reason = model.Incomplete, "cancelled"
			}
			if !state.Valid() {
				state = model.Incomplete
			}
			if reason == "" {
				reason = "engine response unreadable"
			}
			return RestartObservation{
				State:      state,
				Reason:     reason,
				Accepted:   true,
				ObservedAt: r.nowTime(),
			}
		}
		return r.failureFromError(ctx, err)
	}
	if !accepted {
		return r.failure(model.Unavailable, "restart not accepted")
	}
	return r.observeRestart(ctx, target, id, apiVersion)
}

// ValidateActionInspect checks that one measured Docker inspect matches the
// pinned container target identity, running state, init process, cgroup, and
// network namespace. It returns a typed state/reason on rejection.
func ValidateActionInspect(container model.Container, target model.ContainerTarget) (model.DataState, string, bool) {
	if container.DataState != model.Measured {
		return model.Incomplete, "container inspect incomplete", false
	}
	if !strings.EqualFold(container.ID, target.ContainerID) {
		return model.Denied, "container identity mismatch", false
	}
	if container.StartedAt.IsZero() || !container.StartedAt.Equal(target.StartedAt) {
		return model.Denied, "container start time mismatch", false
	}
	if strings.TrimSpace(container.State) == "" || !strings.EqualFold(strings.TrimSpace(container.State), "running") {
		return model.Denied, "container is not running", false
	}
	if target.InitProcess == nil || container.HostPID <= 0 || container.HostPID != target.InitProcess.PID {
		return model.Denied, "container init process mismatch", false
	}
	if container.CgroupID == 0 {
		return model.Incomplete, "container cgroup unavailable", false
	}
	if container.CgroupID != target.CgroupID {
		return model.Denied, "container cgroup mismatch", false
	}
	if container.NetNSInode == 0 {
		return model.Incomplete, "container network namespace unavailable", false
	}
	if container.NetNSInode != target.NetNSInode {
		return model.Denied, "container network namespace mismatch", false
	}
	return model.Measured, "", true
}

// ResolveActionInspect validates a measured container inspect against a
// pinned target that may omit root-only cgroup and network namespace inodes.
// Missing target fields are filled from the measured inspect, while any
// provided nonzero field must match; missing inspect fields fail concretely.
// It returns the resolved target with both fields pinned nonzero.
func ResolveActionInspect(container model.Container, target model.ContainerTarget) (model.ContainerTarget, model.DataState, string, bool) {
	resolved := target
	if container.DataState == model.Measured {
		if resolved.CgroupID == 0 {
			resolved.CgroupID = container.CgroupID
		}
		if resolved.NetNSInode == 0 {
			resolved.NetNSInode = container.NetNSInode
		}
	}
	if state, reason, ok := ValidateActionInspect(container, resolved); !ok {
		return target, state, reason, false
	}
	return resolved, model.Measured, "", true
}

func (r *actionRestarter) negotiate(ctx context.Context) (string, *Error) {
	data, err := r.getBytes(ctx, "/version")
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "", &Error{State: model.Incomplete, Reason: "empty engine response"}
	}
	var info versionResponse
	if derr := decodeActionJSON(data, &info); derr != nil {
		return "", &Error{State: model.Incomplete, Reason: "invalid engine response"}
	}
	if !validAPIVersion(info.APIVersion) || len(info.Version) > 128 || strings.ContainsAny(info.Version, "\x00\r\n") {
		return "", &Error{State: model.Incomplete, Reason: "invalid engine version response"}
	}
	return info.APIVersion, nil
}

func decodeActionJSON(data []byte, out any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(out); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("docker: trailing JSON data")
	}
	return nil
}

func (r *actionRestarter) inspect(ctx context.Context, id, apiVersion string) (model.Container, *Error) {
	data, err := r.getBytes(ctx, "/v"+apiVersion+"/containers/"+id+"/json")
	if err != nil {
		return model.Container{}, err
	}
	container, perr := parseInspect(data, id)
	if perr != nil {
		return model.Container{}, perr
	}
	enrichContainerFromProc(&container, r.procRoot, r.cgroupRoot)
	return container, nil
}

func (r *actionRestarter) getBytes(ctx context.Context, path string) ([]byte, *Error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return nil, &Error{State: model.Incomplete, Reason: "cancelled"}
	}
	callCtx, cancel := context.WithTimeout(ctx, r.callTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return nil, &Error{State: model.Incomplete, Reason: "invalid engine request"}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := r.http.Do(req)
	if err != nil {
		return nil, classifyTransportError(err, ctx)
	}
	defer resp.Body.Close()
	if statusErr := actionStatusError(resp.StatusCode); statusErr != nil {
		return nil, statusErr
	}
	return readActionBody(ctx, resp.Body, r.maxResponseBytes)
}

func (r *actionRestarter) postRestart(ctx context.Context, apiVersion, id string) (bool, *Error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return false, &Error{State: model.Incomplete, Reason: "cancelled"}
	}
	callCtx, cancel := context.WithTimeout(ctx, dockerRestartCallTimeout)
	defer cancel()
	path := "/v" + apiVersion + "/containers/" + id + "/restart?t=" + strconv.Itoa(dockerRestartStopGraceSeconds)
	req, err := http.NewRequestWithContext(callCtx, http.MethodPost, "http://docker"+path, nil)
	if err != nil {
		return false, &Error{State: model.Incomplete, Reason: "invalid engine request"}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := r.http.Do(req)
	if err != nil {
		return false, classifyTransportError(err, ctx)
	}
	defer resp.Body.Close()
	if statusErr := actionStatusError(resp.StatusCode); statusErr != nil {
		return false, statusErr
	}
	if _, berr := readActionBody(ctx, resp.Body, r.maxResponseBytes); berr != nil {
		return true, berr
	}
	return true, nil
}

func actionStatusError(code int) *Error {
	switch {
	case code >= 300 && code < 400:
		return &Error{State: model.Unavailable, Reason: "engine redirect refused", Status: code}
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		return &Error{State: model.Denied, Reason: "engine permission denied", Status: code}
	case code == http.StatusNotFound:
		return &Error{State: model.Unavailable, Reason: "engine endpoint not found", Status: code}
	case code < 200 || code >= 300:
		return &Error{State: model.Unavailable, Reason: fmt.Sprintf("engine returned HTTP %d", code), Status: code}
	default:
		return nil
	}
}

func readActionBody(ctx context.Context, body io.Reader, limit int64) ([]byte, *Error) {
	if limit <= 0 {
		limit = MaxResponseBytes
	}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil {
		return nil, classifyTransportError(err, ctx)
	}
	if int64(len(data)) > limit {
		return nil, &Error{State: model.Incomplete, Reason: "response too large"}
	}
	return data, nil
}

func (r *actionRestarter) observeRestart(ctx context.Context, target model.ContainerTarget, id, apiVersion string) RestartObservation {
	observeCtx, cancel := context.WithTimeout(ctx, r.observeTimeout)
	defer cancel()
	var lastErr *Error
	for {
		if ctx.Err() != nil || observeCtx.Err() != nil {
			return r.timeoutObservation(ctx, lastErr)
		}
		container, err := r.inspect(observeCtx, id, apiVersion)
		if err != nil {
			if ctx.Err() != nil || observeCtx.Err() != nil {
				return r.timeoutObservation(ctx, lastErr)
			}
			lastErr = err
		} else {
			lastErr = nil
			if container.DataState == model.Measured &&
				strings.EqualFold(strings.TrimSpace(container.State), "running") &&
				!container.StartedAt.IsZero() && !container.StartedAt.Equal(target.StartedAt) &&
				container.HostPID > 0 && (target.InitProcess == nil || container.HostPID != target.InitProcess.PID) {
				return RestartObservation{
					State:      model.Measured,
					Accepted:   true,
					ObservedAt: r.nowTime(),
					HostPID:    container.HostPID,
					StartedAt:  container.StartedAt,
				}
			}
		}
		if ctx.Err() != nil || observeCtx.Err() != nil {
			return r.timeoutObservation(ctx, lastErr)
		}
		interval := r.pollInterval
		if interval <= 0 {
			interval = defaultActionPollInterval
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return r.timeoutObservation(ctx, lastErr)
		case <-observeCtx.Done():
			timer.Stop()
			return r.timeoutObservation(ctx, lastErr)
		case <-timer.C:
		}
	}
}

func (r *actionRestarter) timeoutObservation(ctx context.Context, lastErr *Error) RestartObservation {
	if ctx != nil && ctx.Err() != nil {
		if !errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return RestartObservation{
				State:      model.Incomplete,
				Reason:     "cancelled",
				Accepted:   true,
				ObservedAt: r.nowTime(),
			}
		}
		return RestartObservation{
			State:      model.Incomplete,
			Reason:     "replacement not yet observed",
			Accepted:   true,
			ObservedAt: r.nowTime(),
		}
	}
	if lastErr != nil {
		state := lastErr.State
		if !state.Valid() {
			state = model.Incomplete
		}
		reason := lastErr.Reason
		if reason == "" {
			reason = "replacement not yet observed"
		}
		return RestartObservation{
			State:      state,
			Reason:     reason,
			Accepted:   true,
			ObservedAt: r.nowTime(),
		}
	}
	return RestartObservation{
		State:      model.Incomplete,
		Reason:     "replacement not yet observed",
		Accepted:   true,
		ObservedAt: r.nowTime(),
	}
}
