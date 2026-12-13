package provider_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xzwache/loom/internal/provider"
)

func TestCredentialsAreReadableOnlyByTheUser(t *testing.T) {
	dir := provider.CredentialsDir(filepath.Join(t.TempDir(), "loom"))
	credentials := provider.Credentials{Dir: dir}
	for _, value := range []string{"first", "second"} {
		if err := credentials.Save("chatgpt", map[string]string{"token": value}); err != nil {
			t.Fatalf("Save error: %v", err)
		}
	}

	var got map[string]string
	if err := credentials.Load("chatgpt", &got); err != nil || got["token"] != "second" {
		t.Errorf("Load = %v, %v; want the second token", got, err)
	}
	for path, want := range map[string]fs.FileMode{dir: 0o700, filepath.Join(dir, "chatgpt.json"): 0o600} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("mode of %s = %v, want %v", path, info.Mode().Perm(), want)
		}
	}
}

func TestCredentialsNotSaved(t *testing.T) {
	credentials := provider.Credentials{Dir: t.TempDir()}
	if err := credentials.Load("chatgpt", &struct{}{}); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Load = %v, want fs.ErrNotExist", err)
	}
	if err := credentials.Delete("chatgpt"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Delete = %v, want fs.ErrNotExist", err)
	}
}

func TestCredentialsRefuseARelativeFolder(t *testing.T) {
	t.Chdir(t.TempDir())
	credentials := provider.Credentials{Dir: provider.CredentialsDir(".local/state/loom")}
	if err := credentials.Save("anthropic", struct{}{}); err == nil || !strings.Contains(err.Error(), "set HOME") {
		t.Errorf("Save error = %v, want it to refuse", err)
	}
	if _, err := os.Stat(".local"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Save created .local in the working directory: %v", err)
	}
}
