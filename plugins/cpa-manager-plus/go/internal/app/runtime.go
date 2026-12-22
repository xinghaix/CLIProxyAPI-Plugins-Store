package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/config"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/datapath"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/ingest"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/pricesync"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/store"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/windowkeeper"
)

const runtimeVersion = "0.5.53"

type connection struct {
	BaseURL       string `json:"cpaBaseUrl"`
	ManagementKey string `json:"managementKey"`
}

// Runtime owns all local resources that must stop before the plugin is unloaded.
type Runtime struct {
	mu                      sync.Mutex
	config                  config.Config
	store                   *store.Store
	writer                  *ingest.Writer
	responseObserver        *responseObserver
	ctx                     context.Context
	cancel                  context.CancelFunc
	wait                    sync.WaitGroup
	closed                  atomic.Bool
	started                 time.Time
	masterKey               []byte
	connection              connection
	authList                func() ([]pluginapi.HostAuthFileEntry, error)
	authGet                 func(string) (pluginapi.HostAuthGetResponse, error)
	httpDo                  func(context.Context, string, string, http.Header, []byte) (pricesync.HTTPResponse, error)
	syncMu                  sync.Mutex
	officialMu              sync.Mutex
	priceMu                 sync.Mutex
	priceSettings           PriceSyncSettings
	priceStatus             PriceSyncStatus
	priceWake               chan struct{}
	inspectionMu            sync.Mutex
	inspectionSettings      CodexInspectionSettings
	inspectionWake          chan struct{}
	inspectionRunMu         sync.Mutex
	inspectionRunID         int64
	inspectionCancel        context.CancelFunc
	autoBanMu               sync.Mutex
	autoBanSettings         AutoBanSettings
	autoBanWake             chan struct{}
	autoBanEvents           chan []store.Event
	autoBanActionMu         sync.Mutex
	mastersMu               sync.Mutex
	legacyAccountOpsMasters LegacyAccountOpsMasters
	windowKeeperMu          sync.Mutex
	windowKeeperSettings    windowkeeper.Settings
	windowKeeperWake        chan struct{}
	windowKeeper            *windowkeeper.Keeper
	modelExecuteStream      func(pluginapi.HostModelExecutionRequest) (pluginapi.HostModelStreamResponse, error)
	modelStreamRead         func(pluginapi.HostModelStreamReadRequest) (pluginapi.HostModelStreamReadResponse, error)
	modelStreamClose        func(pluginapi.HostModelStreamCloseRequest) error
	contextWait             ContextWaitFunc
	events                  *EventHub
	usageSeen               atomic.Int64
	lastUsageMS             atomic.Int64
}

func New(rawConfig []byte) (*Runtime, error) {
	cfg, err := config.Parse(rawConfig)
	if err != nil {
		return nil, err
	}
	masterKey, err := datapath.Prepare(cfg.DataDir)
	if err != nil {
		return nil, err
	}
	database, err := store.Open(context.Background(), cfg.DataDir)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	runtime := &Runtime{
		config:           cfg,
		store:            database,
		ctx:              ctx,
		cancel:           cancel,
		started:          time.Now(),
		masterKey:        masterKey,
		priceWake:        make(chan struct{}, 1),
		inspectionWake:   make(chan struct{}, 1),
		autoBanWake:      make(chan struct{}, 1),
		autoBanEvents:    make(chan []store.Event, 256),
		windowKeeperWake: make(chan struct{}, 1),
		events:           NewEventHub(),
	}
	failInit := func(err error) (*Runtime, error) {
		cancel()
		_ = database.Close()
		return nil, err
	}
	if err := runtime.loadConnection(context.Background()); err != nil {
		return failInit(err)
	}
	if err := runtime.loadPriceSync(context.Background()); err != nil {
		return failInit(err)
	}
	if err := runtime.loadOfficialPricing(context.Background()); err != nil {
		return failInit(err)
	}
	if err := runtime.loadLegacyAccountOpsMasters(context.Background()); err != nil {
		return failInit(err)
	}
	if err := runtime.loadInspectionSettings(context.Background()); err != nil {
		return failInit(err)
	}
	if err := runtime.loadAutoBanSettings(context.Background()); err != nil {
		return failInit(err)
	}
	if err := runtime.loadWindowKeeperSettings(context.Background()); err != nil {
		return failInit(err)
	}
	runtime.initWindowKeeper()
	runtime.startResponseObserver(ctx)
	runtime.writer = ingest.NewWriter(database, cfg.QueueCapacity, cfg.BatchSize, runtime.handleCommittedUsageEvents)
	runtime.wait.Add(1)
	go func() { defer runtime.wait.Done(); runtime.writer.Run(ctx) }()
	runtime.wait.Add(1)
	go func() { defer runtime.wait.Done(); runtime.runAutoBanUsageWorker(ctx) }()
	runtime.wait.Add(1)
	go func() { defer runtime.wait.Done(); runtime.priceSyncLoop(ctx) }()
	runtime.wait.Add(1)
	go func() { defer runtime.wait.Done(); runtime.officialPriceLoop(ctx) }()
	// Always run the inspection scheduler loop so runtime config updates can enable it without restart.
	runtime.wait.Add(1)
	go func() { defer runtime.wait.Done(); runtime.scheduleInspections(ctx) }()
	// Auto-Ban is disabled by default, but its scheduler stays ready for settings updates.
	runtime.wait.Add(1)
	go func() { defer runtime.wait.Done(); runtime.scheduleAutoBan(ctx) }()
	// Window Keeper scheduler
	runtime.wait.Add(1)
	go func() { defer runtime.wait.Done(); runtime.scheduleWindowKeeper(ctx) }()
	return runtime, nil
}

