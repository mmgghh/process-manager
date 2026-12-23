package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

const (
	// DefaultCallTimeout bounds each Engine API HTTP call.
	DefaultCallTimeout = 2 * time.Second
	// MaxResponseBytes caps every Engine API response body at 4 MiB.
	MaxResponseBytes = 4 << 20
	// DefaultListTTL is the container-list cache lifetime.
	DefaultListTTL = 3 * time.Second
	// DefaultInspectTTL is the per-container inspect cache lifetime.
	DefaultInspectTTL = 5 * time.Second
	// MaxConcurrentInspects bounds concurrent container inspect calls.
	MaxConcurrentInspects = 4
	// DefaultMaxContainers bounds the number of containers per snapshot.
	DefaultMaxContainers = 256
)

var errRedirectRefused = errors.New("docker: redirect refused")

// Error is a typed Engine API failure with a safe reason. It never includes
// raw response bodies, paths from container data, or proxy credentials.
type Error struct {
	State  model.DataState
	Reason string
	Status int
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Reason != "" {
		return e.Reason
	}
	return "docker: request failed"
}

// ClientOptions configures a Client. Zero values select production defaults.
type ClientOptions struct {
	Now              func() time.Time
	ListTTL          time.Duration
	InspectTTL       time.Duration
	CallTimeout      time.Duration
	MaxResponseBytes int64
	MaxContainers    int
	// ProcRoot and CgroupRoot locate procfs and cgroup v2 data used to
	// reconcile container host PID, cgroup ID, network namespace inode, and
	// container PID when Docker inspect omits them (as current engines do).
	ProcRoot   string
	CgroupRoot string
}

// Client is a GET-only local Docker Engine HTTP client over one Unix socket.
// It negotiates the API version via /version, caches list and inspect data,
// bounds concurrent inspects, and returns typed states on failure.
type Client struct {
	engine model.DockerEngine
	http   *http.Client
	opts   ClientOptions

	negMu      sync.Mutex
	negVersion string
	negAPI     string
	negDone    bool
	negFlight  *versionFlight

	mu                sync.Mutex
	listCache         *listEntry
	listCacheWarnings []string
	inspectCache      map[string]inspectEntry
	lastGood          *model.ContainerSnapshot
	detectedMode      model.DockerMode
	infoSeen          bool
	snapshotFly       *snapshotFlight
	inspectFly        map[string]*inspectFlight
	sem               chan struct{}
}

type versionFlight struct {
	done       chan struct{}
	version    string
	apiVersion string
	err        *Error
}

type listEntry struct {
	fetchedAt time.Time
	items     []summaryContainer
}

type inspectEntry struct {
	fetchedAt time.Time
	container model.Container
}

type snapshotFlight struct {
	done chan struct{}
	snap model.ContainerSnapshot
}

type inspectFlight struct {
	done      chan struct{}
	container model.Container
	err       *Error
}

// NewClient constructs a GET-only client for engine using production limits.
func NewClient(engine model.DockerEngine) *Client {
	return newClientWithOptions(engine, ClientOptions{})
}

func newClientWithOptions(engine model.DockerEngine, opts ClientOptions) *Client {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.ListTTL <= 0 {
		opts.ListTTL = DefaultListTTL
	}
	if opts.InspectTTL <= 0 {
		opts.InspectTTL = DefaultInspectTTL
	}
	if opts.CallTimeout <= 0 {
		opts.CallTimeout = DefaultCallTimeout
	}
	if opts.MaxResponseBytes <= 0 {
		opts.MaxResponseBytes = MaxResponseBytes
	}
	if opts.MaxContainers <= 0 {
		opts.MaxContainers = DefaultMaxContainers
	}
	if opts.ProcRoot == "" {
		opts.ProcRoot = "/proc"
	}
	if opts.CgroupRoot == "" {
		opts.CgroupRoot = "/sys/fs/cgroup"
	}
	dialer := &net.Dialer{Timeout: opts.CallTimeout}
	tr := &http.Transport{
		Proxy: nil, // Never consult environment proxy variables.
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", engine.SocketPath)
		},
		DisableCompression:    true,
		DisableKeepAlives:     false,
		MaxIdleConns:          8,
		MaxIdleConnsPerHost:   8,
		IdleConnTimeout:       30 * time.Second,
		ResponseHeaderTimeout: opts.CallTimeout,
	}
	httpClient := &http.Client{
		Transport: tr,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return errRedirectRefused
		},
	}
	return &Client{
		engine:       engine,
		http:         httpClient,
		opts:         opts,
		inspectCache: make(map[string]inspectEntry),
		inspectFly:   make(map[string]*inspectFlight),
		sem:          make(chan struct{}, MaxConcurrentInspects),
	}
}

