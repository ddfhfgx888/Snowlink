package engine

import "encoding/base64"

func base64RawURL(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }
