package importer

import (
	"errors"
	"os"
	"syscall"
)

// securePermissions is ssh's check on the files of a user config: owned by
// the user or root, and writable by nobody else. ssh refuses a file that
// fails it.
func securePermissions(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return err
	}
	if fi.Mode().Perm()&0o022 != 0 {
		return errors.New("bad permissions: writable by others (ssh refuses it)")
	}
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && st.Uid != 0 && int(st.Uid) != os.Getuid() {
		return errors.New("bad owner (ssh refuses it)")
	}
	return nil
}