// Close releases idle connections held by the client.
func (c *Client) Close() {
	if c == nil || c.http == nil {
		return
	}
	if tr, ok := c.http.Transport.(*http.Transport); ok {
		tr.CloseIdleConnections()
	}
}

func (c *Client) now() time.Time { return c.opts.Now() }

func (c *Client) negotiate(ctx context.Context) (string, string, *Error) {
	c.negMu.Lock()
	if c.negDone {
		version, api := c.negVersion, c.negAPI
		c.negMu.Unlock()
		return version, api, nil
	}
	if flight := c.negFlight; flight != nil {
		c.negMu.Unlock()
		select {
		case <-flight.done:
			return flight.version, flight.apiVersion, flight.err
		case <-ctxDone(ctx):
			return "", "", &Error{State: model.Incomplete, Reason: "cancelled"}
		}
	}
	flight := &versionFlight{done: make(chan struct{})}
	c.negFlight = flight
	c.negMu.Unlock()

	var info versionResponse
	var err *Error
	if e := c.getJSON(ctx, "/version", &info); e != nil {
		err = e
	} else if !validAPIVersion(info.APIVersion) || len(info.Version) > 128 || strings.ContainsAny(info.Version, "\x00\r\n") {
		err = &Error{State: model.Incomplete, Reason: "invalid engine version response"}
	}

	c.negMu.Lock()
	if err == nil {
		c.negVersion = info.Version
		c.negAPI = info.APIVersion
		c.negDone = true
	}
	flight.version = c.negVersion
	flight.apiVersion = c.negAPI
	flight.err = err
	if c.negFlight == flight {
		c.negFlight = nil
	}
	close(flight.done)
	c.negMu.Unlock()
	if err != nil {
		return "", "", err
	}
	return info.Version, info.APIVersion, nil
}

type versionResponse struct {
	Version    string `json:"Version"`
	APIVersion string `json:"ApiVersion"`
	MinAPI     string `json:"MinAPIVersion"`
}

func validAPIVersion(v string) bool {
	if v == "" || len(v) > 8 {
		return false
	}
	dot := strings.IndexByte(v, '.')
	if dot <= 0 || dot == len(v)-1 || strings.IndexByte(v[dot+1:], '.') >= 0 {
		return false
	}
	for i := 0; i < len(v); i++ {
		if i == dot {
			continue
		}
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

func ctxDone(ctx context.Context) <-chan struct{} {
	if ctx == nil {
		return nil
	}
	return ctx.Done()
}

func (c *Client) apiPath(apiVersion, suffix string) string {
	return "/v" + apiVersion + suffix
}

func (c *Client) getJSON(ctx context.Context, path string, out any) *Error {
	data, err := c.getBytes(ctx, path)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return &Error{State: model.Incomplete, Reason: "empty engine response"}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(out); err != nil {
		return &Error{State: model.Incomplete, Reason: "invalid engine response"}
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return &Error{State: model.Incomplete, Reason: "invalid engine response"}
	}
	return nil
}

func (c *Client) getBytes(ctx context.Context, path string) ([]byte, *Error) {
	if ctx == nil {
		ctx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(ctx, c.opts.CallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, "http://docker"+path, nil)
	if err != nil {
		return nil, &Error{State: model.Incomplete, Reason: "invalid engine request"}
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, classifyTransportError(err, ctx)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return nil, &Error{State: model.Unavailable, Reason: "engine redirect refused", Status: resp.StatusCode}
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return nil, &Error{State: model.Denied, Reason: "engine permission denied", Status: resp.StatusCode}
	case resp.StatusCode == http.StatusNotFound:
		return nil, &Error{State: model.Unavailable, Reason: "engine endpoint not found", Status: resp.StatusCode}
	case resp.StatusCode < 200 || resp.StatusCode >= 300:
		return nil, &Error{State: model.Unavailable, Reason: fmt.Sprintf("engine returned HTTP %d", resp.StatusCode), Status: resp.StatusCode}
	}
	limit := c.opts.MaxResponseBytes
	if limit <= 0 {
		limit = MaxResponseBytes
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, classifyTransportError(err, ctx)
	}
	if int64(len(data)) > limit {
		return nil, &Error{State: model.Incomplete, Reason: "response too large"}
	}
	return data, nil
}

func classifyTransportError(err error, parent context.Context) *Error {
	if err == nil {
		return nil
	}
	if errors.Is(err, errRedirectRefused) {
		return &Error{State: model.Unavailable, Reason: "engine redirect refused"}
	}
	if errors.Is(err, context.Canceled) || (parent != nil && errors.Is(parent.Err(), context.Canceled)) {
		return &Error{State: model.Incomplete, Reason: "cancelled"}
	}
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &netErr) && netErr.Timeout()) {
		return &Error{State: model.Unavailable, Reason: "engine request timed out"}
	}
	switch {
	case errors.Is(err, os.ErrPermission), errors.Is(err, syscall.EACCES), errors.Is(err, syscall.EPERM):
		return &Error{State: model.Denied, Reason: "engine socket permission denied"}
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ENOTSOCK):
		return &Error{State: model.Unavailable, Reason: "engine socket unavailable"}
	default:
		return &Error{State: model.Unavailable, Reason: "engine request failed"}
	}
}

