//go:build linux || darwin

package registration

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// Registration manages the Firefox native messaging manifest for one executable.
type Registration struct {
	exe        string
	userDir    string
	preferred  string // Newer Linux Firefox checks this XDG directory first.
	systemDirs []string
	homeErr    error
}

const manifestReadFlags = os.O_RDONLY | unix.O_NOFOLLOW | unix.O_NONBLOCK

var registrationMu sync.Mutex

// New addresses the registration for an absolute executable path.
func New(exe string) Registration {
	home, err := os.UserHomeDir()
	r := Registration{exe: exe, homeErr: err}
	if runtime.GOOS == "darwin" {
		r.userDir = filepath.Join(home, "Library", "Application Support", "Mozilla", "NativeMessagingHosts")
		r.systemDirs = []string{"/Library/Application Support/Mozilla/NativeMessagingHosts"}
	} else {
		r.userDir = filepath.Join(home, ".mozilla", "native-messaging-hosts")
		r.systemDirs = []string{"/usr/lib/mozilla/native-messaging-hosts", "/usr/lib64/mozilla/native-messaging-hosts"}
		config := os.Getenv("XDG_CONFIG_HOME")
		if !filepath.IsAbs(config) {
			config = filepath.Join(home, ".config")
		}
		r.preferred = filepath.Join(config, "mozilla", "native-messaging-hosts")
	}
	return r
}

func samePath(path, expected string) bool {
	if !filepath.IsAbs(path) || !utf8.ValidString(path) || strings.ContainsRune(path, 0) {
		return false
	}
	if path == expected {
		return true
	}
	// A spelling through a symlinked ancestor (e.g. /var on macOS) is
	// acceptable, but the executable itself must not be a symbolic link.
	parent, name := filepath.Split(path)
	if name != filepath.Base(expected) {
		return false
	}
	dir, err := filepath.EvalSymlinks(parent)
	return err == nil && dir == filepath.Dir(expected)
}

func isReparsePoint(os.FileInfo) bool { return false }

func publishManifest(dir *os.Root, stage string) error {
	return dir.Link(stage, manifestName)
}

func (r Registration) executable() (string, error) {
	parent, name := filepath.Split(r.exe)
	if !filepath.IsAbs(r.exe) || !utf8.ValidString(r.exe) || strings.ContainsRune(r.exe, 0) || name == "" || name == manifestName {
		return "", fmt.Errorf("an absolute native host executable path is required: %q", r.exe)
	}
	dir, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

// openManifestDirectory does not create the directory, even when absent.
func openManifestDirectory(path string) (*os.Root, error) {
	real, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return os.OpenRoot(real)
}

func (r Registration) openUserDirectory() (*os.Root, error) {
	if r.homeErr != nil {
		return nil, r.homeErr
	}
	if !filepath.IsAbs(r.userDir) {
		return nil, errors.New("Firefox user manifest directory requires an absolute home path")
	}
	return openManifestDirectory(r.userDir)
}

func inspectOther(path, exe string) (present, owned bool, err error) {
	dir, err := openManifestDirectory(path)
	if dir == nil {
		return false, false, err
	}
	defer dir.Close()
	info, owned, err := readManifest(dir, exe)
	return info != nil, owned, err
}

func (r Registration) inspect(dir *os.Root, exe string) (State, error) {
	if r.preferred != "" {
		present, owned, err := inspectOther(r.preferred, exe)
		if err != nil {
			return Broken, err
		}
		if owned {
			return Registered, nil
		}
		if present {
			return Conflict, fmt.Errorf("another Firefox native manifest exists: %s", filepath.Join(r.preferred, manifestName))
		}
	}
	if dir != nil {
		info, owned, err := readManifest(dir, exe)
		if err != nil {
			return Broken, err
		}
		if owned {
			return Registered, nil
		}
		if info != nil {
			return Conflict, fmt.Errorf("native manifest is not owned by this executable: %s", filepath.Join(dir.Name(), manifestName))
		}
	}
	for _, path := range r.systemDirs {
		present, owned, err := inspectOther(path, exe)
		if err != nil {
			return Broken, err
		}
		if present && !owned {
			return Conflict, fmt.Errorf("another Firefox native manifest exists: %s", filepath.Join(path, manifestName))
		}
	}
	return Missing, nil
}

// Status reports the current-user registration state for this executable.
func (r Registration) Status() (State, error) {
	registrationMu.Lock()
	defer registrationMu.Unlock()
	exe, err := r.executable()
	if err != nil {
		return Broken, err
	}
	dir, err := os.OpenRoot(filepath.Dir(exe))
	if err != nil {
		return Broken, err
	}
	defer dir.Close()
	if state, err := checkExecutable(dir, exe, false); err != nil {
		return state, err
	}
	user, err := r.openUserDirectory()
	if err != nil {
		return Broken, err
	}
	if user != nil {
		defer user.Close()
	}
	return r.inspect(user, exe)
}

func (r Registration) checkWritableDirectory(dir *os.Root, exe string) error {
	if dir == nil || dir.Name() != filepath.Dir(exe) {
		return fmt.Errorf("place the native host executable in Firefox's user manifest directory: %s", r.userDir)
	}
	for _, path := range r.systemDirs {
		real, err := filepath.EvalSymlinks(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if real == dir.Name() {
			return fmt.Errorf("Firefox user manifest directory resolves to a system location: %s", path)
		}
	}
	return nil
}

// Register writes the Firefox manifest only when it can reside beside the executable.
func (r Registration) Register() error {
	registrationMu.Lock()
	defer registrationMu.Unlock()
	exe, err := r.executable()
	if err != nil {
		return err
	}
	dir, err := r.openUserDirectory()
	if err != nil {
		return err
	}
	if dir != nil {
		defer dir.Close()
	}
	if err := r.checkWritableDirectory(dir, exe); err != nil {
		return err
	}
	if _, err := checkExecutable(dir, exe, false); err != nil {
		return err
	}
	state, err := r.inspect(dir, exe)
	if err != nil || state == Registered {
		return err
	}
	return createManifest(dir, exe)
}

// Unregister removes the owned manifest in Firefox's user manifest directory
// only when that directory is also the executable's directory.
func (r Registration) Unregister() error {
	registrationMu.Lock()
	defer registrationMu.Unlock()
	exe, err := r.executable()
	if err != nil {
		return err
	}
	dir, err := r.openUserDirectory()
	if err != nil {
		return err
	}
	var info os.FileInfo
	var owned bool
	if dir != nil {
		defer dir.Close()
		info, owned, err = readManifest(dir, exe)
		if err != nil {
			return err
		}
	}
	if info == nil {
		if r.preferred != "" {
			_, owned, err := inspectOther(r.preferred, exe)
			if err != nil {
				return err
			}
			if owned {
				return fmt.Errorf("manage this Firefox native manifest at %s", filepath.Join(r.preferred, manifestName))
			}
		}
		return nil
	}
	if !owned {
		return fmt.Errorf("native manifest is not owned by this executable: %s", filepath.Join(dir.Name(), manifestName))
	}
	if err := r.checkWritableDirectory(dir, exe); err != nil {
		return err
	}
	if _, err := checkExecutable(dir, exe, true); err != nil {
		return err
	}
	return removeManifest(dir, info)
}
