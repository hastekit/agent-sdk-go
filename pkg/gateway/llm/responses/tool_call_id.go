package responses

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

// SafeToolCallID is id rewritten to match ^[a-zA-Z0-9_-]+$, which Anthropic
// and Bedrock require of a tool use id while other providers mint ids with
// other characters (Moonshot's "functions.get_weather:0", say). Longer than
// maxLen (0: no limit), it is cut and given a hash of the whole id, so ids
// sharing a prefix stay distinct. The same id always maps the same way, so a
// call and its result still match.
func SafeToolCallID(id string, maxLen int) string {
	safe := strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, id)
	if safe == "" {
		safe = "call"
	}
	if maxLen > 0 && len(safe) > maxLen {
		sum := sha256.Sum256([]byte(id))
		suffix := "_" + hex.EncodeToString(sum[:])[:16]
		safe = safe[:max(maxLen-len(suffix), 0)] + suffix
	}
	return safe
}