// Snapshot returns a cached, single-flight container snapshot for the engine.
// Each refresh fetches /info and /containers/json?all=true and inspects each
// container with at most four concurrent inspect requests. Failed refreshes
// return a stale snapshot when one is available.
func (c *Client) Snapshot(ctx context.Context) model.ContainerSnapshot {
	if ctx == nil {
		ctx = context.Background()
	}
	now := c.now()
	c.mu.Lock()
	if c.snapshotFly != nil {
		flight := c.snapshotFly
		c.mu.Unlock()
		select {
		case <-flight.done:
			return flight.snap
		case <-ctx.Done():
			return model.ContainerSnapshot{State: model.Incomplete, Reason: "cancelled", ObservedAt: now}
		}
	}
	flight := &snapshotFlight{done: make(chan struct{})}
	c.snapshotFly = flight
	c.mu.Unlock()

	snap := c.refreshSnapshot(ctx)
	c.mu.Lock()
	flight.snap = snap
	if c.snapshotFly == flight {
		c.snapshotFly = nil
	}
	close(flight.done)
	c.mu.Unlock()
	return snap
}

func (c *Client) refreshSnapshot(ctx context.Context) model.ContainerSnapshot {
	now := c.now()
	_, apiVersion, verr := c.negotiate(ctx)
	if verr != nil {
		if stale, ok := c.staleSnapshot(now, verr); ok {
			return stale
		}
		return model.ContainerSnapshot{State: verr.State, Reason: verr.Reason, ObservedAt: now, Engine: c.engineForSnapshot()}
	}

	c.mu.Lock()
	listFresh := c.listCache != nil && now.Sub(c.listCache.fetchedAt) < c.opts.ListTTL
	c.mu.Unlock()

	newList := false
	if !listFresh {
		raw, err := c.getBytes(ctx, c.apiPath(apiVersion, "/containers/json?all=true"))
		if err == nil {
			items, warnings := parseContainerList(raw)
			c.mu.Lock()
			c.listCache = &listEntry{fetchedAt: now, items: items}
			c.mu.Unlock()
			newList = true
			c.recordListWarnings(warnings)
		} else {
			if stale, ok := c.staleSnapshot(now, err); ok {
				return stale
			}
			return model.ContainerSnapshot{State: err.State, Reason: err.Reason, ObservedAt: now, Engine: c.engineForSnapshot()}
		}
	}

	var list []summaryContainer
	var warnings []string
	c.mu.Lock()
	if c.listCache != nil {
		list = append(list, c.listCache.items...)
		warnings = append(warnings, c.listCacheWarnings...)
	}
	c.mu.Unlock()
	if newList {
		// warnings were recorded above under lock.
	}

	// Fetch /info on each list refresh to read SecurityOptions/rootless.
	if newList {
		var info infoResponse
		if err := c.getJSON(ctx, c.apiPath(apiVersion, "/info"), &info); err == nil {
			mode := modeFromInfo(info)
			c.mu.Lock()
			c.infoSeen = true
			c.detectedMode = mode
			c.mu.Unlock()
		} else if err.State == model.Incomplete {
			warnings = append(warnings, err.Reason)
		}
	}

	if len(list) > c.opts.MaxContainers {
		list = list[:c.opts.MaxContainers]
		warnings = append(warnings, "container limit reached")
	}

	containers := make([]model.Container, len(list))
	errs := make([]*Error, len(list))
	workers := MaxConcurrentInspects
	if len(list) < workers {
		workers = len(list)
	}
	if workers > 0 {
		jobs := make(chan int)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for idx := range jobs {
					item := list[idx]
					container, err := c.inspectContainer(ctx, item.ID, apiVersion)
					if err != nil {
						if stale, ok := c.staleInspect(item.ID); ok {
							containers[idx] = stale
							containers[idx].DataState = model.Stale
							containers[idx].Reason = "stale container snapshot: " + err.Reason
							errs[idx] = &Error{State: model.Stale, Reason: containers[idx].Reason}
						} else {
							partial := containerFromSummary(item)
							partial.DataState = err.State
							partial.Reason = err.Reason
							containers[idx] = partial
							errs[idx] = err
						}
						continue
					}
					mergeSummary(&container, item)
					containers[idx] = container
					if container.DataState != model.Measured && errs[idx] == nil {
						errs[idx] = &Error{State: container.DataState, Reason: container.Reason}
					}
				}
			}()
		}
		for i := range list {
			select {
			case jobs <- i:
			case <-ctx.Done():
				wg.Wait()
				close(jobs)
				errs[i] = &Error{State: model.Incomplete, Reason: "cancelled"}
				goto collected
			}
		}
		close(jobs)
		wg.Wait()
	}
