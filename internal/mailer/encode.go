package mailer

import (
	"encoding/base64"
	"strings"
)

// base64Lines encodes s and wraps it at 76 characters, as RFC 2045 requires.
func base64Lines(s string) string {
	encoded := base64.StdEncoding.EncodeToString([]byte(s))
	const width = 76

	var b strings.Builder
	for len(encoded) > width {
		b.WriteString(encoded[:width])
		b.WriteString("\r\n")
		encoded = encoded[width:]
	}
	b.WriteString(encoded)
	b.WriteString("\r\n")
	return b.String()
}
