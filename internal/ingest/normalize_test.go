package ingest

import (
	"encoding/json"
	"testing"
	"time"
)

func TestDecodePageV1AndV2(t *testing.T) {
	v1 := []byte(`{"items":[{"record_key":"R-1"}],"next_cursor":"2"}`)
	p, err := DecodePage(SchemaV1, v1)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 1 || p.NextCursor != "2" {
		t.Fatalf("v1 page = %+v", p)
	}

	v2 := []byte(`{"payload":{"items":[{"id":"R-1"}],"page":{"next":"page-3"}}}`)
	p, err = DecodePage(SchemaV2, v2)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Items) != 1 || p.NextCursor != "page-3" {
		t.Fatalf("v2 page = %+v", p)
	}

	if _, err := DecodePage(SchemaV2, []byte(`{"items":[]}`)); err == nil {
		t.Fatal("v2 page without payload should fail")
	}
	if _, err := DecodePage("v9", v1); err == nil {
		t.Fatal("unknown schema version should fail")
	}
}

func TestMapItemV1NormalizesFields(t *testing.T) {
	raw := json.RawMessage(`{
		"record_key": " R-1 ",
		"updated_at": "2026-01-05T10:00:00Z",
		"fields": {
			"display_name": "  Avery Stone  ",
			"tier": null,
			"score": 12.50,
			"active": true,
			"empty": "   ",
			"tags": ["a", "b"]
		}
	}`)
	e, err := MapItem(SchemaV1, raw)
	if err != nil {
		t.Fatal(err)
	}
	if e.RecordKey != "R-1" {
		t.Fatalf("record key = %q", e.RecordKey)
	}
	if !e.UpdatedAt.Equal(time.Date(2026, 1, 5, 10, 0, 0, 0, time.UTC)) {
		t.Fatalf("updated_at = %v", e.UpdatedAt)
	}
	if e.Fields["display_name"] != "Avery Stone" || e.Fields["score"] != "12.50" || e.Fields["active"] != "true" {
		t.Fatalf("fields = %#v", e.Fields)
	}
	if _, ok := e.Fields["tier"]; ok {
		t.Fatalf("null field kept: %#v", e.Fields)
	}
	if _, ok := e.Fields["empty"]; ok {
		t.Fatalf("blank field kept: %#v", e.Fields)
	}
	if e.Fields["tags"] != `["a","b"]` {
		t.Fatalf("tags = %q", e.Fields["tags"])
	}
}

func TestMapItemV2MapsRenamedAttributes(t *testing.T) {
	raw := json.RawMessage(`{
		"id": "R-1",
		"modified_at": "2026-01-06T11:00:00Z",
		"attributes": {"region": "south", "display_name": "Avery Stone"}
	}`)
	e, err := MapItem(SchemaV2, raw)
	if err != nil {
		t.Fatal(err)
	}
	if e.RecordKey != "R-1" || e.Fields["region"] != "south" || e.Fields["display_name"] != "Avery Stone" {
		t.Fatalf("entity = %+v", e)
	}
	if !e.UpdatedAt.Equal(time.Date(2026, 1, 6, 11, 0, 0, 0, time.UTC)) {
		t.Fatalf("updated_at = %v", e.UpdatedAt)
	}
}

func TestMapItemRejectsBadRows(t *testing.T) {
	cases := []json.RawMessage{
		json.RawMessage(`{"updated_at":"2026-01-05T10:00:00Z","fields":{}}`),
		json.RawMessage(`{"record_key":"   ","updated_at":"2026-01-05T10:00:00Z","fields":{}}`),
		json.RawMessage(`{"record_key":"R-1","updated_at":"yesterday","fields":{}}`),
		json.RawMessage(`{"record_key":"R-1","fields":{}}`),
	}
	for _, raw := range cases {
		if _, err := MapItem(SchemaV1, raw); err == nil {
			t.Fatalf("expected error for %s", raw)
		}
	}
}

func TestContentHashIsIndependentOfKeyOrderAndWhitespace(t *testing.T) {
	_, h1, err := ContentHash([]byte(`{"a": 1, "b": [true, null]}`))
	if err != nil {
		t.Fatal(err)
	}
	_, h2, err := ContentHash([]byte(`{"b":[true,null],"a":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if h1 != h2 {
		t.Fatalf("hashes differ: %s vs %s", h1, h2)
	}
	_, h3, err := ContentHash([]byte(`{"a":2,"b":[true,null]}`))
	if err != nil {
		t.Fatal(err)
	}
	if h1 == h3 {
		t.Fatal("different content produced same hash")
	}
}
