package registration

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode/utf8"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const registryPath = `Software\Mozilla\NativeMessagingHosts\` + hostName
const manifestReadFlags = os.O_RDONLY | windows.O_FILE_FLAG_OPEN_REPARSE_POINT

// Registration manages the Firefox native messaging binding for one executable.
type Registration struct {
	exe     string
	targets [4]registryTarget // The writable current-user target is first.
}

type registryTarget struct {
	root registry.Key
	path string
	view uint32
}

// Serialize dashboard actions in this process. Registry changes made by other
// programs are checked again before setting or deleting the unnamed value.
var registrationMu sync.Mutex

// New addresses the registration for an absolute executable path.
func New(exe string) Registration {
	return Registration{exe: filepath.Clean(exe), targets: [4]registryTarget{
		{registry.CURRENT_USER, registryPath, registry.WOW64_64KEY},
		{registry.CURRENT_USER, registryPath, registry.WOW64_32KEY},
		{registry.LOCAL_MACHINE, registryPath, registry.WOW64_32KEY},
		{registry.LOCAL_MACHINE, registryPath, registry.WOW64_64KEY},
	}}
}

func normalPath(path string) bool {
	if !filepath.IsAbs(path) || !utf8.ValidString(path) || strings.ContainsRune(path, 0) ||
		strings.ContainsRune(path[len(filepath.VolumeName(path)):], ':') {
		return false
	}
	// These namespace paths can name devices rather than filesystem objects.
	path = filepath.FromSlash(path)
	return !strings.HasPrefix(path, `\\.\`) && !strings.HasPrefix(path, `\\?\`)
}

func samePath(path, expected string) bool {
	return normalPath(path) && strings.EqualFold(filepath.Clean(path), expected)
}

func isReparsePoint(info os.FileInfo) bool {
	attrs := info.Sys().(*syscall.Win32FileAttributeData).FileAttributes
	return attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func publishManifest(dir *os.Root, stage string) error {
	// MoveFile without MOVEFILE_REPLACE_EXISTING works on filesystems without
	// hard links, such as exFAT, and fails if the destination already exists.
	from, err := windows.UTF16PtrFromString(filepath.Join(dir.Name(), stage))
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(filepath.Join(dir.Name(), manifestName))
	if err != nil {
		return err
	}
	return windows.MoveFile(from, to)
}

func (r Registration) openDirectory() (*os.Root, State, error) {
	if !normalPath(r.exe) || strings.EqualFold(filepath.Base(r.exe), manifestName) {
		return nil, Broken, fmt.Errorf("an absolute Windows native host executable path is required: %q", r.exe)
	}
	dir := filepath.Dir(r.exe)
	for path := dir; path != filepath.Dir(path); path = filepath.Dir(path) {
		info, err := os.Lstat(path)
		if err != nil {
			return nil, Broken, err
		}
		if !info.IsDir() || isReparsePoint(info) {
			return nil, Conflict, fmt.Errorf("native host directory is not an ordinary directory: %s", path)
		}
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, Broken, err
	}
	return root, "", nil
}

var errRegistryLink = errors.New("native host registry path contains a symbolic link")

func (t registryTarget) open(create bool, leafAccess uint32) (registry.Key, error) {
	// Open every component without following registry links. Hold each parent
	// handle until the child is opened so writes stay in the selected hive.
	const openLink = 0x8 // REG_OPTION_OPEN_LINK
	parent := t.root
	defer func() {
		if parent != t.root {
			parent.Close()
		}
	}()
	path := t.path
	for {
		part, rest, more := strings.Cut(path, `\`)
		name, err := windows.UTF16PtrFromString(part)
		if err != nil {
			return 0, err
		}
		access := uint32(registry.QUERY_VALUE) | t.view
		if !more {
			access |= leafAccess
		}
		var handle windows.Handle
		err = windows.RegOpenKeyEx(windows.Handle(parent), name, openLink, access, &handle)
		key := registry.Key(handle)
		if create && errors.Is(err, registry.ErrNotExist) {
			var existed bool
			key, existed, err = registry.CreateKey(parent, part, access)
			if err == nil && existed {
				key.Close()
				return 0, errors.New("native host registry path changed while registering")
			}
		}
		if err != nil {
			return 0, err
		}
		_, kind, err := key.GetValue("SymbolicLinkValue", nil)
		if err == nil && kind == registry.LINK {
			key.Close()
			return 0, errRegistryLink
		}
		if err != nil && !errors.Is(err, registry.ErrNotExist) {
			key.Close()
			return 0, err
		}
		if !more {
			return key, nil
		}
		if parent != t.root {
			parent.Close()
		}
		parent, path = key, rest
	}
}

type binding uint8

const (
	noBinding binding = iota
	ownBinding
	otherBinding
)

func inspectBinding(key registry.Key, manifestPath string) (binding, error) {
	size, typ, err := key.GetValue("", nil)
	if errors.Is(err, registry.ErrNotExist) {
		return noBinding, nil
	}
	if err != nil {
		return noBinding, err
	}
	if typ != registry.SZ || size < 2 || size > 2*windows.MAX_LONG_PATH || size%2 != 0 {
		return otherBinding, nil
	}
	data := make([]byte, size)
	size, typ, err = key.GetValue("", data)
	if err != nil {
		return noBinding, err
	}
	if typ != registry.SZ || size < 2 || size%2 != 0 {
		return otherBinding, nil
	}
	value := make([]uint16, size/2-1)
	if data[size-2] != 0 || data[size-1] != 0 {
		return otherBinding, nil
	}
	for i := range value {
		value[i] = binary.LittleEndian.Uint16(data[i*2:])
		if value[i] == 0 {
			return otherBinding, nil // Do not accept a path truncated at an embedded NUL.
		}
	}
	if samePath(windows.UTF16ToString(value), manifestPath) {
		return ownBinding, nil
	}
	return otherBinding, nil
}

func (r Registration) bindings(path string) (found [4]binding, err error) {
	for i, target := range r.targets {
		key, err := target.open(false, 0)
		if errors.Is(err, registry.ErrNotExist) {
			continue
		}
		if err != nil {
			return found, fmt.Errorf("inspect native host registry: %w", err)
		}
		found[i], err = inspectBinding(key, path)
		key.Close()
		if err != nil {
			return found, fmt.Errorf("read native host registry default: %w", err)
		}
	}
	return found, nil
}

func competingBinding(bindings [4]binding) bool {
	// An existing owned HKCU value already takes precedence. Creating a new
	// default must not shadow a different installation in any other view.
	if bindings[0] != noBinding {
		return bindings[0] == otherBinding
	}
	for _, binding := range bindings[1:] {
		if binding == otherBinding {
			return true
		}
	}
	return false
}

func (r Registration) inspect(dir *os.Root) (State, os.FileInfo, error) {
	bindings, err := r.bindings(filepath.Join(dir.Name(), manifestName))
	if err != nil {
		if errors.Is(err, errRegistryLink) {
			return Conflict, nil, err
		}
		return Broken, nil, err
	}
	if competingBinding(bindings) {
		return Conflict, nil, errors.New("another Firefox native host registration uses fox_webusb")
	}
	info, owned, err := readManifest(dir, r.exe)
	if err != nil {
		return Broken, nil, err
	}
	if info != nil && !owned {
		return Conflict, nil, fmt.Errorf("native manifest is not owned by this executable: %s", filepath.Join(dir.Name(), manifestName))
	}
	if state, err := checkExecutable(dir, r.exe, false); err != nil {
		return state, nil, err
	}
	if bindings[0] != ownBinding {
		return Missing, info, nil
	}
	if !owned {
		return Broken, nil, errMissingManifest
	}
	return Registered, info, nil
}

// Status reports the current-user registration state for this executable.
func (r Registration) Status() (State, error) {
	registrationMu.Lock()
	defer registrationMu.Unlock()
	dir, state, err := r.openDirectory()
	if err != nil {
		return state, err
	}
	defer dir.Close()
	state, _, err = r.inspect(dir)
	return state, err
}

// Register creates or repairs the current-user binding without replacing other files or registrations.
func (r Registration) Register() error {
	registrationMu.Lock()
	defer registrationMu.Unlock()
	dir, _, err := r.openDirectory()
	if err != nil {
		return err
	}
	defer dir.Close()
	state, info, err := r.inspect(dir)
	if state == Registered {
		return nil
	}
	if err != nil && !errors.Is(err, errMissingManifest) {
		return err
	}
	key, err := r.targets[0].open(true, registry.SET_VALUE)
	if err != nil {
		return fmt.Errorf("open current-user native host registry: %w", err)
	}
	defer key.Close()
	path := filepath.Join(dir.Name(), manifestName)
	current, err := inspectBinding(key, path)
	if err != nil {
		return err
	}
	if current == otherBinding {
		return errors.New("current-user Firefox native host registration has changed")
	}
	if info == nil {
		if err := createManifest(dir, r.exe); err != nil {
			return fmt.Errorf("publish Firefox native manifest: %w", err)
		}
	}
	if current == ownBinding {
		return nil
	}
	bindings, err := r.bindings(path)
	if err != nil {
		return err
	}
	if competingBinding(bindings) {
		return errors.New("another Firefox native host registration uses fox_webusb")
	}
	if bindings[0] == ownBinding {
		return nil
	}
	// A failed registry write leaves a complete owned manifest. It can be
	// reused on retry; deleting it could break a concurrently added binding.
	return key.SetStringValue("", path)
}

// Unregister removes only this executable's current-user binding and an unshared, owned manifest.
func (r Registration) Unregister() error {
	registrationMu.Lock()
	defer registrationMu.Unlock()
	dir, _, err := r.openDirectory()
	if err != nil {
		return err
	}
	defer dir.Close()
	if _, err := checkExecutable(dir, r.exe, true); err != nil {
		return err
	}
	path := filepath.Join(dir.Name(), manifestName)
	bindings, err := r.bindings(path)
	if err != nil {
		return err
	}
	if bindings[0] == otherBinding {
		return errors.New("current-user Firefox native host registration belongs to another installation")
	}
	info, owned, err := readManifest(dir, r.exe)
	if err != nil {
		return err
	}
	if info != nil && !owned {
		return fmt.Errorf("native manifest is not owned by this executable: %s", path)
	}
	if bindings[0] == ownBinding {
		key, err := r.targets[0].open(false, registry.SET_VALUE)
		if err != nil {
			return err
		}
		defer key.Close()
		current, err := inspectBinding(key, path)
		if err != nil {
			return err
		}
		switch current {
		case otherBinding:
			return errors.New("current-user Firefox native host registration has changed")
		case ownBinding:
			// Do not delete the key: it can contain unrelated values or subkeys.
			if err := key.DeleteValue(""); err != nil && !errors.Is(err, registry.ErrNotExist) {
				return err
			}
		}
	}
	if !owned {
		return nil
	}
	// Re-read all views after removing the value. HKCU Software is normally
	// shared, so counting its 32-bit view before removal would double-count
	// our own entry. Keep the file if any binding remains: another registry
	// path can still reach it through a path alias that we do not own.
	bindings, err = r.bindings(path)
	if err != nil {
		return err
	}
	for _, binding := range bindings {
		if binding != noBinding {
			return nil
		}
	}
	return removeManifest(dir, info)
}

var errMissingManifest = errors.New("registered Firefox native manifest is missing")