collected:
	// Fill any jobs not dispatched after cancellation.
	for i := range containers {
		if containers[i].ID == "" && errs[i] == nil {
			containers[i] = containerFromSummary(list[i])
			containers[i].DataState = model.Incomplete
			containers[i].Reason = "cancelled"
			errs[i] = &Error{State: model.Incomplete, Reason: "cancelled"}
		}
	}

	state := model.Measured
	var reasonParts []string
	appendReason := func(r string) {
		if r == "" {
			return
		}
		for _, existing := range reasonParts {
			if existing == r {
				return
			}
		}
		reasonParts = append(reasonParts, r)
	}
	for _, w := range warnings {
		appendReason(w)
	}
	hasStale := false
	for _, e := range errs {
		if e == nil {
			continue
		}
		if e.State == model.Stale {
			hasStale = true
		}
		appendReason(e.Reason)
	}
	switch {
	case hasStale:
		state = model.Stale
	case len(reasonParts) > 0:
		state = model.Incomplete
	}
	snap := model.ContainerSnapshot{
		State:      state,
		Reason:     strings.Join(reasonParts, "; "),
		ObservedAt: now,
		Engine:     c.engineForSnapshot(),
		Containers: containers,
	}
	if state == model.Measured || state == model.Incomplete {
		copySnap := cloneSnapshot(snap)
		c.mu.Lock()
		c.lastGood = &copySnap
		c.mu.Unlock()
	}
	return snap
}

func (c *Client) recordListWarnings(warnings []string) {
	c.mu.Lock()
	c.listCacheWarnings = append([]string(nil), warnings...)
	c.mu.Unlock()
}

func cloneSnapshot(s model.ContainerSnapshot) model.ContainerSnapshot {
	out := s
	out.Containers = make([]model.Container, len(s.Containers))
	for i, c := range s.Containers {
		cc := c
		cc.Ports = append([]model.ContainerPortBinding(nil), c.Ports...)
		if c.Labels != nil {
			cc.Labels = make(map[string]string, len(c.Labels))
			for k, v := range c.Labels {
				cc.Labels[k] = v
			}
		}
		out.Containers[i] = cc
	}
	return out
}

func (c *Client) staleSnapshot(now time.Time, cause *Error) (model.ContainerSnapshot, bool) {
	c.mu.Lock()
	last := c.lastGood
	c.mu.Unlock()
	if last == nil {
		return model.ContainerSnapshot{}, false
	}
	stale := cloneSnapshot(*last)
	stale.State = model.Stale
	stale.Reason = "stale container snapshot: " + cause.Reason
	stale.Age = now.Sub(last.ObservedAt)
	if stale.Age < 0 {
		stale.Age = 0
	}
	return stale, true
}

