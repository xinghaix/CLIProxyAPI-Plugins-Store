package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func rpc(t *testing.T, method string, arg any, into any) {
	t.Helper()
	request, err := json.Marshal(arg)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := handleMethod(method, request)
	if err != nil {
		t.Fatal(err)
	}
	var env envelope
	if json.Unmarshal(reply, &env) != nil || !env.OK || json.Unmarshal(env.Result, into) != nil {
		t.Fatalf("%s failed", method)
	}
}

func TestRegistration(t *testing.T) {
	for _, method := range []string{"plugin.register", "plugin.reconfigure"} {
		var reg registration
		rpc(t, method, nil, &reg)
		if reg.SchemaVersion != 1 || !reg.Capabilities.ManagementAPI || reg.Metadata.Name != "CPA Credential Importer" || reg.Metadata.Version != pluginVersion || reg.Metadata.GitHubRepository != "https://github.com/xinghaix/CLIProxyAPI-Plugins-Store/tree/main/plugins/cpa-credential-splitter" {
			t.Fatal(reg)
		}
	}
	var empty struct{}
	rpc(t, "plugin.quiesce", nil, &empty)
	var reg managementRegistration
	rpc(t, "management.register", nil, &reg)
	if len(reg.Routes) != 1 || reg.Routes[0] != (managementRoute{"POST", actionPath}) || len(reg.Resources) != 1 || reg.Resources[0].Menu != "Credential Import" || reg.Resources[0].Path != resourcePath {
		t.Fatal(reg)
	}
}

func body(t *testing.T, text string, save bool) []byte {
	t.Helper()
	b, err := json.Marshal(splitRequest{Text: text, Import: save})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRoutes(t *testing.T) {
	for _, tc := range []struct {
		method, path string
		code         int
	}{
		{"GET", pagePath + "/", 200}, {"GET", "/other", 404}, {"GET", postPath, 405},
		{"PUT", pagePath, 405}, {"POST", pagePath, 405}, {"POST", "/other", 404},
		{"POST", actionPath + "/", 200}, {"POST", postPath, 200},
	} {
		var r managementResponse
		req := map[string]any{"Method": tc.method, "Path": tc.path, "Body": body(t, `{"type":"demo","token":"not-for-preview"}`, false), "Query": map[string][]string{"import": {"true"}}}
		rpc(t, "management.handle", req, &r)
		if r.StatusCode != tc.code || strings.Contains(string(r.Body), "not-for-preview") {
			t.Fatalf("%v: %d", tc, r.StatusCode)
		}
		h := r.Headers
		if h.Get("Cache-Control") != "no-store" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Referrer-Policy") != "no-referrer" {
			t.Fatal(h)
		}
		if tc.method == "GET" && tc.code == 200 {
			if !strings.HasPrefix(h.Get("Content-Type"), "text/html") || !strings.Contains(h.Get("Content-Security-Policy"), "script-src 'nonce-") || !strings.Contains(string(r.Body), postPath) || !strings.Contains(string(r.Body), pagePath) || strings.Contains(string(r.Body), "{{") {
				t.Fatal("invalid page headers or template")
			}
		} else if !strings.HasPrefix(h.Get("Content-Type"), "application/json") {
			t.Fatal(h)
		}
	}
}

func TestRejectedRequestsNeverCallHost(t *testing.T) {
	for _, tc := range []struct {
		payload []byte
		code    int
	}{
		{[]byte("{"), 400}, {[]byte("{}{}"), 400}, {body(t, "  ", true), 400},
		{[]byte(`{"text":"{\"type\":\"demo\"}","write_files":true,"output_dir":"ignored","import":true}`), 400},
		{body(t, `[{},{"type":" "},{"type":42},{"type":"unknown"},{"type":"../test"}]`, true), 400},
		{make([]byte, maxBodyBytes+1), 413},
		{body(t, strings.Repeat("x", (2<<20)+1), true), 413},
		{body(t, strings.Repeat(`{"type":"demo"}`, 201), true), 413},
	} {
		r := split(tc.payload, nil)
		if r.StatusCode != tc.code {
			t.Fatalf("got %d, want %d", r.StatusCode, tc.code)
		}
	}
}

func TestPreviewAndSave(t *testing.T) {
	const text = `["note",{"msg":"bad"},{"type":"demo","email":"a@example.invalid","private_key":"hidden-1","n":9007199254740993},{"type":"demo","nested":{"token":"hidden-2"}}]`
	for _, tc := range []struct {
		save                  bool
		failAt, status, saved int
	}{
		{false, 0, 200, 0}, {true, 0, 200, 2}, {true, 1, 502, 0}, {true, 2, 502, 1},
	} {
		var names []string
		calls := 0
		host := func(method string, arg any) (json.RawMessage, error) {
			calls++
			req := arg.(hostAuthSaveRequest)
			if method != "host.auth.save" || !strings.HasPrefix(req.Name, "demo-") || !strings.HasSuffix(req.Name, ".json") {
				t.Fatal("invalid save request")
			}
			if calls == 1 && (!strings.Contains(string(req.JSON), "9007199254740993") || !strings.Contains(string(req.JSON), "hidden-1") || !strings.Contains(req.Name, "a@example.invalid-")) {
				t.Fatal("incorrect credential or name")
			}
			if calls == tc.failAt {
				return nil, errors.New("failed to write auth file: /private/hidden-1: permission denied")
			}
			names = append(names, req.Name)
			return json.RawMessage(`{}`), nil
		}
		r := split(body(t, text, tc.save), host)
		var data splitResult
		if r.StatusCode != tc.status || json.Unmarshal(r.Body, &data) != nil || data.Count != 2 || len(data.Records) != 2 || data.Records[0].Email != "a@example.invalid" || data.Records[0].Type != "demo" || len(data.Skipped) != 1 || data.Skipped[0] != 1 {
			t.Fatalf("bad response for %+v", tc)
		}
		if strings.Contains(string(r.Body), "hidden-") || strings.Contains(string(r.Body), "/private/") {
			t.Fatal("sensitive data returned")
		}
		if len(data.Imported) != tc.saved || len(names) != tc.saved {
			t.Fatal("incorrect saved count")
		}
		for i, n := range names {
			if data.Imported[i] != n {
				t.Fatal("saved names mismatch")
			}
		}
		if tc.failAt > 0 {
			if calls != tc.failAt || data.FailedIndex != tc.failAt+1 || !strings.Contains(data.Error, "permission denied") {
				t.Fatal("bad partial result")
			}
		} else if calls != tc.saved || data.FailedIndex != 0 || data.Error != "" {
			t.Fatal("unexpected host call or error")
		}
	}
}

func TestSaveErrorSummary(t *testing.T) {
	for _, detail := range []string{"no space left on device", "unsupported host callback", "invalid auth weight", "disk full"} {
		if saveErrorSummary(errors.New("host: "+detail+": secret")) != detail {
			t.Fatal(detail)
		}
	}
	if strings.Contains(saveErrorSummary(errors.New("secret")), "secret") {
		t.Fatal("echoed unknown host message")
	}
}
