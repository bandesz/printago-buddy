package homeassistant

import (
	"errors"
	"net/url"
	"strings"
)

// EntityID returns switch.<slug>_plug for a printer name, or "" when the slug is empty.
// The slug is the name in lowercase. Each run of characters outside a-z and 0-9
// becomes one underscore, and underscores at either end are removed.
func EntityID(name string) string {
	var b strings.Builder
	gap := false
	for _, r := range strings.ToLower(name) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if gap && b.Len() > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r)
			gap = false
			continue
		}
		gap = true
	}
	if b.Len() == 0 {
		return ""
	}
	return "switch." + b.String() + "_plug"
}

// WebSocketURL maps an http or https base URL to its Home Assistant websocket endpoint.
// It keeps an existing path, appends /api/websocket, and drops the query string.
func WebSocketURL(base string) (string, error) {
	if base == "" {
		return "", errors.New("home assistant url is empty")
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return "", errors.New("home assistant url scheme must be http or https")
	}
	if u.Host == "" {
		return "", errors.New("home assistant url is missing a host")
	}
	u.RawQuery = ""
	u.ForceQuery = false
	u.Path = strings.TrimRight(u.Path, "/") + "/api/websocket"
	u.RawPath = ""
	return u.String(), nil
}