func (c *Client) engineForSnapshot() model.DockerEngine {
	c.mu.Lock()
	defer c.mu.Unlock()
	engine := c.engine
	if c.infoSeen && c.detectedMode != model.DockerModeUnknown {
		engine.Mode = c.detectedMode
	}
	return engine
}

// Container inspects one full 64-hex container ID. Invalid IDs never reach
// the engine or a filesystem/URL path.
func (c *Client) Container(ctx context.Context, id string) model.Container {
	if ctx == nil {
		ctx = context.Background()
	}
	if !model.ValidContainerID(id) {
		return model.Container{DataState: model.Incomplete, Reason: "container id must be full 64-hex"}
	}
	_, apiVersion, verr := c.negotiate(ctx)
	if verr != nil {
		if stale, ok := c.staleInspect(id); ok {
			stale.DataState = model.Stale
			stale.Reason = "stale container snapshot: " + verr.Reason
			return stale
		}
		return model.Container{ID: strings.ToLower(id), DataState: verr.State, Reason: verr.Reason}
	}
	container, err := c.inspectContainer(ctx, id, apiVersion)
	if err != nil {
		if stale, ok := c.staleInspect(id); ok {
			stale.DataState = model.Stale
			stale.Reason = "stale container snapshot: " + err.Reason
			return stale
		}
		return model.Container{ID: strings.ToLower(id), DataState: err.State, Reason: err.Reason}
	}
	return container
}

func (c *Client) staleInspect(id string) (model.Container, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.inspectCache[strings.ToLower(id)]
	if !ok || entry.container.ID == "" {
		return model.Container{}, false
	}
	out := entry.container
	out.Ports = append([]model.ContainerPortBinding(nil), entry.container.Ports...)
	if entry.container.Labels != nil {
		out.Labels = make(map[string]string, len(entry.container.Labels))
		for k, v := range entry.container.Labels {
			out.Labels[k] = v
		}
	}
	return out, true
}

func (c *Client) inspectContainer(ctx context.Context, id, apiVersion string) (model.Container, *Error) {
	key := strings.ToLower(id)
	now := c.now()
	c.mu.Lock()
	if entry, ok := c.inspectCache[key]; ok && now.Sub(entry.fetchedAt) < c.opts.InspectTTL {
		out := entry.container
		c.mu.Unlock()
		return out, nil
	}
	if flight := c.inspectFly[key]; flight != nil {
		c.mu.Unlock()
		select {
		case <-flight.done:
			return flight.container, flight.err
		case <-ctx.Done():
			return model.Container{}, &Error{State: model.Incomplete, Reason: "cancelled"}
		}
	}
	flight := &inspectFlight{done: make(chan struct{})}
	c.inspectFly[key] = flight
	c.mu.Unlock()

	// Bound concurrent HTTP inspect calls at four across the client.
	select {
	case c.sem <- struct{}{}:
	case <-ctx.Done():
		c.finishInspect(key, flight, model.Container{}, &Error{State: model.Incomplete, Reason: "cancelled"})
		return model.Container{}, flight.err
	}
	container, err := c.fetchInspect(ctx, key, apiVersion)
	<-c.sem
	if err == nil {
		c.mu.Lock()
		c.inspectCache[key] = inspectEntry{fetchedAt: c.now(), container: container}
		c.mu.Unlock()
	}
	c.finishInspect(key, flight, container, err)
	return container, err
}

func (c *Client) finishInspect(key string, flight *inspectFlight, container model.Container, err *Error) {
	c.mu.Lock()
	flight.container = container
	flight.err = err
	if c.inspectFly[key] == flight {
		delete(c.inspectFly, key)
	}
	close(flight.done)
	c.mu.Unlock()
}

func (c *Client) fetchInspect(ctx context.Context, key, apiVersion string) (model.Container, *Error) {
	raw, err := c.getBytes(ctx, c.apiPath(apiVersion, "/containers/"+key+"/json"))
	if err != nil {
		return model.Container{}, err
	}
	container, parseErr := parseInspect(raw, key)
	if parseErr != nil {
		return model.Container{}, parseErr
	}
	c.enrichContainerFromProc(&container)
	return container, nil
}

func (c *Client) infoMode() (model.DockerMode, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.detectedMode, c.infoSeen
}
