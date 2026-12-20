package utils

import (
	"io"

	"github.com/bytedance/sonic"
)

func DecodeJSON(r io.Reader, v any) error {
	body, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return sonic.Unmarshal(body, v)
}

// stableJSON is sonic's default config with map keys sorted.
var stableJSON = sonic.Config{SortMapKeys: true}.Froze()

// MarshalJSON encodes v with map keys sorted, so equal values give equal bytes.
// Provider requests need this: their prompt caches match on an exact prefix.
func MarshalJSON(v any) ([]byte, error) {
	return stableJSON.Marshal(v)
}
