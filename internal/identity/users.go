package identity

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
)

var ErrUserConflict = errors.New("account already exists or the last enabled administrator would be removed")
var ErrInvalidUser = errors.New("invalid account or password")
var ErrUserExists = fmt.Errorf("%w: username already exists", ErrUserConflict)
var ErrUserCapacity = fmt.Errorf("%w: account capacity reached", ErrUserConflict)

type User struct {
	ID          string    `json:"id"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
	Role        string    `json:"role"`
	Enabled     bool      `json:"enabled"`
	AgentAccess bool      `json:"agent_access"`
	CreatedAt   time.Time `json:"created_at"`
}

type StoredUser struct {
	User
	PasswordHash string `json:"password_hash"`
}

type UserChange struct {
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	Role        string `json:"role"`
	Enabled     bool   `json:"enabled"`
	AgentAccess bool   `json:"agent_access"`
	Password    string `json:"password,omitempty"`
}

type UserStore struct {
	Path string
	mu   sync.Mutex
}

func (u User) Principal() Principal { return Principal{Subject: u.ID, Role: u.Role} }

func (s *UserStore) Read() ([]StoredUser, error) {
	data, err := os.ReadFile(s.Path)
	if err != nil || len(data) > 1<<20 {
		return nil, errors.New("account store unavailable")
	}
	var file struct {
		Users []StoredUser `json:"users"`
	}
	if json.Unmarshal(data, &file) != nil || len(file.Users) == 0 || len(file.Users) > 500 {
		return nil, errors.New("invalid account store")
	}
	seenNames, seenIDs := map[string]bool{}, map[string]bool{}
	for _, user := range file.Users {
		if !validSubject.MatchString(user.Username) || !validSubject.MatchString(user.ID) || !validRole.MatchString(user.Role) || strings.TrimSpace(user.DisplayName) == "" || len(user.DisplayName) > 160 || seenNames[user.Username] || seenIDs[user.ID] {
			return nil, errors.New("invalid account entry")
		}
		if _, err := bcrypt.Cost([]byte(user.PasswordHash)); err != nil {
			return nil, errors.New("invalid password hash")
		}
		seenNames[user.Username], seenIDs[user.ID] = true, true
	}
	return file.Users, nil
}

func (s *UserStore) Authenticate(username, password string) (StoredUser, bool, error) {
	users, err := s.Read()
	if err != nil {
		return StoredUser{}, false, err
	}
	for _, user := range users {
		if user.Username == username {
			valid := bcrypt.CompareHashAndPassword([]byte(user.PasswordHash), []byte(password)) == nil
			return user, valid && user.Enabled, nil
		}
	}
	// Keep nonexistent-account checks comparable to a password comparison.
	_ = bcrypt.CompareHashAndPassword([]byte("$2a$10$C6UzMDM.H6dfI/f/IKcEe.5g7uF1XRLXQGGp6qX2/1RT3cFZAKHhO"), []byte(password))
	return StoredUser{}, false, nil
}

func (s *UserStore) Change(input UserChange, create bool) (User, error) {
	if !validSubject.MatchString(input.Username) || !validRole.MatchString(input.Role) || strings.TrimSpace(input.DisplayName) == "" || len(input.DisplayName) > 160 {
		return User{}, ErrInvalidUser
	}
	if (create || input.Password != "") && (len(input.Password) < 12 || len(input.Password) > 72) {
		return User{}, ErrInvalidUser
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	users, err := s.Read()
	if err != nil {
		return User{}, err
	}
	index := -1
	for i, user := range users {
		if user.Username == input.Username {
			index = i
			break
		}
	}
	if create && index >= 0 {
		return User{}, ErrUserExists
	}
	if create && len(users) >= 500 {
		return User{}, ErrUserCapacity
	}
	if !create && index < 0 {
		return User{}, ErrInvalidUser
	}
	var user StoredUser
	if create {
		id, err := RandomToken()
		if err != nil {
			return User{}, err
		}
		user.ID = "user_" + id[:24]
		user.CreatedAt = time.Now().UTC()
	} else {
		user = users[index]
	}
	user.Username, user.DisplayName, user.Role, user.Enabled, user.AgentAccess = input.Username, strings.TrimSpace(input.DisplayName), input.Role, input.Enabled, input.AgentAccess
	if input.Password != "" {
		hash, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
		if err != nil {
			return User{}, err
		}
		user.PasswordHash = string(hash)
	}
	if create {
		users = append(users, user)
	} else {
		users[index] = user
	}
	admins := 0
	for _, candidate := range users {
		if candidate.Enabled && candidate.Role == "admin" {
			admins++
		}
	}
	if admins == 0 {
		return User{}, ErrUserConflict
	}
	if err := s.write(users, false); err != nil {
		return User{}, err
	}
	return user.User, nil
}

// Register fixes public signup permissions independently of administrator edits.
func (s *UserStore) Register(username, displayName, password string) (User, error) {
	return s.Change(UserChange{Username: username, DisplayName: displayName, Password: password, Role: "user", Enabled: true, AgentAccess: true}, true)
}

func RandomToken() (string, error) {
	var random [32]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(random[:]), nil
}

// Bootstrap creates a private administrator and a local credential note once.
func (s *UserStore) Bootstrap(loginPath string) error {
	if _, err := os.Stat(s.Path); err == nil {
		_, err = s.Read()
		return err
	} else if !os.IsNotExist(err) {
		return err
	}
	password := ""
	note, noteErr := os.ReadFile(loginPath)
	if noteErr == nil {
		lines := strings.Split(strings.TrimSpace(string(note)), "\n")
		if len(note) > 512 || len(lines) != 2 || strings.TrimSpace(lines[0]) != "username=admin" || !strings.HasPrefix(lines[1], "password=") {
			return errors.New("invalid initial login note")
		}
		password = strings.TrimPrefix(strings.TrimSpace(lines[1]), "password=")
		if len(password) < 12 || len(password) > 72 {
			return ErrInvalidUser
		}
	} else if os.IsNotExist(noteErr) {
		generated, err := RandomToken()
		if err != nil {
			return err
		}
		password = generated[:24]
	} else {
		return noteErr
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	user := StoredUser{User: User{ID: "local-admin", Username: "admin", DisplayName: "本地管理员", Role: "admin", Enabled: true, AgentAccess: true, CreatedAt: time.Now().UTC()}, PasswordHash: string(hash)}
	if noteErr == nil {
		return s.write([]StoredUser{user}, true)
	}
	if err := os.MkdirAll(filepath.Dir(loginPath), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(loginPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, writeErr := file.WriteString("username=admin\npassword=" + password + "\n")
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return s.write([]StoredUser{user}, true)
}

func (s *UserStore) write(users []StoredUser, create bool) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(struct {
		Users []StoredUser `json:"users"`
	}{users}, "", "  ")
	if err != nil {
		return err
	}
	if create {
		file, err := os.OpenFile(s.Path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		_, writeErr := file.Write(data)
		return errors.Join(writeErr, file.Sync(), file.Close())
	}
	file, err := os.CreateTemp(filepath.Dir(s.Path), ".accounts-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(data)
	if err := errors.Join(writeErr, file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), s.Path)
}
