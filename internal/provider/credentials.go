package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/xzwache/loom/internal/atomicfile"
)

// CredentialsDir is the credentials folder in loom's state folder. The
// permission hard limits keep loom's file tools out of it.
func CredentialsDir(stateDir string) string { return filepath.Join(stateDir, "credentials") }

// Credentials keeps one JSON file per provider in Dir, readable only by the
// user. That keeps out other users of the machine, not programs that run as
// this one.
type Credentials struct {
	Dir string
}

// Load fails with fs.ErrNotExist when nothing is saved for the provider.
func (c Credentials) Load(providerName string, credential any) error {
	path, err := c.path(providerName)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: the path is built by loom, not taken from input
	if err != nil {
		return fmt.Errorf("load credentials: %w", err)
	}
	// The JSON error is left out: it can quote the file.
	if json.Unmarshal(data, credential) != nil {
		return fmt.Errorf("load credentials: %s is damaged; run `loom login %s` again", path, providerName)
	}
	return nil
}

func (c Credentials) Save(providerName string, credential any) error {
	path, err := c.path(providerName)
	if err != nil {
		return err
	}
	data, err := json.Marshal(credential)
	if err != nil {
		return fmt.Errorf("save credentials: %w", err)
	}
	if err := os.MkdirAll(c.Dir, 0o700); err != nil {
		return fmt.Errorf("save credentials: %w", err)
	}
	if err := atomicfile.Write(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("save credentials: %w", err)
	}
	return nil
}

// Delete fails with fs.ErrNotExist when nothing is saved for the provider.
func (c Credentials) Delete(providerName string) error {
	path, err := c.path(providerName)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("delete credentials error: %w", err)
	}
	return nil
}

// path refuses a relative folder, which loom gets when HOME is not set: a
// key would be saved in the workspace, or a planted one read from it.
func (c Credentials) path(providerName string) (string, error) {
	if !filepath.IsAbs(c.Dir) {
		return "", fmt.Errorf("credentials folder %q is not an absolute path; set HOME", c.Dir)
	}
	return filepath.Join(c.Dir, providerName+".json"), nil
}

func isNotSavedError(err error) bool { return errors.Is(err, fs.ErrNotExist) }
