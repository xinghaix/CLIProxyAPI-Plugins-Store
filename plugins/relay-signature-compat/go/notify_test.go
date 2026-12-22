package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func callEventsWait(t *testing.T, queryPath, callbackID string) eventsWaitResponse {
	t.Helper()
	raw, _ := json.Marshal(managementRequest{
		Method:         http.MethodGet,
		Path:           queryPath,
		HostCallbackID: callbackID,
	})
	res, err := handleMethod(pluginabi.MethodManagementHandle, raw)
	if err != nil {
		t.Fatalf("events/wait err=%v", err)
	}
	var env envelope
	if err := json.Unmarshal(res, &env); err != nil || !env.OK {
		t.Fatalf("events/wait bad envelope: err=%v res=%s", err, res)
	}
	var mgmtResp managementResponse
	if err := json.Unmarshal(env.Result, &mgmtResp); err != nil {
		t.Fatalf("decode managementResponse: %v", err)
	}
	if mgmtResp.StatusCode != http.StatusOK {
		t.Fatalf("events/wait status=%d body=%s", mgmtResp.StatusCode, mgmtResp.Body)
	}
	var out eventsWaitResponse
	if err := json.Unmarshal(mgmtResp.Body, &out); err != nil {
		t.Fatalf("decode eventsWaitResponse: %v body=%s", err, mgmtResp.Body)
	}
	return out
}

func TestEventsWaitSyncImmediateAndReset(t *testing.T) {
	configureTest(t, "diagnostics: false\n")

	syncResp := callEventsWait(t, managementEventsWaitAbs+"?since=0", "")
	if syncResp.Changed || syncResp.Reason != "sync" || syncResp.Revision.Seq == 0 {
		t.Fatalf("unexpected sync response: %+v", syncResp)
	}

	// Asking with an older seq returns immediately.
	base := syncResp.Revision.Seq
	trace("req-older", "rule_hit")
	immediate := callEventsWait(t, fmt.Sprintf("%s?since=%d&timeout_ms=5000", managementEventsWaitAbs, base), "")
	if !immediate.Changed || immediate.Reason != "changed" || immediate.Revision.Seq <= base {
		t.Fatalf("expected immediate change, got %+v", immediate)
	}

	// Asking with a future seq (e.g. after plugin restart) returns reset=true immediately.
	future := callEventsWait(t, fmt.Sprintf("%s?since=%d&timeout_ms=5000", managementEventsWaitAbs, immediate.Revision.Seq+999), "")
	if !future.Changed || !future.Reset || future.Reason != "changed" {
		t.Fatalf("expected reset change for future since, got %+v", future)
	}
}

func TestEventsWaitWakesOnEventAndFiltersDomains(t *testing.T) {
	configureTest(t, "diagnostics: false\n")

	origMin := minLongPollTimeout
	origCoalesce := longPollCoalesceDelay
	minLongPollTimeout = 20 * time.Millisecond
	longPollCoalesceDelay = 10 * time.Millisecond
	t.Cleanup(func() {
		minLongPollTimeout = origMin
		longPollCoalesceDelay = origCoalesce
	})

	base := mgmtHub.snapshot().Seq

	// Wait only for config domain; an events-only mutation must not wake it early.
	var wg sync.WaitGroup
	var cfgResp eventsWaitResponse
	wg.Add(1)
	go func() {
		defer wg.Done()
		cfgResp = callEventsWait(t, fmt.Sprintf("%s?since=%d&domains=config&timeout_ms=120", managementEventsWaitAbs, base), "")
	}()
	time.Sleep(25 * time.Millisecond)
	trace("req-ignore", "rule_hit")
	wg.Wait()
	if cfgResp.Changed || cfgResp.Reason != "timeout" {
		t.Fatalf("expected timeout when only events changed while watching config, got %+v", cfgResp)
	}

	// Now wait for events domain and trigger a diagnostic event.
	base2 := mgmtHub.snapshot().Seq
	var evResp eventsWaitResponse
	start := time.Now()
	wg.Add(1)
	go func() {
		defer wg.Done()
		evResp = callEventsWait(t, fmt.Sprintf("%s?since=%d&domains=events,cache&timeout_ms=3000", managementEventsWaitAbs, base2), "")
	}()
	time.Sleep(30 * time.Millisecond)
	trace("req-wake", "captured")
	wg.Wait()
	elapsed := time.Since(start)
	if !evResp.Changed || evResp.Reason != "changed" || evResp.Revision.Seq <= base2 {
		t.Fatalf("expected live wakeup, got %+v", evResp)
	}
	if elapsed > 1500*time.Millisecond {
		t.Fatalf("wakeup took too long: %v", elapsed)
	}
}

