package mailer

import (
	"encoding/base64"
	"strings"
)

// base64Lines encodes s and wraps it at 76 characters, as RFC 2045 requires.
func base64Lines(s string) string { return base64Bytes([]byte(s)) }

// base64Bytes is base64Lines for data that is not text.
func base64Bytes(data []byte) string {
	encoded := base64.StdEncoding.EncodeToString(data)
	const width = 76

	var out strings.Builder
	for len(encoded) > width {
		out.WriteString(encoded[:width])
		out.WriteString("\r\n")
		encoded = encoded[width:]
	}
	out.WriteString(encoded)
	out.WriteString("\r\n")
	return out.String()
}
