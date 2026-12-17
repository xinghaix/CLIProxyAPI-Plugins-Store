package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPluginPageAndSubmission(t *testing.T) {
	raw, err := handleMethod("management.register", nil)
	if err != nil {
		t.Fatal(err)
	}
	var reg struct{ Result managementRegistration }
	if err = json.Unmarshal(raw, &reg); err != nil {
		t.Fatal(err)
	}
	if len(reg.Result.Routes) != 1 || len(reg.Result.Resources) != 1 {
		t.Fatal("expected separate routes")
	}
	route := reg.Result.Routes[0]
	page := reg.Result.Resources[0]
	if route.Method != "POST" || page.Menu != "Credential Import" {
		t.Fatal("incorrect registration")
	}
	resource := "/v0/resource/plugins/" + pluginName + page.Path
	action := "/v0/management" + route.Path
	request := func(method, path string) managementResponse {
		t.Helper()
		body, _ := json.Marshal(splitRequest{Text: `label {"type":"example","token":"test-value"} [{"type":"demo"}]`})
		raw, _ := json.Marshal(map[string]any{"Method": method, "Path": path, "Body": body, "Query": map[string][]string{"text": {"{}"}, "import": {"true"}}})
		out, err := handleManagement(raw)
		if err != nil {
			t.Fatal(err)
		}
		var resp struct{ Result managementResponse }
		if err = json.Unmarshal(out, &resp); err != nil {
			t.Fatal(err)
		}
		return resp.Result
	}
	html := request("GET", resource)
	if html.StatusCode != 200 || !strings.Contains(string(html.Body), action) || !strings.Contains(string(html.Body), resource) {
		t.Fatal("GET must only serve the page with matching routes")
	}
	if request("POST", resource).StatusCode != 405 {
		t.Fatal("unexpected resource write")
	}
	preview := request("POST", action)
	var data splitResult
	if preview.StatusCode != 200 || json.Unmarshal(preview.Body, &data) != nil || data.Count != 2 || len(data.Imported) > 0 || strings.Contains(string(preview.Body), "test-value") {
		t.Fatal("incorrect preview")
	}
}
