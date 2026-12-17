package credentials

import (
	"strings"
	"testing"
)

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

func TestRejectNonObjectArray(t *testing.T) {
	if _, err := ExtractJSON("[1, 2]"); err == nil {
		t.Fatal("expected non-object array error")
	}
}
func TestMixedArraysAndMalformedWrappers(t *testing.T) {
	records, err := ExtractJSON(`log [null,"{\"type\":\"fake\"}",{"type":"real","s":"}\"{"},[3,{"type":"second"}]] {bad {"type":"third"}}`)
	if err != nil || len(records) != 3 || records[0].Provider() != "real" || records[1].Provider() != "second" || records[2].Provider() != "third" {
		t.Fatalf("unexpected extraction: %v, %v", records, err)
	}
}

func TestLimits(t *testing.T) {
	for _, tc := range []struct {
		text string
		want error
	}{
		{strings.Repeat("x", MaxTextBytes+1), ErrTooLarge},
		{strings.Repeat("{}", MaxRecords+1), ErrTooMany},
		{strings.Repeat("{", MaxTextBytes), errTooDeep},
		{strings.Repeat("[", MaxTextBytes), errTooDeep},
	} {
		if r, err := ExtractJSON(tc.text); err != tc.want || len(r) > 0 {
			t.Fatal("expected limit", tc.want, err)
		}
	}
	text := strings.Repeat("{}", MaxRecords)
	r, err := ExtractJSON(text + strings.Repeat(" ", MaxTextBytes-len(text)))
	if err != nil || len(r) != MaxRecords {
		t.Fatal("rejected exact limits")
	}
}

func TestReadableSafeNames(t *testing.T) {
	records, err := ExtractJSON(`[{"type":"demo","email":"../folder\\a@b.com"},{"type":"demo"}]`)
	if err != nil {
		t.Fatal(err)
	}
	name := records[0].Filename()
	if strings.ContainsAny(name, "/\\") || !strings.HasPrefix(name, "demo-folder-a@b.com-") || name == records[0].Filename() || !strings.HasSuffix(records[1].Filename(), "-002.json") {
		t.Fatal(name)
	}
}