func (r *Runtime) Reconfigure(rawConfig []byte) error {
	cfg, err := config.Parse(rawConfig)
	if err != nil {
		return err
	}
	r.mu.Lock()
	if cfg.DataDir != r.config.DataDir {
		r.mu.Unlock()
		return fmt.Errorf("data_dir cannot change while the plugin is running; stop CPA, move the complete data directory, then restart")
	}
	if cfg.QueueCapacity != r.config.QueueCapacity || cfg.BatchSize != r.config.BatchSize {
		r.mu.Unlock()
		return fmt.Errorf("queue_capacity and batch_size require a restart")
	}
	// Keep SQLite-backed inspection settings authoritative over host YAML after first persist.
	r.inspectionMu.Lock()
	inspection := r.inspectionSettings
	cfg.Codex.Enabled = inspection.Enabled
	cfg.Codex.ScheduleMode = inspection.Schedule.Mode
	cfg.Codex.IntervalMinutes = inspection.Schedule.IntervalMinutes
	cfg.Codex.AutoActionMode = inspection.AutoActionMode
	r.inspectionMu.Unlock()
	r.config = cfg
	r.mu.Unlock()
	r.PublishEvent(DomainConfig)
	return nil
}

// HandleUsagePayload preserves optional metadata outside the current SDK contract.
func (r *Runtime) HandleUsagePayload(raw []byte) error {
	event, err := ingest.DecodeEvent(raw)
	if err != nil {
		return err
	}
	r.handleUsageEvent(event)
	return nil
}

func (r *Runtime) HandleUsage(record pluginapi.UsageRecord) {
	r.handleUsageEvent(ingest.ToEvent(record))
}

func (r *Runtime) handleUsageEvent(event store.Event) {
	if r == nil {
		return
	}
	r.usageSeen.Add(1)
	r.lastUsageMS.Store(time.Now().UnixMilli())
	if r.closed.Load() {
		return
	}
	r.mu.Lock()
	enabled := r.config.Collector.Enabled
	r.mu.Unlock()
	if enabled {
		r.writer.EnqueueEvent(event)
	}
}

func (r *Runtime) Store() *store.Store   { return r.store }
func (r *Runtime) Config() config.Config { r.mu.Lock(); defer r.mu.Unlock(); return r.config }

func (r *Runtime) UpdateCollector(enabled bool) {
	r.mu.Lock()
	r.config.Collector.Enabled = enabled
	r.mu.Unlock()
	r.PublishEvent(DomainConfig)
}

func (r *Runtime) Connection() (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.connection.BaseURL, r.connection.ManagementKey != ""
}

func (r *Runtime) UpdateConnection(ctx context.Context, baseURL, managementKey string) error {
	r.mu.Lock()
	next := r.connection
	if baseURL != "" {
		next.BaseURL = baseURL
	}
	if managementKey != "" {
		next.ManagementKey = managementKey
	}
	r.mu.Unlock()
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	sealed, err := seal(r.masterKey, raw)
	if err != nil {
		return err
	}
	if err := r.store.PutSetting(ctx, "cpa_connection_v1", sealed); err != nil {
		return err
	}
	r.mu.Lock()
	r.connection = next
	r.mu.Unlock()
	r.PublishEvent(DomainConfig)
	return nil
}

