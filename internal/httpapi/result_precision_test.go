package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestBrowserSafeResultPreservesUnsafeIntegersAndNull(t *testing.T) {
	raw := json.RawMessage(`[{"id":9007199254745770,"negative":-9007199254740993,"safe":9007199254740991,"zero":0,"missing":null,"amount":"1.20"}]`)
	result := string(browserSafeResult(raw))
	for _, want := range []string{`"id":"9007199254745770"`, `"negative":"-9007199254740993"`, `"safe":9007199254740991`, `"zero":0`, `"missing":null`, `"amount":"1.20"`} {
		if !strings.Contains(result, want) {
			t.Fatal("lossy result", result)
		}
	}
}
