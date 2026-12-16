// Package atomicfile replaces files in one step, so a reader or a crashed
// loom never sees half a file. It does not sync to disk: after a power loss
// the file may be empty or old.
package atomicfile

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// Write replaces path with data. The folder must exist. A symlink at path is
// replaced, not followed.
func Write(path string, data []byte, mode fs.FileMode) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	_, writeErr := temporary.Write(data)
	err = errors.Join(writeErr, temporary.Chmod(mode), temporary.Close())
	if err == nil {
		err = os.Rename(temporary.Name(), path)
	}
	if err != nil {
		return errors.Join(err, os.Remove(temporary.Name()))
	}
	return nil
}
