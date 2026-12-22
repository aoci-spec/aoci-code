// Relative-path safety validation: the first line of defence for agent input
// Index entry: safe_path.go[FS.Paths.9.S]
//
// Threat model: the MCP path argument comes from the agent, and the agent's input may be tainted by
// repository content (instructions injected through a README or a code comment); a ../ escape or an
// absolute path could land a write outside the repository. The scar of validatePathInWorkDir in the platform's agent_tools.go is transplanted here.
//
// Discipline: every path entry point of index queries, writes, and hooks passes through NormalizeRelPath first, without exception.
package fs

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// NormalizeRelPath normalizes and validates a repository-relative path.
// Rules: backslashes become forward slashes, then path.Clean, then reject empty, absolute, drive-letter, and .. escaping paths, and a path empty after cleaning.
// Returns the clean forward-slash relative path; a directory path keeps its trailing slash.
// The refusals are sentinel errors whose text is a machine token, never a
// sentence in one language: the hook, the MCP tools, and the CLI render the
// reason through the UI catalog by RelPathMessageKey, so an en-US host no
// longer sees a Chinese clause inside an English line and a zh-CN host keeps
// the wording it had.
var (
	ErrRelPathEmpty    = errors.New("path_empty")
	ErrRelPathAbsolute = errors.New("path_absolute_rejected")
	ErrRelPathDrive    = errors.New("path_drive_letter_rejected")
	ErrRelPathUNC      = errors.New("path_unc_rejected")
	ErrRelPathNoTarget = errors.New("path_without_target")
	ErrRelPathEscapes  = errors.New("path_escapes_repository")
	// ErrUnsafeDirPath reports a directory path under the repository whose
	// segment is a symbolic link, irregular entry (e.g. junction), non-directory,
	// or resolves outside the repository root.
	ErrUnsafeDirPath = errors.New("unsafe_dir_path")
)

// RelPathMessageKey names the UI catalog message that explains a
// NormalizeRelPath refusal; false for any other error.
func RelPathMessageKey(err error) (string, bool) {
	switch {
	case errors.Is(err, ErrRelPathEmpty):
		return "path.rejected.empty", true
	case errors.Is(err, ErrRelPathAbsolute):
		return "path.rejected.absolute", true
	case errors.Is(err, ErrRelPathDrive):
		return "path.rejected.drive", true
	case errors.Is(err, ErrRelPathUNC):
		return "path.rejected.unc", true
	case errors.Is(err, ErrRelPathNoTarget):
		return "path.rejected.no_target", true
	case errors.Is(err, ErrRelPathEscapes):
		return "path.rejected.escape", true
	}
	return "", false
}

func NormalizeRelPath(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", ErrRelPathEmpty
	}
	p := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")

	// Reject absolute paths (UNC, a POSIX root, a Windows drive letter); UNC is judged first, otherwise "//"
	// always lands in the absolute-path branch and the UNC reason is never reachable.
	if strings.HasPrefix(p, "//") {
		return "", ErrRelPathUNC
	}
	if strings.HasPrefix(p, "/") {
		return "", ErrRelPathAbsolute
	}
	if len(p) >= 2 && p[1] == ':' {
		return "", ErrRelPathDrive
	}

	// Remember the trailing slash (directory-entry semantics); Clean strips it
	trailingSlash := strings.HasSuffix(p, "/")

	clean := path.Clean(p)
	if clean == "." || clean == "" {
		return "", ErrRelPathNoTarget
	}
	// A .. escape: still starting with .. after Clean means out of bounds
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", ErrRelPathEscapes
	}
	// Clean can expose a drive spelling the raw check did not see: "./C:/x"
	// cleans to "C:/x", which is absolute on Windows and refused when given
	// directly. A rooted "/" cannot appear here, since Clean keeps a relative
	// path relative.
	if len(clean) >= 2 && clean[1] == ':' {
		return "", ErrRelPathDrive
	}

	if trailingSlash {
		clean += "/"
	}
	return clean, nil
}

// LstatRegularFileInRoot validates that rel normalizes strictly inside root
// and that every path segment is a real directory or, last, a regular file
// (never a symlink or irregular entry), returning the resolved path and Lstat
// info without opening or reading the file.
func LstatRegularFileInRoot(root, rel string) (string, os.FileInfo, error) {
	clean, err := NormalizeRelPath(rel)
	if err != nil {
		return "", nil, err
	}
	parts := strings.Split(clean, "/")
	current := root
	var inspected os.FileInfo
	for index, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return "", nil, err
		}
		last := index == len(parts)-1
		if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeIrregular != 0 || (last && !info.Mode().IsRegular()) || (!last && !info.IsDir()) {
			return "", nil, fmt.Errorf("not a regular file inside the repository: %s", clean)
		}
		inspected = info
	}
	return current, inspected, nil
}

