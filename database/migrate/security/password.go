package security

import (
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/flanksource/sqlglot-go/database/history"
)

// generatedPassword stands for a password in a plan. It is not valid SQL, so a
// statement copied out of the plan cannot create a login with it.
const generatedPassword = "<generated when applied>"

// PasswordFile is where Apply wrote the password it generated for a login.
type PasswordFile struct {
	Login string `json:"login"`
	Path  string `json:"path"`
}

// DefaultPasswordDir is the passwords directory beside the run history.
func DefaultPasswordDir() string {
	return filepath.Join(filepath.Dir(history.DefaultPath()), "passwords")
}

var unsafeInFileName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// generatePassword writes a new password for login to its own file in dir,
// readable only by the current user.
func generatePassword(dir, login string) (password string, _ PasswordFile, returnErr error) {
	// The prefix adds the lower case letters and the symbol a password policy asks for.
	password = "pw-" + rand.Text()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", PasswordFile{}, fmt.Errorf("security: create password directory: %w", err)
	}
	file, err := os.CreateTemp(dir, unsafeInFileName.ReplaceAllString(login, "_")+"-*.password")
	if err != nil {
		return "", PasswordFile{}, fmt.Errorf("security: create password file: %w", err)
	}
	_, err = file.WriteString(password)
	if err = errors.Join(err, file.Sync(), file.Close()); err != nil {
		return "", PasswordFile{}, errors.Join(fmt.Errorf("security: write password file: %w", err), os.Remove(file.Name()))
	}
	return password, PasswordFile{Login: login, Path: file.Name()}, nil
}

func removePasswords(files []PasswordFile) error {
	var errs []error
	for _, file := range files {
		errs = append(errs, os.Remove(file.Path))
	}
	return errors.Join(errs...)
}

// withPassword is the statement to run, its placeholder replaced by a password
// generatePassword made, which needs no escaping.
func (s Statement) withPassword(password string) string {
	return strings.Replace(s.SQL, generatedPassword, "N'"+password+"'", 1)
}
