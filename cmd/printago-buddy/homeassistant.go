package main

import "github.com/bandesz/printago-buddy/internal/homeassistant"

func startHomeAssistant(url, token string, setPlugs func(homeassistant.Plugs), refresh func()) *homeassistant.Session {
	if url == "" || token == "" {
		return nil
	}
	session := homeassistant.New(url, token)
	session.SetOnChange(refresh)
	setPlugs(session)
	return session
}