func TestEventsWaitCancelsOnHostContextWait(t *testing.T) {
	configureTest(t, "diagnostics: false\n")

	origMin := minLongPollTimeout
	origWait := waitHostContext
	minLongPollTimeout = 20 * time.Millisecond
	releaseCancel := make(chan struct{})
	waitHostContext = func(callbackID string, timeoutMS int64) (pluginapi.HostContextWaitResponse, error) {
		if callbackID != "cb-cancel-1" {
			t.Errorf("unexpected callbackID=%q", callbackID)
		}
		<-releaseCancel
		return pluginapi.HostContextWaitResponse{Done: true, Reason: "canceled"}, nil
	}
	t.Cleanup(func() {
		minLongPollTimeout = origMin
		waitHostContext = origWait
	})

	base := mgmtHub.snapshot().Seq
	doneCh := make(chan eventsWaitResponse, 1)
	go func() {
		doneCh <- callEventsWait(t, fmt.Sprintf("%s?since=%d&timeout_ms=5000", managementEventsWaitAbs, base), "cb-cancel-1")
	}()
	time.Sleep(30 * time.Millisecond)
	close(releaseCancel)

	select {
	case resp := <-doneCh:
		if resp.Changed || resp.Reason != "canceled" {
			t.Fatalf("expected canceled response, got %+v", resp)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("events/wait did not wake on host.context.wait cancel")
	}
}

func TestEventsWaitWakesOnQuiesceAndRearmsOnReconfigure(t *testing.T) {
	configureTest(t, "diagnostics: false\n")

	origMin := minLongPollTimeout
	minLongPollTimeout = 20 * time.Millisecond
	t.Cleanup(func() {
		minLongPollTimeout = origMin
		configureTest(t, "diagnostics: false\n")
	})

	base := mgmtHub.snapshot().Seq
	doneCh := make(chan eventsWaitResponse, 1)
	go func() {
		doneCh <- callEventsWait(t, fmt.Sprintf("%s?since=%d&timeout_ms=5000", managementEventsWaitAbs, base), "")
	}()
	time.Sleep(30 * time.Millisecond)
	if _, err := handleMethod(pluginabi.MethodPluginQuiesce, []byte(`{}`)); err != nil {
		t.Fatalf("quiesce failed: %v", err)
	}

	select {
	case resp := <-doneCh:
		if resp.Changed || resp.Reason != "shutdown" {
			t.Fatalf("expected shutdown response on quiesce, got %+v", resp)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("events/wait did not wake on plugin.quiesce")
	}

	// Reconfigure should re-arm the hub cleanly.
	raw, _ := json.Marshal(lifecycleRequest{SchemaVersion: pluginabi.SchemaVersion, ConfigYAML: []byte("diagnostics: false\n")})
	if _, err := handleMethod(pluginabi.MethodPluginReconfigure, raw); err != nil {
		t.Fatalf("reconfigure after quiesce failed: %v", err)
	}
	syncResp := callEventsWait(t, managementEventsWaitAbs+"?since=0", "")
	if syncResp.Reason != "sync" {
		t.Fatalf("expected sync after rearm, got %+v", syncResp)
	}
}

func TestSchemaNegotiationDropsV7AndSupportsV8Range(t *testing.T) {
	// v7 (schema 6) must be rejected.
	rawV7, _ := json.Marshal(lifecycleRequest{SchemaVersion: 6, ConfigYAML: []byte("{}")})
	if _, err := handleMethod(pluginabi.MethodPluginRegister, rawV7); err == nil {
		t.Fatal("expected v7 schema 6 to be rejected")
	}

	// v8.1.27 (schema 13) should negotiate 13.
	rawV827, _ := json.Marshal(lifecycleRequest{SchemaVersion: pluginabi.SchemaVersionResponseInterceptorOmitRequestBodies, ConfigYAML: []byte("{}")})
	res, err := handleMethod(pluginabi.MethodPluginRegister, rawV827)
	if err != nil {
		t.Fatalf("expected schema 13 to be accepted, got %v", err)
	}
	var env envelope
	_ = json.Unmarshal(res, &env)
	var reg registration
	_ = json.Unmarshal(env.Result, &reg)
	if reg.SchemaVersion != pluginabi.SchemaVersionResponseInterceptorOmitRequestBodies {
		t.Fatalf("negotiated schema = %d, want %d", reg.SchemaVersion, pluginabi.SchemaVersionResponseInterceptorOmitRequestBodies)
	}

	// v8.1.35 (schema 16) should negotiate pluginabi.SchemaVersion.
	rawV835, _ := json.Marshal(lifecycleRequest{SchemaVersion: pluginabi.SchemaVersion, ConfigYAML: []byte("{}")})
	res2, err := handleMethod(pluginabi.MethodPluginRegister, rawV835)
	if err != nil {
		t.Fatalf("expected schema %d to be accepted, got %v", pluginabi.SchemaVersion, err)
	}
	_ = json.Unmarshal(res2, &env)
	_ = json.Unmarshal(env.Result, &reg)
	if reg.SchemaVersion != pluginabi.SchemaVersion {
		t.Fatalf("negotiated schema = %d, want %d", reg.SchemaVersion, pluginabi.SchemaVersion)
	}
}
