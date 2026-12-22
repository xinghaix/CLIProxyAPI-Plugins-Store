package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"github.com/xinghaix/CLIProxyAPI-Plugins-Store/plugins/cpa-manager-plus/go/internal/app"
)

func TestResourceFileForPath(t *testing.T) {
	for _, requestPath := range []string{resourceAppPath, resourceAppPath + "/"} {
		file, ok := resourceFileForPath(requestPath)
		if !ok || file != "web-dist/index.html" {
			t.Fatalf("resourceFileForPath(%q) = %q, %v", requestPath, file, ok)
		}
	}
	if _, ok := resourceFileForPath("/v0/resource/plugins/cpa-manager-plus/../main.go"); ok {
		t.Fatal("path traversal must not resolve")
	}
}

func TestManagementRegistrationIsLocal(t *testing.T) {
	registration := managementRegistration()
	if len(registration.Routes) != 3 {
		t.Fatalf("routes = %#v", registration.Routes)
	}
	foundAPI := false
	foundWait := false
	for _, route := range registration.Routes {
		if route.Method == http.MethodPost && route.Path == managementAPIPathRel {
			foundAPI = true
		}
		if route.Method == http.MethodGet && route.Path == managementEventsWaitPathRel {
			foundWait = true
		}
	}
	if !foundAPI || !foundWait {
		t.Fatalf("expected api and events/wait routes, got %#v", registration.Routes)
	}
}

func TestPluginRegistrationExposesUsagePlugin(t *testing.T) {
	registration := pluginRegistration()
	if !registration.Capabilities.ManagementAPI || !registration.Capabilities.UsagePlugin {
		t.Fatalf("capabilities = %#v", registration.Capabilities)
	}
	if registration.Metadata.Version != "0.5.53" {
		t.Fatalf("version = %s", registration.Metadata.Version)
	}
	if registration.Metadata.GitHubRepository != "https://github.com/xinghaix/CLIProxyAPI-Plugins-Store/tree/main/plugins/cpa-manager-plus" {
		t.Fatalf("repository = %s", registration.Metadata.GitHubRepository)
	}
	if registration.SchemaVersion != pluginabi.SchemaVersion {
		t.Fatalf("schema version = %d, want %d", registration.SchemaVersion, pluginabi.SchemaVersion)
	}
	for _, field := range registration.Metadata.ConfigFields {
		if strings.Contains(field.Name, "manager") || strings.Contains(field.Name, "proxy") {
			t.Fatalf("external manager field remained: %s", field.Name)
		}
	}
}

func TestSchemaNegotiationRejectsV7AndNegotiatesV8(t *testing.T) {
	if _, err := negotiatePluginSchemaVersion(6); err == nil {
		t.Fatal("expected v7 schema 6 to be rejected")
	}
	if got, err := negotiatePluginSchemaVersion(pluginabi.SchemaVersionSchedulerPickCancel); err != nil || got != pluginabi.SchemaVersionSchedulerPickCancel {
		t.Fatalf("negotiate(11) = (%d, %v), want (11, nil)", got, err)
	}
	if got, err := negotiatePluginSchemaVersion(pluginabi.SchemaVersion); err != nil || got != pluginabi.SchemaVersion {
		t.Fatalf("negotiate(%d) = (%d, %v)", pluginabi.SchemaVersion, got, err)
	}
	if got, err := negotiatePluginSchemaVersion(pluginabi.SchemaVersion + 10); err != nil || got != pluginabi.SchemaVersion {
		t.Fatalf("negotiate(future) = (%d, %v), want (%d, nil)", got, err, pluginabi.SchemaVersion)
	}
}

