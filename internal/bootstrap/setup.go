package bootstrap

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sql-agent/internal/identity"
	"sql-agent/internal/sqlagent"
	"strings"

	"github.com/joho/godotenv"
)

type Options struct {
	Catalog, Subject, Role, TokenPath string
	AddKey                            bool
}

func Setup(options Options) error {
	users := identity.UserStore{Path: "data/accounts/users.json"}
	if err := users.Bootstrap("data/local-admin-login.txt"); err != nil {
		return err
	}
	if _, err := os.Stat("config/knowledge.json"); os.IsNotExist(err) {
		if err := writeNew("config/knowledge.json", []byte("{\"version\":\"1\",\"entries\":[]}\n")); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if _, err := os.Stat(".env"); os.IsNotExist(err) {
		values, err := godotenv.Read(".env.example")
		if err != nil {
			return err
		}
		text, err := godotenv.Marshal(values)
		if err != nil {
			return err
		}
		if err := writeNew(".env", []byte(text+"\n")); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if options.Catalog != "" {
		catalog, err := sqlagent.LoadCatalog(options.Catalog)
		if err != nil {
			return err
		}
		data, _ := json.MarshalIndent(catalog, "", "  ")
		source, _ := filepath.Abs(options.Catalog)
		dest, _ := filepath.Abs("config/catalog.json")
		if !strings.EqualFold(source, dest) {
			if err := writeNew("config/catalog.json", append(data, '\n')); err != nil {
				return err
			}
		}
	}
	if _, err := os.Stat("config/api_keys.local.json"); err == nil && !options.AddKey {
		return nil
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if options.Subject == "" || options.Role == "" {
		return errors.New("subject and role are required")
	}
	var tokenBytes [32]byte
	if _, err := rand.Read(tokenBytes[:]); err != nil {
		return err
	}
	token := hex.EncodeToString(tokenBytes[:])
	hash := sha256.Sum256([]byte(token))
	file := identity.File{}
	if options.AddKey {
		if existing, err := identity.Read("config/api_keys.local.json"); err == nil {
			file = existing
		} else if !isMissing("config/api_keys.local.json") {
			return err
		}
	}
	file.Keys = append(file.Keys, identity.Key{Subject: options.Subject, Role: options.Role, Hash: hex.EncodeToString(hash[:])})
	data, _ := json.MarshalIndent(file, "", "  ")
	if options.TokenPath == "" {
		return errors.New("token output path is required")
	}
	if err := writeNew(options.TokenPath, []byte(token+"\n")); err != nil {
		return err
	}
	if err := os.MkdirAll("config", 0700); err != nil {
		return err
	}
	temp, err := os.CreateTemp("config", ".keys-*")
	if err != nil {
		return err
	}
	defer os.Remove(temp.Name())
	if _, err := temp.Write(data); err != nil {
		temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if _, err := identity.Read(temp.Name()); err != nil {
		return err
	}
	return os.Rename(temp.Name(), "config/api_keys.local.json")
}

func isMissing(path string) bool { _, err := os.Stat(path); return os.IsNotExist(err) }

func writeNew(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return errors.New("output exists or cannot be written: " + path)
	}
	_, writeErr := file.Write(data)
	closeErr := file.Close()
	return errors.Join(writeErr, closeErr)
}
