package homeassistant_test

import (
	"testing"

	"github.com/bandesz/printago-buddy/internal/homeassistant"
)

func TestEntityID(t *testing.T) {
	tests := []struct {
		name string
		want string
	}{
		{name: "A01-P1S", want: "switch.a01_p1s_plug"},
		{name: "A01 P1S", want: "switch.a01_p1s_plug"},
		{name: "A01--P1S", want: "switch.a01_p1s_plug"},
		{name: "  A01-P1S  ", want: "switch.a01_p1s_plug"},
		{name: "Ä01", want: "switch.01_plug"},
		{name: "", want: ""},
		{name: "---", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := homeassistant.EntityID(tt.name)
			if got != tt.want {
				t.Errorf("EntityID(%q) = %q, want %q", tt.name, got, tt.want)
			}
		})
	}
}

func TestWebSocketURL(t *testing.T) {
	tests := []struct {
		base    string
		want    string
		wantErr bool
	}{
		{base: "http://ha.local:8123", want: "ws://ha.local:8123/api/websocket"},
		{base: "https://ha.local:8123/", want: "wss://ha.local:8123/api/websocket"},
		{base: "http://ha.local:8123/prefix", want: "ws://ha.local:8123/prefix/api/websocket"},
		{base: "http://ha.local:8123?x=1", want: "ws://ha.local:8123/api/websocket"},
		{base: "", wantErr: true},
		{base: "ftp://ha.local", wantErr: true},
		{base: "http://", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.base, func(t *testing.T) {
			got, err := homeassistant.WebSocketURL(tt.base)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("WebSocketURL(%q) error = nil, want error", tt.base)
				}
				return
			}
			if err != nil {
				t.Fatalf("WebSocketURL(%q) error = %v", tt.base, err)
			}
			if got != tt.want {
				t.Errorf("WebSocketURL(%q) = %q, want %q", tt.base, got, tt.want)
			}
		})
	}
}
