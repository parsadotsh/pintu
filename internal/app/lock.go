package app

import (
	"errors"
	"os"
	"time"
)

// ErrRunning means another Pintu is using the data folder.
// ErrRunning: another Pintu has the data folder.
var ErrRunning = errors.New("Pintu is already running. Quit it first")

// restartedEnv is set for a Pintu started by one that is just quitting.
const restartedEnv = "PINTU_RESTARTED"

// lockDataDir makes this the only Pintu using the data folder. After a
// restart it waits a moment for the one before to be gone.
func lockDataDir(dir string) (unlock func(), err error) {
	tries := 1
	if os.Getenv(restartedEnv) != "" {
		os.Unsetenv(restartedEnv)
		tries = 100
	}
	for i := range tries {
		if i > 0 {
			time.Sleep(100 * time.Millisecond)
		}
		if unlock, err = tryLock(dir); !errors.Is(err, ErrRunning) {
			break
		}
	}
	return unlock, err
}
