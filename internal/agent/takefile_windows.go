package agent

import (
	"io"
	"os"
	"time"

	"golang.org/x/sys/windows"
)

// takeFile removes the file at path and reports whether this caller was the
// one that did, with what the file held and when it was last written.
// Renaming to a name of the caller's own does not decide it here: Windows
// renames the file a caller opened, wherever another caller moved it in the
// meantime, so two callers could both take one file, or one could read
// nothing and delete it while the other's rename failed on the deleted file.
// Instead the caller opens the file to be deleted when it closes it, which
// Windows grants to one caller at a time; a link is taken, not its target.
func takeFile(path string) ([]byte, time.Time, bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|windows.O_FILE_FLAG_DELETE_ON_CLOSE|windows.O_FILE_FLAG_OPEN_REPARSE_POINT, 0) // #nosec G304 -- a marker in pushward's own directory
	if err != nil {
		return nil, time.Time{}, false
	}
	defer func() { _ = f.Close() }()
	var written time.Time
	if info, err := f.Stat(); err == nil {
		written = info.ModTime()
	}
	b, _ := io.ReadAll(f)
	return b, written, true
}
