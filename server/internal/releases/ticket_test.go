package releases

import (
	"strings"
	"testing"
	"time"
)

func TestTicketRoundTripAndRejections(t *testing.T) {
	key := TicketKey("jwt-secret")
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	tk := MintTicket(key, activeUID, "stable", "202612061200", "a.dmg", now.Add(TicketTTL))

	parts := strings.Split(tk, ".")
	if len(parts) != 3 || parts[1] != activeUID.String() {
		t.Fatalf("ticket format: %q", tk)
	}
	uid, err := VerifyTicket(key, tk, "stable", "202612061200", "a.dmg", now.Add(TicketTTL-time.Second))
	if err != nil || uid != activeUID {
		t.Fatalf("VerifyTicket = %v, %v", uid, err)
	}

	reject := map[string]func() (string, string, string, string, []byte, time.Time){
		"expired":       func() (string, string, string, string, []byte, time.Time) { return tk, "stable", "202612061200", "a.dmg", key, now.Add(TicketTTL) },
		"wrong file":    func() (string, string, string, string, []byte, time.Time) { return tk, "stable", "202612061200", "b.dmg", key, now },
		"wrong build":   func() (string, string, string, string, []byte, time.Time) { return tk, "stable", "202612061201", "a.dmg", key, now },
		"wrong channel": func() (string, string, string, string, []byte, time.Time) { return tk, "dev", "202612061200", "a.dmg", key, now },
		"wrong key":     func() (string, string, string, string, []byte, time.Time) { return tk, "stable", "202612061200", "a.dmg", TicketKey("other"), now },
		"tampered exp": func() (string, string, string, string, []byte, time.Time) {
			return "9" + tk, "stable", "202612061200", "a.dmg", key, now
		},
		"tampered uid": func() (string, string, string, string, []byte, time.Time) {
			return strings.Replace(tk, activeUID.String(), disabledUID.String(), 1), "stable", "202612061200", "a.dmg", key, now
		},
		"tampered mac": func() (string, string, string, string, []byte, time.Time) {
			return tk[:len(tk)-2] + "AA", "stable", "202612061200", "a.dmg", key, now
		},
		"garbage": func() (string, string, string, string, []byte, time.Time) { return "a.b", "stable", "202612061200", "a.dmg", key, now },
	}
	for name, c := range reject {
		tkn, ch, b, f, k, at := c()
		if _, err := VerifyTicket(k, tkn, ch, b, f, at); err == nil {
			t.Errorf("%s: ticket accepted", name)
		}
	}
}

func TestTicketKeyIsNotTheJWTSecret(t *testing.T) {
	if string(TicketKey("secret")) == "secret" || len(TicketKey("secret")) != 32 {
		t.Fatal("ticket key must be derived, 32 bytes")
	}
}
