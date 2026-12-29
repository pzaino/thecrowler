package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const (
	maxRulesetUploadBytes = 1 << 20
	maxPluginUploadBytes  = 1 << 20
	maxUploadFilenameLen  = 128
	uploadMultipartSlack  = 64 << 10
)

var (
	// uploadMu serializes file installation and registry updates so two
	// concurrent uploads cannot race on collision checks or rollback.
	uploadMu sync.Mutex

	// Upload destinations are variables so hermetic tests can redirect them.
	rulesetsUploadDir = "./rulesets"
	pluginsUploadDir  = "./plugins"

	// linkUploadFile is the atomic no-replace installation primitive. It is a
	// variable so tests can verify fail-safe behavior when hard links are
	// unavailable without ever falling back to an overwriting rename.
	linkUploadFile = os.Link
)

var (
	errUploadBodyTooLarge      = errors.New("request body too large")
	errUploadCollision         = errors.New("upload destination already exists")
	errUploadUnsafePath        = errors.New("unsafe upload path")
	errUploadAtomicUnavailable = errors.New("atomic no-replace upload installation is unavailable")
)

func isUploadTooLarge(err error) bool {
	if err == nil {
		return false
	}
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "request body too large") || strings.Contains(msg, "http: request body too large")
}

// readMultipartUpload enforces a bounded request body before multipart parsing
// and returns the uploaded part and its bytes. No temp file is created by this
// helper; failure leaves the filesystem untouched.
func readMultipartUpload(w http.ResponseWriter, r *http.Request, field string, maxBytes int64) (string, []byte, error) {
	if r.Body == nil {
		return "", nil, errors.New("request body is empty")
	}
	bodyLimit := maxBytes + uploadMultipartSlack
	if r.ContentLength > bodyLimit {
		return "", nil, errUploadBodyTooLarge
	}
	r.Body = http.MaxBytesReader(w, r.Body, bodyLimit)
	file, header, err := r.FormFile(field)
	if err != nil {
		if isUploadTooLarge(err) {
			return "", nil, errUploadBodyTooLarge
		}
		return "", nil, fmt.Errorf("read upload: %w", err)
	}
	defer file.Close() //nolint:errcheck
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		if isUploadTooLarge(err) {
			return "", nil, errUploadBodyTooLarge
		}
		return "", nil, err
	}
	if int64(len(data)) > maxBytes {
		return "", nil, errUploadBodyTooLarge
	}
	if header == nil {
		return "", nil, errors.New("missing upload metadata")
	}
	return header.Filename, data, nil
}

func uploadBodyErrorStatus(err error) int {
	if errors.Is(err, errUploadBodyTooLarge) {
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusBadRequest
}

// sanitizeUploadName validates a bare upload filename with an allow-listed
// extension. It rejects traversal, separators, hidden names, control
// characters and excessively long names.
func sanitizeUploadName(name string, allowedExts ...string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || len(name) > maxUploadFilenameLen {
		return "", errors.New("invalid filename")
	}
	if filepath.Base(name) != name || strings.ContainsAny(name, `/\`) ||
		strings.ContainsRune(name, '\x00') || strings.HasPrefix(name, ".") ||
		strings.Contains(name, "..") {
		return "", errors.New("invalid filename")
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return "", errors.New("invalid filename")
		}
	}
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(name), "."))
	for _, allowed := range allowedExts {
		if ext == strings.ToLower(strings.TrimPrefix(allowed, ".")) {
			return ext, nil
		}
	}
	return "", errors.New("unsupported file extension")
}

func sanitizeRulesetUploadName(name string) (string, error) {
	return sanitizeUploadName(name, "yaml", "yml", "json")
}

func sanitizePluginUploadName(name string) (string, error) {
	return sanitizeUploadName(name, "js")
}

// ensureUploadDir validates that dir (and an existing destination file) is not
// a symlink, creates a missing directory, and reports collision when the target
// already exists.
func ensureUploadDirAndTarget(dir, name string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("upload directory is not configured")
	}
	info, err := os.Lstat(dir)
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: upload directory must not be a symlink", errUploadUnsafePath)
		}
		if !info.IsDir() {
			return "", errors.New("upload destination is not a directory")
		}
	} else if errors.Is(err, os.ErrNotExist) {
		if err := os.MkdirAll(dir, 0o750); err != nil { // #nosec G301 -- service-owned upload tree is group-readable only
			return "", err
		}
	} else {
		return "", err
	}
	destination := filepath.Join(dir, name)
	if filepath.Dir(destination) != filepath.Clean(dir) {
		return "", fmt.Errorf("%w: invalid upload destination", errUploadUnsafePath)
	}
	info, err = os.Lstat(destination) // #nosec G703 -- name is a validated bare filename and destination is under dir
	if err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("%w: upload destination must not be a symlink", errUploadUnsafePath)
		}
		return "", errUploadCollision
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return destination, nil
}

// installUploadFile writes data into dir/name with an atomic no-replace
// installation. The temporary file is created in the destination directory,
// flushed and chmod 0600, then hard-linked into place: link(2) atomically fails
// with EEXIST instead of replacing an existing entry, and it is safe across
// independent Events processes sharing storage. If hard links are unavailable
// the operation fails safely rather than falling back to an overwriting rename.
func installUploadFile(dir, name string, data []byte) (string, error) {
	destination, err := ensureUploadDirAndTarget(dir, name)
	if err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return "", err
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return "", err
	}
	if err := linkUploadFile(tmpName, destination); err != nil {
		_ = os.Remove(tmpName)
		if errors.Is(err, fs.ErrExist) {
			// Distinguish a racing symlink destination from an ordinary
			// collision so callers keep reporting unsafe paths as 400.
			if info, lstatErr := os.Lstat(destination); lstatErr == nil && info.Mode()&os.ModeSymlink != 0 {
				return "", fmt.Errorf("%w: upload destination must not be a symlink", errUploadUnsafePath)
			}
			return "", errUploadCollision
		}
		return "", fmt.Errorf("%w: %v", errUploadAtomicUnavailable, err)
	}
	if err := os.Remove(tmpName); err != nil {
		// Roll back only the link created by this operation.
		_ = os.Remove(destination)
		return "", fmt.Errorf("cleaning upload temporary file: %w", err)
	}
	return destination, nil
}
