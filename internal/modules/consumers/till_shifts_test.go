package consumers

import (
	"encoding/json"
	"testing"
)

func TestTillPlace(t *testing.T) {
	for _, tc := range []struct {
		name, payload string
		own, located  bool
		accuracy      float64
	}{
		{"own till", `{"own_till":true}`, true, false, 0},
		{"phone with a location", `{"own_till":false,"location":{"lat":-1.29,"lng":36.82,"accuracy_m":18.5}}`, false, true, 18.5},
		{"no accuracy", `{"location":{"lat":-1.29,"lng":36.82}}`, false, true, 0},
		{"half a location", `{"location":{"lat":-1.29}}`, false, false, 0},
		{"text instead of numbers", `{"own_till":"true","location":{"lat":"-1.29","lng":"36.82"}}`, false, false, 0},
		{"nothing known", `{}`, false, false, 0},
	} {
		var payload map[string]any
		if err := json.Unmarshal([]byte(tc.payload), &payload); err != nil {
			t.Fatal(err)
		}
		p := tillPlace(payload)
		if p.OwnTill != tc.own || (p.Location != nil) != tc.located || p.AccuracyM != tc.accuracy {
			t.Errorf("%s: %+v", tc.name, p)
		}
	}
}
