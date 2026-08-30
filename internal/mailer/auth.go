package mailer

import (
	"errors"
	"net/smtp"
	"strings"
)

// plainAuth is a copy of smtp.PlainAuth without its refusal to run over an
// unencrypted link. The refusal is the right default, but the user explicitly
// chooses "no encryption" in the settings, usually for a mail relay on the
// local network, and we honour that choice rather than failing cryptically.
type plainAuth struct {
	username, password, host string
}

func (a *plainAuth) Start(server *smtp.ServerInfo) (string, []byte, error) {
	if server.Name != a.host {
		return "", nil, errors.New("smtp: server name does not match the configured host")
	}
	resp := []byte("\x00" + a.username + "\x00" + a.password)
	return "PLAIN", resp, nil
}

func (a *plainAuth) Next(_ []byte, more bool) ([]byte, error) {
	if more {
		return nil, errors.New("smtp: unexpected server challenge during PLAIN auth")
	}
	return nil, nil
}

// loginAuth implements the non-standard but widely deployed AUTH LOGIN, which
// some providers (Office 365 relays among them) offer instead of PLAIN.
type loginAuth struct {
	username, password string
	step               int
}

func (a *loginAuth) Start(_ *smtp.ServerInfo) (string, []byte, error) {
	a.step = 0
	return "LOGIN", nil, nil
}

func (a *loginAuth) Next(fromServer []byte, more bool) ([]byte, error) {
	if !more {
		return nil, nil
	}
	switch a.step {
	case 0:
		a.step++
		return []byte(a.username), nil
	case 1:
		a.step++
		return []byte(a.password), nil
	default:
		return nil, errors.New("smtp: unexpected extra challenge during LOGIN auth: " + string(fromServer))
	}
}

// pickAuth selects a mechanism the server actually advertises, preferring PLAIN.
func pickAuth(mechanisms, username, password, host string) smtp.Auth {
	if username == "" && password == "" {
		return nil
	}
	upper := strings.ToUpper(mechanisms)
	if strings.Contains(upper, "PLAIN") {
		return &plainAuth{username: username, password: password, host: host}
	}
	if strings.Contains(upper, "LOGIN") {
		return &loginAuth{username: username, password: password}
	}
	// The server did not say. PLAIN is the safer guess and the more common one.
	return &plainAuth{username: username, password: password, host: host}
}
