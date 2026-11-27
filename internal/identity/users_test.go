package identity

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestBrowserAccountsHashPasswordsAndPreserveIdentity(t *testing.T) {
	root := t.TempDir()
	store := UserStore{Path: filepath.Join(root, "accounts", "users.json")}
	notePath := filepath.Join(root, "login.txt")
	if err := store.Bootstrap(notePath); err != nil {
		t.Fatal(err)
	}
	note, _ := os.ReadFile(notePath)
	password := strings.TrimSpace(strings.SplitN(string(note), "password=", 2)[1])
	data, _ := os.ReadFile(store.Path)
	if strings.Contains(string(data), password) {
		t.Fatal("plaintext password persisted in account store")
	}
	admin, ok, err := store.Authenticate("admin", password)
	if err != nil || !ok || admin.Principal().Subject != "local-admin" {
		t.Fatal("initial administrator cannot log in")
	}
	initialHash := admin.PasswordHash
	if err := store.Bootstrap(notePath); err != nil {
		t.Fatal(err)
	}
	admin, ok, _ = store.Authenticate("admin", password)
	if !ok || admin.PasswordHash != initialHash {
		t.Fatal("setup rotated an existing password")
	}
	input := UserChange{Username: "reader", DisplayName: "分析师", Role: "user", Enabled: true, AgentAccess: true, Password: "long-password-123"}
	created, err := store.Change(input, true)
	if err != nil {
		t.Fatal(err)
	}
	public, _ := json.Marshal(created)
	if strings.Contains(string(public), "password") {
		t.Fatal("public user includes password metadata")
	}
	input.Password = "new-password-456"
	input.Role = "viewer"
	input.AgentAccess = false
	updated, err := store.Change(input, false)
	if err != nil || updated.ID != created.ID {
		t.Fatal("account edit changed immutable identity")
	}
	if _, ok, _ := store.Authenticate("reader", "long-password-123"); ok {
		t.Fatal("old password still works")
	}
	if _, ok, _ := store.Authenticate("reader", input.Password); !ok {
		t.Fatal("reset password does not work")
	}
	input.Enabled = false
	input.Password = ""
	if _, err := store.Change(input, false); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.Authenticate("reader", "new-password-456"); ok {
		t.Fatal("disabled account authenticated")
	}
	if _, err := store.Change(UserChange{Username: "admin", DisplayName: "admin", Role: "user", Enabled: true}, false); !errors.Is(err, ErrUserConflict) {
		t.Fatal("last administrator was downgraded")
	}
}

func TestConcurrentRegistrationCreatesOneUnprivilegedAccount(t *testing.T) {
	root := t.TempDir()
	store := UserStore{Path: filepath.Join(root, "users.json")}
	if err := store.Bootstrap(filepath.Join(root, "login.txt")); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	errorsByRequest := make(chan error, 4)
	for i := 0; i < 4; i++ {
		group.Add(1)
		go func() {
			defer group.Done()
			_, err := store.Register("new-user", "新成员", "concurrent-password-123")
			errorsByRequest <- err
		}()
	}
	group.Wait()
	close(errorsByRequest)
	created, conflicts := 0, 0
	for err := range errorsByRequest {
		if err == nil {
			created++
		} else if errors.Is(err, ErrUserExists) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if created != 1 || conflicts != 3 {
		t.Fatalf("non-atomic registration: created=%d conflicts=%d", created, conflicts)
	}
	users, err := store.Read()
	if err != nil || len(users) != 2 || users[1].Role != "user" || !users[1].AgentAccess || !users[1].Enabled {
		t.Fatal("registration state or permissions invalid")
	}
}

func TestInterruptedBootstrapCanReusePrivateLoginNote(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "login.txt")
	password := "recoverable-private-password"
	if err := os.WriteFile(path, []byte("username=admin\npassword="+password+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	store := UserStore{Path: filepath.Join(root, "accounts", "users.json")}
	if err := store.Bootstrap(path); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.Authenticate("admin", password); err != nil || !ok {
		t.Fatal("bootstrap did not recover consistently")
	}
}
