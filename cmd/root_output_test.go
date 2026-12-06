package cmd

import (
	"testing"
	"time"

	"github.com/arpitmanitripathi/ci-doctor/analyze"
)

func TestChange(t *testing.T) {
	m := time.Minute
	tests := []struct {
		name string
		in   analyze.Timing
		want string
	}{
		{"slower", analyze.Timing{Fast: 5 * m, Slow: 21 * m}, "5m0s\t→ 21m0s\t+16m0s"},
		{"new: did not run in the fast run", analyze.Timing{Slow: 10 * m, New: true}, "–\t→ 10m0s\t+10m0s"},
		{"gone: did not run in the slow run", analyze.Timing{Fast: m, Gone: true}, "1m0s\t→ –\t-1m0s"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := change(tt.in); got != tt.want {
				t.Errorf("change() = %q, want %q", got, tt.want)
			}
		})
	}
}
