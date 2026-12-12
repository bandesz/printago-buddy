package main

import (
	"testing"

	"github.com/bandesz/printago-buddy/internal/homeassistant"
)

func TestStartHomeAssistant(t *testing.T) {
	var set homeassistant.Plugs
	calls := 0
	got := startHomeAssistant("http://ha.local:8123", "secret-token", func(plugs homeassistant.Plugs) {
		calls++
		set = plugs
	}, func() {})
	if calls != 1 {
		t.Fatalf("setter calls = %d, want 1", calls)
	}
	if got == nil {
		t.Fatal("returned nil")
	}
	if set != got {
		t.Fatalf("setter received a different value than the return value")
	}
	if got.Status() != "connecting" {
		t.Fatalf("Status() = %q, want %q", got.Status(), "connecting")
	}
}

func TestStartHomeAssistantEmpty(t *testing.T) {
	cases := []struct {
		name  string
		url   string
		token string
	}{
		{name: "empty URL", url: "", token: "secret-token"},
		{name: "empty token", url: "http://ha.local:8123", token: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			got := startHomeAssistant(tc.url, tc.token, func(homeassistant.Plugs) {
				calls++
			}, func() {})
			if got != nil {
				t.Fatal("returned a session")
			}
			if calls != 0 {
				t.Fatalf("setter calls = %d, want 0", calls)
			}
		})
	}
}
