package session

import (
	"os"
	"path/filepath"
	"syscall"
)

// Lock takes the lock of the sessions file at path, for other programs that
// change the file, such as sync.
func Lock(path string) (unlock func(), err error) { return lock(path) }

// lock takes an exclusive lock that every redial writing the sessions file
// at path holds while it checks the file and replaces it, so two of them
// cannot both pass the check and overwrite each other.
func lock(path string) (unlock func(), err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".sessions.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) // Close releases it anyway
		f.Close()
	}, nil
}