func (r *Runtime) loadConnection(ctx context.Context) error {
	raw, ok, err := r.store.Setting(ctx, "cpa_connection_v1")
	if err != nil || !ok {
		return err
	}
	plain, err := open(r.masterKey, raw)
	if err != nil {
		return fmt.Errorf("decrypt saved CPA connection: %w", err)
	}
	return json.Unmarshal(plain, &r.connection)
}

func seal(key, value []byte) ([]byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	return []byte(base64.RawStdEncoding.EncodeToString(nonce) + "." + base64.RawStdEncoding.EncodeToString(gcm.Seal(nil, nonce, value, nil))), nil
}
func open(key, value []byte) ([]byte, error) {
	parts := strings.Split(string(value), ".")
	if len(parts) != 2 {
		return nil, fmt.Errorf("invalid encrypted setting")
	}
	nonce, err := base64.RawStdEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, err
	}
	ciphertext, err := base64.RawStdEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ciphertext, nil)
}

func (r *Runtime) Health(ctx context.Context) map[string]any {
	return r.healthSummary(ctx, true)
}

// IngestHealth returns read-only runtime health metadata without issuing a
// synchronous SQLite write probe (used on hot read paths like analytics).
func (r *Runtime) IngestHealth(ctx context.Context) map[string]any {
	return r.healthSummary(ctx, false)
}

func (r *Runtime) healthSummary(ctx context.Context, probeWrite bool) map[string]any {
	count, countErr := r.store.EventCount(ctx)
	last, lastErr := r.store.LastEventAt(ctx)
	cfg := r.Config()
	result := map[string]any{
		"ok":                      countErr == nil && lastErr == nil && !r.closed.Load(),
		"runtime":                 "local",
		"version":                 runtimeVersion,
		"data_dir":                cfg.DataDir,
		"started_at_ms":           r.started.UnixMilli(),
		"event_count":             count,
		"last_event_at_ms":        last,
		"queue_depth":             r.writer.Depth(),
		"dropped_events":          r.writer.Dropped(),
		"write_failures":          r.writer.Failed(),
		"last_write_at_ms":        r.writer.LastWriteMS(),
		"collector_enabled":       cfg.Collector.Enabled,
		"usage_handle_calls":      r.usageSeen.Load(),
		"last_usage_handle_at_ms": r.lastUsageMS.Load(),
		"last_write_error":        r.writer.LastError(),
		"response_observer":       r.responseObserverHealth(),
		"revision":                r.EventRevision(),
	}
	if probeWrite {
		if err := r.store.PingWrite(ctx); err != nil {
			result["write_probe_error"] = err.Error()
		}
	}
	if countErr != nil {
		result["error"] = countErr.Error()
	} else if lastErr != nil {
		result["error"] = lastErr.Error()
	}
	return result
}

