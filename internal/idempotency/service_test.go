package idempotency

import "testing"

func TestHashPayloadStableAndSensitive(t *testing.T) {
	a, err := hashPayload(map[string]any{"source": "alpha", "n": 1})
	if err != nil {
		t.Fatal(err)
	}
	b, err := hashPayload(map[string]any{"n": 1, "source": "alpha"})
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatalf("map key order changed the hash: %s vs %s", a, b)
	}

	c, err := hashPayload(map[string]any{"source": "beta", "n": 1})
	if err != nil {
		t.Fatal(err)
	}
	if a == c {
		t.Fatalf("different payload produced the same hash: %s", a)
	}
}
