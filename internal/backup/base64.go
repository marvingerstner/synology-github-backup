package backup

import "encoding/base64"

// base64Std is a tiny helper so clone.go reads cleanly.
func base64Std(s string) string {
	return base64.StdEncoding.EncodeToString([]byte(s))
}
