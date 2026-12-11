package crawler

import (
	"errors"
	"testing"

	"github.com/go-auxiliaries/selenium"
)

func TestIsWebDriverSessionUnavailable(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"structured invalid id", &selenium.Error{Err: "invalid session id"}, true},
		{"structured no such session", &selenium.Error{Err: "no such session"}, true},
		{"structured unrelated", &selenium.Error{Err: "unknown command"}, false},
		{"legacy text", errors.New("unable to find session with id abc"), true},
		{"ordinary browser error", errors.New("element not interactable"), false},
		{"nil", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isWebDriverSessionUnavailable(tt.err); got != tt.want {
				t.Fatalf("isWebDriverSessionUnavailable(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}
