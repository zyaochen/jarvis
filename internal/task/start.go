package task

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zyaochen/jarvis/internal/gitx"
	"github.com/zyaochen/jarvis/internal/home"
)

// Start is the workdir as the task found it, so the task can be replayed
// later as an eval case (`jarvis eval capture`).
type Start struct {
	Empty   bool   `json:"empty,omitempty"`   // the workdir was new or empty
	Repo    string `json:"repo,omitempty"`    // git toplevel ...
	Commit  string `json:"commit,omitempty"`  // ... at this commit ...
	Sub     string `json:"sub,omitempty"`     // ... and this path inside it
	Dirty   bool   `json:"dirty,omitempty"`   // uncommitted changes were not captured
	Archive string `json:"archive,omitempty"` // plain directory: tar.gz under the task dir
	Skipped string `json:"skipped,omitempty"` // why no snapshot was taken
}

// StartArchive is the snapshot file of a plain workdir.
const StartArchive = "start.tgz"

// maxSnapshot bounds the plain-directory snapshot; bigger workdirs are
// recorded as skipped (capture them with an explicit --setup).
const maxSnapshot = 5 << 20

// snapshot records dir as the task's starting point.
func snapshot(taskDir, dir string) Start {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(entries) == 0 {
		return Start{Empty: true}
	}
	if err != nil {
		return Start{Skipped: err.Error()}
	}
	if top, err := gitx.Run(dir, "rev-parse", "--show-toplevel"); err == nil && !homeRepo(top) {
		return gitStart(top, dir)
	}
	size := int64(0)
	err = filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if info, ierr := e.Info(); ierr == nil && info.Mode().IsRegular() {
			size += info.Size()
		}
		if size > maxSnapshot {
			return errTooBig
		}
		return nil
	})
	if errors.Is(err, errTooBig) {
		return Start{Skipped: fmt.Sprintf("workdir larger than %d MB", maxSnapshot>>20)}
	}
	if err == nil {
		err = writeTarGz(filepath.Join(taskDir, StartArchive), dir)
	}
	if err != nil {
		return Start{Skipped: err.Error()}
	}
	return Start{Archive: StartArchive}
}

var errTooBig = errors.New("too big")

func gitStart(top, dir string) Start {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return Start{Skipped: err.Error()}
	}
	sub, err := filepath.Rel(top, real)
	if err != nil {
		return Start{Skipped: err.Error()}
	}
	head, err := gitx.Run(top, "rev-parse", "HEAD")
	if err != nil {
		return Start{Skipped: "no commit yet in " + top}
	}
	if sub == "." {
		sub = ""
	}
	dirty, _ := gitx.Run(top, "status", "--porcelain", "--", real) //nolint:errcheck // a failed status reads as clean; Commit is still exact
	return Start{Repo: top, Commit: head, Sub: sub, Dirty: dirty != ""}
}

func homeRepo(top string) bool {
	h, err := filepath.EvalSymlinks(home.Dir())
	return err == nil && h == top
}

func writeTarGz(path, dir string) (err error) {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	walkErr := filepath.WalkDir(dir, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil || rel == "." {
			return err
		}
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() && !info.IsDir() {
			return nil // sockets, symlinks: not part of a replayable start
		}
		hdr, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		hdr.Name = filepath.ToSlash(rel)
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
		if info.IsDir() {
			return nil
		}
		src, err := os.Open(p)
		if err != nil {
			return err
		}
		_, err = io.Copy(tw, src)
		return errors.Join(err, src.Close())
	})
	return errors.Join(walkErr, tw.Close(), gz.Close())
}
