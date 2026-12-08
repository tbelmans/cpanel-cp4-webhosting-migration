package worker

import (
	"testing"
	"time"
)

func TestNextNewSite(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	every := 202 * time.Minute
	cases := []struct {
		name string
		last time.Time
		want time.Time
	}{
		{"never built", time.Time{}, time.Time{}},
		{"just built", now.Add(-time.Minute), now.Add(-time.Minute).Add(every)},
		{"interval passed", now.Add(-every), time.Time{}},
		{"long ago", now.Add(-48 * time.Hour), time.Time{}},
	}
	for _, c := range cases {
		if got := nextNewSite(c.last, every, now); !got.Equal(c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if got := nextNewSite(now, 0, now); !got.IsZero() {
		t.Errorf("no limit: got %v", got)
	}
}
