package releases

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
)

// TicketTTL is how long a download ticket stays valid. Sparkle may download hours
// after the check, long after the 15-minute access token has expired.
const TicketTTL = 7 * 24 * time.Hour

const (
	ticketKeyLabel = "yapper-release-download-key-v1"
	ticketMACLabel = "yapper-release-download"
)

var errBadTicket = errors.New("invalid or expired download ticket")

// TicketKey derives the ticket HMAC key from the server's JWT secret, so a ticket
// MAC can never be confused with a JWT signature.
func TicketKey(jwtSecret string) []byte {
	m := hmac.New(sha256.New, []byte(jwtSecret))
	m.Write([]byte(ticketKeyLabel))
	return m.Sum(nil)
}

// MintTicket returns "<exp unix>.<user uuid>.<base64url HMAC-SHA256>" bound to one file.
func MintTicket(key []byte, uid uuid.UUID, channel, build, file string, exp time.Time) string {
	e := strconv.FormatInt(exp.Unix(), 10)
	u := uid.String()
	return e + "." + u + "." + base64.RawURLEncoding.EncodeToString(ticketMAC(key, e, u, channel, build, file))
}

// VerifyTicket checks a ticket for this exact file and returns the user it was minted for.
func VerifyTicket(key []byte, t, channel, build, file string, now time.Time) (uuid.UUID, error) {
	parts := strings.Split(t, ".")
	if len(parts) != 3 {
		return uuid.Nil, errBadTicket
	}
	exp, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil || parts[0] != strconv.FormatInt(exp, 10) {
		return uuid.Nil, errBadTicket
	}
	uid, err := uuid.Parse(parts[1])
	if err != nil || parts[1] != uid.String() {
		return uuid.Nil, errBadTicket
	}
	got, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return uuid.Nil, errBadTicket
	}
	if !hmac.Equal(got, ticketMAC(key, parts[0], parts[1], channel, build, file)) {
		return uuid.Nil, errBadTicket
	}
	if now.Unix() >= exp {
		return uuid.Nil, errBadTicket
	}
	return uid, nil
}

func ticketMAC(key []byte, exp, uid, channel, build, file string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(ticketMACLabel + "\n" + exp + "\n" + uid + "\n" + channel + "\n" + build + "\n" + file))
	return m.Sum(nil)
}
