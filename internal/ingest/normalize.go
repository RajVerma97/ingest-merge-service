package ingest

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Supported source schema versions. A new source version should only need:
//   - a DecodePage case for its envelope
//   - a MapItem case for its item shape
//
// Raw payloads are stored untouched, so older versions stay replayable.
const (
	SchemaV1 = "v1"
	SchemaV2 = "v2"
)

func SupportedSchema(version string) bool {
	return version == SchemaV1 || version == SchemaV2
}

// Page is one decoded source page: items plus the cursor for the next page
// (empty means this was the last page).
type Page struct {
	Items      []json.RawMessage
	NextCursor string
}

// DecodePage extracts items and the next cursor from a source response.
func DecodePage(version string, body []byte) (Page, error) {
	switch version {
	case SchemaV1:
		var p struct {
			Items      []json.RawMessage `json:"items"`
			NextCursor string            `json:"next_cursor"`
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return Page{}, fmt.Errorf("decode v1 page: %w", err)
		}
		return Page{Items: p.Items, NextCursor: p.NextCursor}, nil
	case SchemaV2:
		var p struct {
			Payload *struct {
				Items []json.RawMessage `json:"items"`
				Page  struct {
					Next string `json:"next"`
				} `json:"page"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(body, &p); err != nil {
			return Page{}, fmt.Errorf("decode v2 page: %w", err)
		}
		if p.Payload == nil {
			return Page{}, fmt.Errorf("decode v2 page: missing payload object")
		}
		return Page{Items: p.Payload.Items, NextCursor: p.Payload.Page.Next}, nil
	default:
		return Page{}, fmt.Errorf("unsupported schema version %q", version)
	}
}

// Entity is a normalized source record: the common shape every schema
// version maps to before merging.
type Entity struct {
	RecordKey string
	UpdatedAt time.Time
	Fields    map[string]string
}

// MapItem maps one raw item (in the given schema version) to an Entity.
func MapItem(version string, raw json.RawMessage) (Entity, error) {
	switch version {
	case SchemaV1:
		var item struct {
			RecordKey string         `json:"record_key"`
			UpdatedAt string         `json:"updated_at"`
			Fields    map[string]any `json:"fields"`
		}
		if err := decodeJSON(raw, &item); err != nil {
			return Entity{}, fmt.Errorf("decode v1 item: %w", err)
		}
		return buildEntity(item.RecordKey, item.UpdatedAt, item.Fields)
	case SchemaV2:
		var item struct {
			ID         string         `json:"id"`
			ModifiedAt string         `json:"modified_at"`
			Attributes map[string]any `json:"attributes"`
		}
		if err := decodeJSON(raw, &item); err != nil {
			return Entity{}, fmt.Errorf("decode v2 item: %w", err)
		}
		return buildEntity(item.ID, item.ModifiedAt, item.Attributes)
	default:
		return Entity{}, fmt.Errorf("unsupported schema version %q", version)
	}
}

func buildEntity(recordKey, updatedAt string, rawFields map[string]any) (Entity, error) {
	key := strings.TrimSpace(recordKey)
	if key == "" {
		return Entity{}, fmt.Errorf("missing record key")
	}
	ts := strings.TrimSpace(updatedAt)
	if ts == "" {
		return Entity{}, fmt.Errorf("missing updated_at")
	}
	parsed, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return Entity{}, fmt.Errorf("invalid updated_at %q: %w", ts, err)
	}

	fields := make(map[string]string, len(rawFields))
	for name, value := range rawFields {
		name = strings.TrimSpace(name)
		if name == "" || value == nil {
			continue
		}
		normalized, ok := normalizeValue(value)
		if !ok {
			continue
		}
		fields[name] = normalized
	}
	return Entity{RecordKey: key, UpdatedAt: parsed, Fields: fields}, nil
}

// normalizeValue turns an arbitrary JSON field value into a trimmed string.
// Null, blank strings and unsupported types are dropped (ok=false). Numbers
// are kept as written rather than converted through float64.
func normalizeValue(value any) (string, bool) {
	switch v := value.(type) {
	case string:
		v = strings.TrimSpace(v)
		return v, v != ""
	case json.Number:
		return v.String(), true
	case bool:
		if v {
			return "true", true
		}
		return "false", true
	case map[string]any, []any:
		b, err := json.Marshal(v)
		if err != nil {
			return "", false
		}
		return string(b), true
	default:
		return "", false
	}
}

// CanonicalJSON decodes raw with UseNumber and re-encodes it deterministically
// (Go sorts map keys), so JSONB storage and content hashing do not depend on
// whitespace or key order in the source response.
func CanonicalJSON(raw []byte) ([]byte, error) {
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// ContentHash hashes a canonicalized JSON value.
func ContentHash(raw []byte) (canonical []byte, hash string, err error) {
	canonical, err = CanonicalJSON(raw)
	if err != nil {
		return nil, "", err
	}
	sum := sha256.Sum256(canonical)
	return canonical, hex.EncodeToString(sum[:]), nil
}

func decodeJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return dec.Decode(dst)
}
