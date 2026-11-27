package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHashedCredentialsAndDuplicateDetection(t *testing.T) {
	token := strings.Repeat("a", 64)
	hash := sha256.Sum256([]byte(token))
	file := File{Keys: []Key{{Subject: "alice", Role: "admin", Hash: hex.EncodeToString(hash[:])}}}
	path := filepath.Join(t.TempDir(), "keys.json")
	data, _ := json.Marshal(file)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	principal, ok := loaded.Authenticate(token)
	if !ok || principal.Subject != "alice" || principal.Role != "admin" {
		t.Fatal("credential was not mapped to its server-side identity")
	}
	if _, ok := loaded.Authenticate(strings.Repeat("b", 64)); ok {
		t.Fatal("unknown token accepted")
	}
	file.Keys = append(file.Keys, Key{Subject: "bob", Role: "user", Hash: strings.ToUpper(file.Keys[0].Hash)})
	data, _ = json.Marshal(file)
	_ = os.WriteFile(path, data, 0600)
	if _, err := Read(path); err == nil {
		t.Fatal("duplicate token hashes with different casing were accepted")
	}
}
