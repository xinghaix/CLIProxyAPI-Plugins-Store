package credentials

import "testing"

func TestExtractJSONFromMixedText(t *testing.T) {
	input := "header 第1张 >>> {\"type\":\"codex\",\"email\":\"one@example.com\"} footer {\"type\":\"codex\",\"email\":\"two@example.com\"}"
	records, err := ExtractJSON(input)
	if err != nil {
		t.Fatal(err)
	}
	if len(records) != 2 || records[0].Index != 1 || records[1].Index != 2 {
		t.Fatalf("unexpected records: %#v", records)
	}
}

func TestExtractJSONArray(t *testing.T) {
	records, err := ExtractJSON("prefix [{\"type\":\"codex\"},{\"type\":\"codex\"}] suffix")
	if err != nil || len(records) != 2 {
		t.Fatalf("unexpected result: %#v, %v", records, err)
	}
}

func TestNestedObjectIsNotDuplicated(t *testing.T) {
	records, err := ExtractJSON("log {\"outer\":{\"type\":\"codex\"}} tail")
	if err != nil || len(records) != 1 {
		t.Fatalf("unexpected result: %#v, %v", records, err)
	}
}

func TestIgnoresUnrelatedBrokenJSON(t *testing.T) {
	records, err := ExtractJSON("log {broken [still broken\n valid {\"type\":\"codex\"}")
	if err != nil || len(records) != 1 {
		t.Fatalf("unexpected result: %#v, %v", records, err)
	}
}

func TestRedact(t *testing.T) {
	records, err := ExtractJSON("{\"access_token\":\"eyJabc.def.ghi\",\"email\":\"demo@example.com\"}")
	if err != nil {
		t.Fatal(err)
	}
	redacted := Redact(records[0].Data).(map[string]any)
	if redacted["access_token"] != "[REDACTED]" || redacted["email"] != "demo@example.com" {
		t.Fatalf("unexpected redaction: %#v", redacted)
	}
}

func TestRejectNonObjectArray(t *testing.T) {
	if _, err := ExtractJSON("[1, 2]"); err == nil {
		t.Fatal("expected non-object array error")
	}
}
