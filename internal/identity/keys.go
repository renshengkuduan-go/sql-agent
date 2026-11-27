package identity

import (
	"bytes"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
)

type Principal struct {
	Subject string `json:"subject"`
	Role    string `json:"role"`
}
type Key struct {
	Subject string `json:"subject"`
	Role    string `json:"role"`
	Hash    string `json:"token_sha256"`
}
type File struct {
	Keys []Key `json:"keys"`
}

var validSubject = regexp.MustCompile(`^[a-zA-Z0-9_.:-]{1,128}$`)
var validRole = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

func Read(path string) (File, error) {
	data, err := os.ReadFile(path)
	if err != nil || len(data) > 65536 {
		return File{}, errors.New("API credentials unavailable")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var file File
	if decoder.Decode(&file) != nil || decoder.Decode(new(any)) != io.EOF || len(file.Keys) == 0 || len(file.Keys) > 100 {
		return File{}, errors.New("invalid API credential file")
	}
	seen := map[string]bool{}
	for _, key := range file.Keys {
		decoded, err := hex.DecodeString(key.Hash)
		canonical := hex.EncodeToString(decoded)
		if !validSubject.MatchString(key.Subject) || !validRole.MatchString(key.Role) || err != nil || len(decoded) != 32 || seen[canonical] {
			return File{}, errors.New("invalid API credential entry")
		}
		seen[canonical] = true
	}
	return file, nil
}

func (f File) Authenticate(token string) (Principal, bool) {
	if len(token) < 32 || len(token) > 256 {
		return Principal{}, false
	}
	hash := sha256.Sum256([]byte(token))
	var principal Principal
	matched := false
	for _, key := range f.Keys {
		expected, _ := hex.DecodeString(key.Hash)
		if subtle.ConstantTimeCompare(hash[:], expected) == 1 {
			principal = Principal{Subject: key.Subject, Role: key.Role}
			matched = true
		}
	}
	return principal, matched
}