// SetAuthList supplies the least-privileged host callback used by local inspection.
func (r *Runtime) SetAuthList(list func() ([]pluginapi.HostAuthFileEntry, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.authList = list
}

// SetAuthGet supplies the host callback used to inspect provider-owned metadata
// without exposing the credential payload to the management UI.
func (r *Runtime) SetAuthGet(get func(string) (pluginapi.HostAuthGetResponse, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.authGet = get
}

func (r *Runtime) SetHTTPDo(do func(context.Context, string, string, http.Header, []byte) (pricesync.HTTPResponse, error)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.httpDo = do
}


// cpaConnectionConfigError returns a zh-friendly error distinguishing empty BaseURL,
// empty ManagementKey, and a missing host httpDo callback (used by callCPA / inspection).
func cpaConnectionConfigError(connection connection, do func(context.Context, string, string, http.Header, []byte) (pricesync.HTTPResponse, error)) error {
	if do == nil {
		return fmt.Errorf("host httpDo is not available")
	}
	if connection.BaseURL == "" {
		return fmt.Errorf("CPA 管理 API 地址未配置")
	}
	if connection.ManagementKey == "" {
		return fmt.Errorf("CPA 管理密钥未配置")
	}
	return nil
}

// cpaConnectionConfigErrorEN is the English counterpart for non-i18n English call sites.
func cpaConnectionConfigErrorEN(connection connection, do func(context.Context, string, string, http.Header, []byte) (pricesync.HTTPResponse, error)) error {
	if do == nil {
		return fmt.Errorf("host httpDo is not available")
	}
	if connection.BaseURL == "" {
		return fmt.Errorf("CPA management API URL is not configured")
	}
	if connection.ManagementKey == "" {
		return fmt.Errorf("CPA management key is not configured")
	}
	return nil
}

func (r *Runtime) ExecuteCandidate(ctx context.Context, id int64, action string) error {
	if action == "ignore" || action == "resolve" {
		if err := r.store.ResolveCandidate(ctx, id, action); err != nil {
			return err
		}
		r.PublishEvent(DomainActions)
		return nil
	}
	candidate, err := r.store.Candidate(ctx, id)
	if err != nil {
		return err
	}
	r.mu.Lock()
	connection, do := r.connection, r.httpDo
	r.mu.Unlock()
	if err := cpaConnectionConfigErrorEN(connection, do); err != nil {
		return err
	}
	base, err := url.Parse(connection.BaseURL)
	if err != nil || base.Scheme == "" || base.Host == "" {
		return fmt.Errorf("invalid CPA Base URL")
	}
	headers := http.Header{"Authorization": []string{"Bearer " + connection.ManagementKey}, "Accept": []string{"application/json"}}
	var method, v8Route, v0Route string
	var body []byte
	switch action {
	case "enable":
		method = http.MethodPatch
		v8Route, v0Route = "/v8/management/credentials/status", "/v0/management/auth-files/status"
		headers.Set("Content-Type", "application/json")
		body, _ = json.Marshal(map[string]any{"name": candidate.AuthFileName, "auth_index": candidate.AuthIndex, "disabled": false})
	case "delete":
		method = http.MethodDelete
		q := url.Values{"name": {candidate.AuthFileName}}.Encode()
		v8Route = "/v8/management/credentials?" + q
		v0Route = "/v0/management/auth-files?" + q
	default:
		return fmt.Errorf("unsupported candidate action")
	}
	invoke := func(route string) (pricesync.HTTPResponse, error) {
		ref, parseErr := url.Parse(route)
		if parseErr != nil {
			return pricesync.HTTPResponse{}, parseErr
		}
		return do(ctx, method, base.ResolveReference(ref).String(), headers, body)
	}
	response, err := invoke(v8Route)
	if err == nil && (response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusMethodNotAllowed) {
		response, err = invoke(v0Route)
	}
	if err != nil {
		return err
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return fmt.Errorf("CPA action returned HTTP %d", response.StatusCode)
	}
	if err := r.store.ResolveCandidate(ctx, id, action); err != nil {
		return err
	}
	r.PublishEvent(DomainActions)
	return nil
}

func (r *Runtime) RunInspection(ctx context.Context) (map[string]any, error) {
	return r.runInspection(ctx, "manual", "")
}

// CancelInspection requests cancellation of the active local inspection.
func (r *Runtime) CancelInspection() bool {
	return r.CancelInspectionRun(0)
}

// CancelInspectionRun cancels the active local inspection, optionally verifying
// that its run ID matches runID when runID > 0.
func (r *Runtime) CancelInspectionRun(runID int64) bool {
	r.inspectionRunMu.Lock()
	defer r.inspectionRunMu.Unlock()
	if r.inspectionCancel == nil {
		return false
	}
	if runID > 0 && r.inspectionRunID > 0 && r.inspectionRunID != runID {
		return false
	}
	r.inspectionCancel()
	return true
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return "unknown"
}

func (r *Runtime) Close() error {
	if r == nil || !r.closed.CompareAndSwap(false, true) {
		return nil
	}
	if r.events != nil {
		r.events.NotifyShutdown()
	}
	// Wait for an in-flight observation callback to finish enqueueing before drain.
	if r.responseObserver != nil {
		r.responseObserver.mu.Lock()
		r.responseObserver.mu.Unlock()
	}
	r.CancelInspection()
	r.cancel()
	done := make(chan error, 1)
	go func() {
		r.wait.Wait()
		done <- r.store.Close() // Still release the store if Close times out first.
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		return fmt.Errorf("local runtime did not stop within 10 seconds")
	}
}
