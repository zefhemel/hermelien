package hermes

import (
	"encoding/json"
	"testing"
	"time"
)

func TestJSONIDUnmarshal(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{`42`, "42"},
		{`"abc"`, "abc"},
		{`null`, ""},
		{`true`, ""},
		{`""`, ""},
	} {
		var v struct {
			ID jsonID `json:"id"`
		}
		if err := json.Unmarshal([]byte(`{"id":`+tc.in+`}`), &v); err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if string(v.ID) != tc.want {
			t.Errorf("%s: got %q, want %q", tc.in, v.ID, tc.want)
		}
	}
}

func TestUnixSecondsUnmarshal(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want time.Time
	}{
		{`1700000000`, time.Unix(1700000000, 0).UTC()},
		{`1700000000.5`, time.Unix(1700000000, 500000000).UTC()},
		{`null`, time.Time{}},
		{`0`, time.Time{}},
		{`"x"`, time.Time{}},
	} {
		var v struct {
			T unixSeconds `json:"t"`
		}
		if err := json.Unmarshal([]byte(`{"t":`+tc.in+`}`), &v); err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if got := time.Time(v.T); !got.Equal(tc.want) {
			t.Errorf("%s: got %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestJSONIntUnmarshal(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
	}{
		{`7`, 7},
		{`"8"`, 8},
		{`9.7`, 9},
		{`null`, 0},
		{`"x"`, 0},
		{`[]`, 0},
	} {
		var v struct {
			N jsonInt `json:"n"`
		}
		if err := json.Unmarshal([]byte(`{"n":`+tc.in+`}`), &v); err != nil {
			t.Fatalf("%s: %v", tc.in, err)
		}
		if int64(v.N) != tc.want {
			t.Errorf("%s: got %d, want %d", tc.in, v.N, tc.want)
		}
	}
}