func TestEventsWaitDoesNotDeadlockOnQuiesce(t *testing.T) {
	dataDir := t.TempDir()
	rawCfg, _ := json.Marshal(lifecycleRequest{
		SchemaVersion: pluginabi.SchemaVersion,
		ConfigYAML:    []byte("data_dir: " + dataDir + "\n"),
	})
	if _, err := handleMethod(pluginabi.MethodPluginRegister, rawCfg); err != nil {
		t.Fatalf("register failed: %v", err)
	}
	t.Cleanup(stopRuntime)

	// Sync baseline revision.
	syncReq, _ := json.Marshal(managementRequest{
		ManagementRequest: pluginapi.ManagementRequest{
			Method: http.MethodGet,
			Path:   managementEventsWaitPathAbs + "?since=0",
		},
	})
	syncRaw, err := handleMethod(pluginabi.MethodManagementHandle, syncReq)
	if err != nil {
		t.Fatalf("sync wait failed: %v", err)
	}
	var env envelope
	if err := json.Unmarshal(syncRaw, &env); err != nil || !env.OK {
		t.Fatalf("sync bad envelope: %s", syncRaw)
	}
	var mgmtResp managementResponse
	if err := json.Unmarshal(env.Result, &mgmtResp); err != nil {
		t.Fatalf("decode mgmtResp: %v", err)
	}
	var waitResp app.EventsWaitResponse
	if err := json.Unmarshal(mgmtResp.Body, &waitResp); err != nil {
		t.Fatalf("decode waitResp: %v", err)
	}
	if waitResp.Reason != "sync" || waitResp.Revision.Seq == 0 {
		t.Fatalf("unexpected sync response: %+v", waitResp)
	}

	// Start a blocking long-poll, then trigger plugin.quiesce; it must wake immediately without deadlocking runtimeState.
	done := make(chan app.EventsWaitResponse, 1)
	go func() {
		waitReq, _ := json.Marshal(managementRequest{
			ManagementRequest: pluginapi.ManagementRequest{
				Method: http.MethodGet,
				Path:   fmt.Sprintf("%s?since=%d&timeout=10", managementEventsWaitPathAbs, waitResp.Revision.Seq),
			},
		})
		raw, errCall := handleMethod(pluginabi.MethodManagementHandle, waitReq)
		if errCall != nil {
			t.Errorf("blocking wait err: %v", errCall)
			return
		}
		var e envelope
		var mr managementResponse
		var wr app.EventsWaitResponse
		_ = json.Unmarshal(raw, &e)
		_ = json.Unmarshal(e.Result, &mr)
		_ = json.Unmarshal(mr.Body, &wr)
		done <- wr
	}()

	time.Sleep(40 * time.Millisecond)
	if _, err := handleMethod(methodPluginQuiesce, nil); err != nil {
		t.Fatalf("quiesce failed: %v", err)
	}

	select {
	case got := <-done:
		if got.Changed || got.Reason != "shutdown" {
			t.Fatalf("expected shutdown wakeup, got %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("events/wait deadlocked or did not wake on plugin.quiesce")
	}
}

func TestEnvelope(t *testing.T) {
	body, err := okEnvelope(map[string]string{"runtime": "local"})
	if err != nil {
		t.Fatal(err)
	}
	var parsed envelope
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatal(err)
	}
	if !parsed.OK || !strings.Contains(string(parsed.Result), "local") {
		t.Fatalf("unexpected envelope: %s", body)
	}
}

func TestDecodeHostAuthList(t *testing.T) {
	tests := []struct {
		name         string
		raw          string
		wantNames    []string
		wantProvider []string
		wantErr      bool
	}{
		{
			name:         "host files wrapper",
			raw:          `{"files":[{"name":"codex.json","provider":"codex","auth_index":"codex-1"}]}`,
			wantNames:    []string{"codex.json"},
			wantProvider: []string{"codex"},
		},
		{
			name: "empty files wrapper",
			raw:  `{"files":[]}`,
		},
		{
			name:      "top level array",
			raw:       `[{"name":"xai.json","provider":"xai"}]`,
			wantNames: []string{"xai.json"},
		},
		{
			name:      "legacy items wrapper",
			raw:       `{"items":[{"name":"items.json","provider":"codex"}]}`,
			wantNames: []string{"items.json"},
		},
		{
			name:      "legacy auths wrapper",
			raw:       `{"auths":[{"name":"auths.json","provider":"xai"}]}`,
			wantNames: []string{"auths.json"},
		},
		{
			name:      "files takes precedence",
			raw:       `{"files":[{"name":"files.json","provider":"codex"}],"items":[{"name":"items.json","provider":"xai"}]}`,
			wantNames: []string{"files.json"},
		},
		{
			name:    "unknown wrapper",
			raw:     `{"entries":[]}`,
			wantErr: true,
		},
		{
			name:    "invalid JSON",
			raw:     `{`,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			entries, err := decodeHostAuthList(json.RawMessage(tt.raw))
			if (err != nil) != tt.wantErr {
				t.Fatalf("decodeHostAuthList() error = %v, wantErr %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if len(entries) != len(tt.wantNames) {
				t.Fatalf("entry count = %d, want %d", len(entries), len(tt.wantNames))
			}
			for index, wantName := range tt.wantNames {
				if entries[index].Name != wantName {
					t.Errorf("entries[%d].Name = %q, want %q", index, entries[index].Name, wantName)
				}
				if index < len(tt.wantProvider) && entries[index].Provider != tt.wantProvider[index] {
					t.Errorf("entries[%d].Provider = %q, want %q", index, entries[index].Provider, tt.wantProvider[index])
				}
			}
		})
	}
}

func TestHandleMethodQuiesce(t *testing.T) {
	body, err := handleMethod(methodPluginQuiesce, nil)
	if err != nil {
		t.Fatal(err)
	}
	var parsed envelope
	if err := json.Unmarshal(body, &parsed); err != nil {
		t.Fatal(err)
	}
	if !parsed.OK {
		t.Fatalf("quiesce envelope = %s", body)
	}
	unknown, err := handleMethod("plugin.unknown", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(unknown, &parsed); err != nil {
		t.Fatal(err)
	}
	if parsed.OK {
		t.Fatal("unknown method must not be ok")
	}
}

func TestHandleUsageMalformedJSONIsAccepted(t *testing.T) {
	_, err := handleMethod("usage.handle", []byte(`{"RequestedAt":1,"Latency":"1s"}`))
	if err != nil {
		t.Fatal(err)
	}
}
