package model

import "testing"

func TestResolvePriority(t *testing.T) {
	hi, low := PriorityHigh, PriorityLow
	for _, c := range []struct {
		name           string
		device, folder *Priority
		want           Priority
	}{
		{"nothing set", nil, nil, PriorityNormal},
		{"folder default", nil, &hi, PriorityHigh},
		{"device wins over folder", &low, &hi, PriorityLow},
		{"device alone", &hi, nil, PriorityHigh},
	} {
		if got := ResolvePriority(c.device, c.folder); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

func TestParsePriority(t *testing.T) {
	for i, name := range []string{"low", "normal", "high", "critical"} {
		p, ok := ParsePriority(" " + name + " ")
		if !ok || int(p) != i || p.String() != name {
			t.Errorf("%s: %v %v", name, p, ok)
		}
	}
	if _, ok := ParsePriority("urgent"); ok {
		t.Error("unknown priority accepted")
	}
	if b, _ := PriorityHigh.MarshalJSON(); string(b) != `"high"` {
		t.Errorf("json: %s", b)
	}
}

func TestSettingsShedThreshold(t *testing.T) {
	s := DefaultSettings()
	if s.MemoryShedding || s.CrossUserPreemption || s.MemoryShedThresholdPercent != 95 {
		t.Fatalf("defaults: %+v", s)
	}
	s.MemoryShedThresholdPercent = 40
	if s.Validate() == nil {
		t.Fatal("threshold below 50 accepted")
	}
}
