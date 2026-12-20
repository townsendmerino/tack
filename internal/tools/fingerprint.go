package tools

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// maxFingerprint bounds the files Fingerprint looks at: past it there is no fingerprint.
const maxFingerprint = 100_000

// Fingerprint stands for the files of the workspace as they are now: each one's path, size, mode and modification time,
// outside the walks' skips and what .gitignore files ignore. Two equal ones say no such file changed in between, as far
// as those show it; a file's content is not read. ok is false for a workspace too large to say.
func (w *Workspace) Fingerprint() (print string, ok bool) {
	h := sha256.New()
	n, ok := 0, true
	walkUnignored(w, func(p, rel string, d fs.DirEntry) error {
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if n++; err != nil || n > maxFingerprint {
			ok = false
			return filepath.SkipAll
		}
		target := ""
		if d.Type()&fs.ModeSymlink != 0 {
			target, _ = os.Readlink(p)
		}
		fmt.Fprintf(h, "%q %q %d %o %d\n", rel, target, info.Size(), info.Mode(), info.ModTime().UnixNano())
		return nil
	})
	if !ok {
		return "", false
	}
	return hex.EncodeToString(h.Sum(nil)), true
}
