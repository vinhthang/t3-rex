package bridge

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

const (
	repoLockName         = "t3-rex.lock"
	repoLockPollInterval = 25 * time.Millisecond
)

// lockRepo serializes open and settle for one repository on this host. Rex can only destroy a session
// unconditionally, so the emptiness check and `rex kill` must exclude a concurrent open.
// The lock file stays in place: unlinking it would let two holders lock different inodes.
func lockRepo(ctx context.Context, commonDir string) (func() error, error) {
	if commonDir == "" {
		return func() error { return nil }, nil
	}
	path := filepath.Join(commonDir, repoLockName)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("open repository lock: %w", err)
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f.Close, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return nil, errors.Join(fmt.Errorf("lock %s: %w", path, err), f.Close())
		}
		select {
		case <-ctx.Done():
			return nil, errors.Join(fmt.Errorf("wait for repository lock %s: %w", path, ctx.Err()), f.Close())
		case <-time.After(repoLockPollInterval):
		}
	}
}
