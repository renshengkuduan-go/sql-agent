package httpapi

import (
	"bytes"
	"encoding/json"
	"math/big"
)

// BrowserSafeResult preserves unsafe integers as decimal strings at the HTTP
// boundary. The SQL execution/oracle layer retains exact numeric JSON types.
func browserSafeResult(raw json.RawMessage) json.RawMessage {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return raw
	}
	limit := big.NewInt(9007199254740991)
	var safe func(any) any
	safe = func(value any) any {
		switch v := value.(type) {
		case json.Number:
			integer, ok := new(big.Int).SetString(v.String(), 10)
			if ok && new(big.Int).Abs(integer).Cmp(limit) > 0 {
				return v.String()
			}
		case []any:
			for i := range v {
				v[i] = safe(v[i])
			}
		case map[string]any:
			for key, item := range v {
				v[key] = safe(item)
			}
		}
		return value
	}
	encoded, err := json.Marshal(safe(value))
	if err != nil {
		return raw
	}
	return encoded
}