// OpenRegularFileInRoot opens root/rel only when rel normalizes strictly inside
// root and every path segment is a real directory or, last, a regular file:
// symlinks, FIFOs, devices, and traversal attempts are refused before opening
// (using O_NOFOLLOW|O_NONBLOCK on Unix and reparse-point open on Windows),
// and fstat must match the lstat identity.
func OpenRegularFileInRoot(root, rel string) (*os.File, os.FileInfo, error) {
	current, inspected, err := LstatRegularFileInRoot(root, rel)
	if err != nil {
		return nil, nil, err
	}
	file, opened, err := openRegularFileNoFollow(current)
	if err != nil {
		return nil, nil, err
	}
	if !os.SameFile(inspected, opened) || !opened.Mode().IsRegular() {
		_ = file.Close()
		return nil, nil, fmt.Errorf("file changed while it was opened: %s", rel)
	}
	return file, opened, nil
}

// OpenRegularFileNoFollow opens an already-resolved path read-only without
// following symlinks or blocking on FIFOs/devices, verifying fstat matches lstat.
func OpenRegularFileNoFollow(path string) (*os.File, os.FileInfo, error) {
	return openRegularFileNoFollow(path)
}

// CountFileLinesInRoot counts lines and returns the regular file size of
// root/rel without following symlinks, escaping root, or opening non-regular
// files such as FIFOs or devices.
func CountFileLinesInRoot(root, rel string) (int, int64, error) {
	file, info, err := OpenRegularFileInRoot(root, rel)
	if err != nil {
		return 0, 0, err
	}
	defer file.Close()
	lines, err := CountLines(file)
	if err != nil {
		return 0, 0, err
	}
	return lines, info.Size(), nil
}

// HashRegularFileInRoot streams the SHA-256 of root/rel only when every
// component of rel is a real directory or, last, a regular file inside root:
// a symbolic link, a FIFO, or a device anywhere on the way is refused before
// anything is opened, the opened file must be the one inspected, and the
// bytes are hashed as they are read, never held whole (rv34, rv35).
func HashRegularFileInRoot(root, rel string) (string, error) {
	file, _, err := OpenRegularFileInRoot(root, rel)
	if err != nil {
		return "", err
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// UnsafeDirPathSegment extracts the offending repository-relative segment from
// an ErrUnsafeDirPath error, or returns "" for other errors.
func UnsafeDirPathSegment(err error) string {
	if !errors.Is(err, ErrUnsafeDirPath) {
		return ""
	}
	prefix := ErrUnsafeDirPath.Error() + ": "
	msg := err.Error()
	if idx := strings.Index(msg, prefix); idx >= 0 {
		return strings.TrimSpace(msg[idx+len(prefix):])
	}
	return ""
}

// CheckDirInRoot validates rel with NormalizeRelPath and inspects every
// existing segment under root with os.Lstat without creating directories.
// Any existing symbolic link, irregular entry, non-directory, or resolved path
// outside the resolved repository root returns an ErrUnsafeDirPath error.
func CheckDirInRoot(root, rel string) error {
	_, err := walkDirInRoot(root, rel, false, 0)
	return err
}

// EnsureDirInRoot validates rel with NormalizeRelPath, refuses any symbolic
// link, irregular entry, or non-directory segment under root, creates missing
// directory segments with perm, and confirms the resulting directory resolves
// inside the resolved repository root.
func EnsureDirInRoot(root, rel string, perm os.FileMode) (string, error) {
	return walkDirInRoot(root, rel, true, perm)
}

func walkDirInRoot(root, rel string, create bool, perm os.FileMode) (string, error) {
	clean, err := NormalizeRelPath(rel)
	if err != nil {
		return "", err
	}
	clean = strings.TrimSuffix(clean, "/")
	if clean == "" {
		return "", ErrRelPathNoTarget
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	resolvedRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		return "", err
	}
	parts := strings.Split(clean, "/")
	current := absRoot
	deepestExisting := absRoot
	for index, part := range parts {
		current = filepath.Join(current, part)
		segRel := strings.Join(parts[:index+1], "/")
		info, statErr := os.Lstat(current)
		if statErr != nil {
			if !errors.Is(statErr, os.ErrNotExist) {
				return "", statErr
			}
			if !create {
				break
			}
			if mkErr := os.Mkdir(current, perm); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return "", mkErr
			}
			info, statErr = os.Lstat(current)
			if statErr != nil {
				return "", statErr
			}
		}
		if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeIrregular != 0 || !info.IsDir() {
			return "", fmt.Errorf("%w: %s", ErrUnsafeDirPath, segRel)
		}
		deepestExisting = current
	}
	resolvedExisting, err := filepath.EvalSymlinks(deepestExisting)
	if err != nil {
		return "", err
	}
	relCheck, err := filepath.Rel(resolvedRoot, resolvedExisting)
	if err != nil || relCheck == ".." || strings.HasPrefix(relCheck, ".."+string(filepath.Separator)) || filepath.IsAbs(relCheck) {
		return "", fmt.Errorf("%w: %s", ErrUnsafeDirPath, clean)
	}
	return current, nil
}
