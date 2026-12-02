package inherited

import (
	"encoding/json"
	"testing"
)

type pol struct {
	A bool   `json:"a"`
	N int    `json:"n"`
	S string `json:"s"`
}

func raw(t *testing.T, s string) map[string]json.RawMessage {
	t.Helper()
	m := map[string]json.RawMessage{}
	if s != "" {
		if err := json.Unmarshal([]byte(s), &m); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestOverlay_PlatformThenTenant(t *testing.T) {
	def := pol{A: true, N: 3, S: "x"}
	r, err := Overlay(def, nil, nil)
	if err != nil || r.Value != def || r.Customised {
		t.Fatalf("defaults only: %+v %v", r, err)
	}
	r, _ = Overlay(def, raw(t, `{"n":6}`), nil)
	if r.Value.N != 6 || r.Sources["n"] != SourcePlatform || r.Customised {
		t.Fatalf("platform row: %+v", r)
	}
	r, _ = Overlay(def, raw(t, `{"n":6}`), raw(t, `{"a":false,"unknown":1}`))
	if r.Value != (pol{A: false, N: 6, S: "x"}) {
		t.Fatalf("tenant over platform: %+v", r.Value)
	}
	if r.Sources["a"] != SourceTenant || r.Sources["n"] != SourcePlatform || !r.Customised {
		t.Fatalf("sources: %+v", r.Sources)
	}
	if _, ok := r.Sources["unknown"]; ok {
		t.Fatal("unknown stored fields must be ignored")
	}
}

func TestDiff_OnlyChangedFields(t *testing.T) {
	d, err := Diff(pol{A: true, N: 3, S: "x"}, pol{A: false, N: 3, S: "x"})
	if err != nil || len(d) != 1 || string(d["a"]) != "false" {
		t.Fatalf("diff: %v %v", d, err)
	}
	if d, _ := Diff(pol{N: 1}, pol{N: 1}); len(d) != 0 {
		t.Fatalf("equal values must diff empty: %v", d)
	}
}
