package app

import (
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestEventHubSyncImmediateResetAndDomainFilter(t *testing.T) {
	origMin := minEventsWaitTimeout
	origCoalesce := eventsWaitCoalesce
	minEventsWaitTimeout = 20 * time.Millisecond
	eventsWaitCoalesce = 10 * time.Millisecond
	t.Cleanup(func() {
		minEventsWaitTimeout = origMin
		eventsWaitCoalesce = origCoalesce
	})

	hub := NewEventHub()

	syncResp := hub.Wait(0, DomainAll, time.Second, "", nil)
	if syncResp.Changed || syncResp.Reason != "sync" || syncResp.Revision.Seq != 1 {
		t.Fatalf("unexpected sync response: %+v", syncResp)
	}

	// Immediate return when since < current.
	hub.Publish(DomainUsage)
	imm := hub.Wait(1, DomainUsage, time.Second, "", nil)
	if !imm.Changed || imm.Reason != "changed" || imm.Revision.Seq != 2 {
		t.Fatalf("expected immediate usage change, got %+v", imm)
	}

	// Reset when since > current.
	resetResp := hub.Wait(99, DomainAll, time.Second, "", nil)
	if !resetResp.Changed || !resetResp.Reset || resetResp.Reason != "changed" {
		t.Fatalf("expected reset change, got %+v", resetResp)
	}

	// Domain filtering: publishing prices must not wake a usage-only waiter.
	base := hub.Snapshot().Seq
	var wg sync.WaitGroup
	var usageOnly EventsWaitResponse
	wg.Add(1)
	go func() {
		defer wg.Done()
		usageOnly = hub.Wait(base, DomainUsage, 100*time.Millisecond, "", nil)
	}()
	time.Sleep(25 * time.Millisecond)
	hub.Publish(DomainPrices)
	wg.Wait()
	if usageOnly.Changed || usageOnly.Reason != "timeout" {
		t.Fatalf("expected timeout on unrelated domain, got %+v", usageOnly)
	}

	// Matching domain wakes immediately.
	base2 := hub.Snapshot().Seq
	var inspResp EventsWaitResponse
	wg.Add(1)
	go func() {
		defer wg.Done()
		inspResp = hub.Wait(base2, DomainInspection, 2*time.Second, "", nil)
	}()
	time.Sleep(25 * time.Millisecond)
	hub.Publish(DomainInspection)
	wg.Wait()
	if !inspResp.Changed || inspResp.Reason != "changed" || len(inspResp.Domains) != 1 || inspResp.Domains[0] != "inspection" {
		t.Fatalf("expected inspection wakeup, got %+v", inspResp)
	}
}

func TestEventHubHostContextWaitCancel(t *testing.T) {
	origMin := minEventsWaitTimeout
	minEventsWaitTimeout = 20 * time.Millisecond
	t.Cleanup(func() { minEventsWaitTimeout = origMin })

	hub := NewEventHub()
	release := make(chan struct{})
	waitFn := func(callbackID string, timeoutMS int64) (pluginapi.HostContextWaitResponse, error) {
		if callbackID != "cb-42" {
			t.Errorf("unexpected callbackID=%q", callbackID)
		}
		<-release
		return pluginapi.HostContextWaitResponse{Done: true, Reason: "canceled"}, nil
	}

	done := make(chan EventsWaitResponse, 1)
	go func() {
		done <- hub.Wait(hub.Snapshot().Seq, DomainAll, 5*time.Second, "cb-42", waitFn)
	}()
	time.Sleep(30 * time.Millisecond)
	close(release)

	select {
	case resp := <-done:
		if resp.Changed || resp.Reason != "canceled" {
			t.Fatalf("expected canceled response, got %+v", resp)
		}
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("EventHub.Wait did not exit on host context cancel")
	}
}
