package ingest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/pricing"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/responsemodel"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/store"
)

type Writer struct {
	mu          sync.Mutex
	stopped     bool
	queue       chan store.Event
	store       *store.Store
	batchSize   int
	onCommitted func([]store.Event)
	lastWriteMS atomic.Int64
	dropped     atomic.Int64
	failed      atomic.Int64
	lastErr     atomic.Value
}

func NewWriter(database *store.Store, capacity, batchSize int, onCommitted func([]store.Event)) *Writer {
	return &Writer{queue: make(chan store.Event, capacity), store: database, batchSize: batchSize, onCommitted: onCommitted}
}

func (w *Writer) Enqueue(record pluginapi.UsageRecord) {
	w.EnqueueEvent(ToEvent(record))
}

func (w *Writer) EnqueueEvent(event store.Event) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		w.dropped.Add(1)
		return
	}
	select {
	case w.queue <- event:
	default:
		w.dropped.Add(1)
	}
}

func (w *Writer) Run(ctx context.Context) {
	flushEvery := time.NewTicker(500 * time.Millisecond)
	defer flushEvery.Stop()
	batch := make([]store.Event, 0, w.batchSize)
	// In-flight writes and the final retry share the eight-second shutdown budget.
	writeParent, cancelWrites := context.WithCancel(context.Background())
	defer cancelWrites()
	stopShutdown := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(8 * time.Second)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancelWrites()
		case <-writeParent.Done():
		}
	})
	defer stopShutdown()
	flush := func() {
		if len(batch) == 0 {
			return
		}
		writeCtx, cancel := context.WithTimeout(writeParent, 8*time.Second)
		_, committed, err := w.store.InsertEventsCommitted(writeCtx, batch)
		cancel()
		if err != nil {
			w.failed.Add(int64(len(batch)))
			w.lastErr.Store(err.Error())
			if keepUnflushedBatch(err) {
				return
			}
		} else {
			w.lastErr.Store("")
			w.lastWriteMS.Store(time.Now().UnixMilli())
			if len(committed) > 0 && w.onCommitted != nil {
				w.onCommitted(committed)
			}
		}
		batch = batch[:0]
	}
	shutdown := func() {
		// Serialize acceptance with shutdown: nothing can arrive after the drain.
		w.mu.Lock()
		w.stopped = true
		w.mu.Unlock()
		for len(w.queue) > 0 {
			batch = append(batch, <-w.queue)
		}
		// ponytail: one bounded final transaction; chunk only if queue size demands it.
		shutdownCtx := writeParent
		for len(batch) > 0 {
			flush()
			if len(batch) == 0 {
				return
			}
			select {
			case <-shutdownCtx.Done():
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	for {
		if ctx.Err() != nil {
			shutdown()
			return
		}
		queue := w.queue
		if len(batch) >= w.batchSize {
			queue = nil // Retained busy batches must retry before accepting more.
		}
		select {
		case event := <-queue:
			batch = append(batch, event)
			if len(batch) >= w.batchSize {
				flush()
			}
		case <-flushEvery.C:
			flush()
		case <-ctx.Done():
			shutdown()
			return
		}
	}
}

func (w *Writer) Depth() int         { return len(w.queue) }
func (w *Writer) Dropped() int64     { return w.dropped.Load() }
func (w *Writer) Failed() int64      { return w.failed.Load() }
func (w *Writer) LastWriteMS() int64 { return w.lastWriteMS.Load() }
func (w *Writer) LastError() string {
	value, _ := w.lastErr.Load().(string)
	return value
}

// DecodeEvent accepts the SDK usage payload plus our backward-compatible
// response_model extension. CPA's official UsageRecord.ResponseModel is the
// primary source; the reflection fallback keeps direct typed calls compatible
// with both old and new pluginapi versions without a compile-time field access.
// If the official value is unavailable, responseModel/response_model are accepted
// as legacy producer extensions. Nothing is inferred from Model, Alias, or headers.
// Response metadata never changes event identity or billing fields.
func DecodeEvent(raw []byte) (store.Event, error) {
	var payload struct {
		pluginapi.UsageRecord
		OfficialResponseModel *string `json:"ResponseModel"`
		CamelResponseModel    *string `json:"responseModel"`
		SnakeResponseModel    *string `json:"response_model"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return store.Event{}, err
	}
	event := ToEvent(payload.UsageRecord)
	for _, candidate := range []*string{payload.OfficialResponseModel, payload.CamelResponseModel, payload.SnakeResponseModel} {
		if candidate == nil {
			continue
		}
		if value := strings.TrimSpace(*candidate); value != "" {
			event.ResponseModel = value
			break
		}
	}
	return event, nil
}

// typedResponseModel reads the official field when this plugin is built against
// a newer CPA SDK, while remaining source-compatible with older SDK structs.
func typedResponseModel(record pluginapi.UsageRecord) string {
	field := reflect.ValueOf(record).FieldByName("ResponseModel")
	if field.IsValid() && field.Kind() == reflect.String {
		return strings.TrimSpace(field.String())
	}
	return ""
}

func ToEvent(record pluginapi.UsageRecord) store.Event {
	at := record.RequestedAt
	if at.IsZero() || at.UnixMilli() <= 0 {
		at = time.Now()
	}
	failure := sanitize(record.Failure.Body, 1_024)
	headers, _ := json.Marshal(selectHeaders(record.ResponseHeaders))
	model := strings.TrimSpace(record.Model)
	if model == "" {
		model = "unknown"
	}
	event := store.Event{
		TimestampMS:            at.UnixMilli(),
		Provider:               strings.TrimSpace(record.Provider),
		ExecutorType:           strings.TrimSpace(record.ExecutorType),
		Model:                  model,
		ResponseModel:          typedResponseModel(record),
		Alias:                  strings.TrimSpace(record.Alias),
		APIKeyHash:             digest(record.APIKey),
		AuthID:                 strings.TrimSpace(record.AuthID),
		AuthIndex:              strings.TrimSpace(record.AuthIndex),
		AuthType:               strings.TrimSpace(record.AuthType),
		Source:                 strings.TrimSpace(record.Source),
		BaseURL:                store.SanitizeBaseURL(record.BaseURL),
		AccountID:              strings.TrimSpace(record.AccountID),
		ReasoningEffort:        strings.TrimSpace(record.ReasoningEffort),
		ServiceTier:            strings.TrimSpace(record.ServiceTier),
		InputTokens:            record.Detail.InputTokens,
		OutputTokens:           record.Detail.OutputTokens,
		ReasoningTokens:        record.Detail.ReasoningTokens,
		CachedTokens:           record.Detail.CachedTokens,
		CacheReadTokens:        record.Detail.CacheReadTokens,
		CacheCreationTokens:    record.Detail.CacheCreationTokens,
		TotalTokens:            record.Detail.TotalTokens,
		LatencyMS:              record.Latency.Milliseconds(),
		TTFTMS:                 record.TTFT.Milliseconds(),
		Failed:                 record.Failed,
		FailStatusCode:         record.Failure.StatusCode,
		FailSummary:            failure,
		ResponseHeadersJSON:    string(headers),
		ResponseCorrelationKey: responsemodel.CorrelationKey(record.AuthID, record.ResponseHeaders),
	}
	if event.TotalTokens == 0 {
		u := pricing.Usage{Provider: event.Provider, ExecutorType: event.ExecutorType}
		switch {
		case pricing.IndependentCacheBuckets(u):
			event.TotalTokens = event.InputTokens + event.CacheReadTokens + event.CacheCreationTokens + event.OutputTokens
		case pricing.SeparateReasoningOutput(u):
			event.TotalTokens = event.InputTokens + event.OutputTokens + event.ReasoningTokens
		default:
			event.TotalTokens = event.InputTokens + event.OutputTokens
		}
	}
	event.Hash = eventHash(event)
	return event
}

func eventHash(event store.Event) string {
	value := strings.Join([]string{
		strconvInt(event.TimestampMS), event.Provider, event.Model, event.Alias, event.APIKeyHash, event.AuthID, event.AuthIndex,
		strconvInt(event.InputTokens), strconvInt(event.OutputTokens), strconvInt(event.TotalTokens), strconvInt(event.LatencyMS),
		strconvInt(int64(event.FailStatusCode)), event.FailSummary, event.ResponseHeadersJSON,
	}, "\x00")
	return digest(value)
}

func digest(value string) string {
	if strings.TrimSpace(value) == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

func sanitize(value string, limit int) string {
	value = strings.Join(strings.Fields(value), " ")
	if len(value) > limit {
		cut := limit
		for cut > 0 && !utf8.RuneStart(value[cut]) {
			cut--
		}
		return value[:cut] + "…"
	}
	return value
}

func selectHeaders(headers map[string][]string) map[string][]string {
	result := map[string][]string{}
	targets := []string{"X-Request-ID", "Request-ID", "X-Goog-Request-ID", "X-Trace-ID", "X-Ratelimit-Reset", "X-Ratelimit-Reset-After", "Retry-After"}
	for _, target := range targets {
		for k, values := range headers {
			if strings.EqualFold(k, target) && len(values) > 0 {
				result[target] = append(result[target], values...)
			}
		}
	}
	return result
}

func strconvInt(value int64) string { return strconv.FormatInt(value, 10) }

func keepUnflushedBatch(err error) bool {
	return store.IsBusy(err) || store.IsCorrupt(err)
}
