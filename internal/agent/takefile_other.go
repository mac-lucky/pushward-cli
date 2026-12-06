//go:build !windows

package agent

import (
	"crypto/rand"
	"os"
	"time"
)

// takeFile removes the file at path and reports whether this caller was the
// one that did, with what the file held and when it was last written. The
// file moves to a name of the caller's own first: on APFS two removes of one
// file can both succeed.
func takeFile(path string) ([]byte, time.Time, bool) {
	mine := path + ".taken-" + rand.Text()
	if os.Rename(path, mine) != nil {
		return nil, time.Time{}, false
	}
	var written time.Time
	if info, err := os.Stat(mine); err == nil {
		written = info.ModTime()
	}
	b, _ := os.ReadFile(mine) // #nosec G304 -- the caller's own name for a file in its directory
	_ = os.Remove(mine)
	return b, written, true
}
