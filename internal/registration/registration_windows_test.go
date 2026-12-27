package registration

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

func windowsFixture(t *testing.T) (Registration, string) {
	t.Helper()
	dir := t.TempDir()
	exe := filepath.Join(dir, "Fox WebUSB 主机.exe")
	writeFixture(t, exe, "host binary")
	r := New(exe)
	// Map each logical lookup to a different isolated HKCU location, so
	// machine-view cases run without elevation and never touch Firefox.
	base := `Software\FoxWebUSBRegistrationTest-` + rand.Text()
	for i := range r.targets {
		r.targets[i].root = registry.CURRENT_USER
		r.targets[i].path = fmt.Sprintf(`%s\view%d`, base, i)
	}
	t.Cleanup(func() {
		for _, target := range r.targets {
			child := target.path + `\other-child`
			for _, path := range []string{child, target.path} {
				if err := registry.DeleteKey(target.root, path); err != nil && !errors.Is(err, registry.ErrNotExist) {
					t.Error(err)
				}
			}
		}
		if err := registry.DeleteKey(registry.CURRENT_USER, base); err != nil && !errors.Is(err, registry.ErrNotExist) {
			t.Error(err)
		}
	})
	return r, filepath.Join(dir, manifestName)
}

func fixtureKey(t *testing.T, target registryTarget, child string) registry.Key {
	t.Helper()
	key, _, err := registry.CreateKey(target.root, target.path+child, registry.ALL_ACCESS|target.view)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { key.Close() })
	return key
}

func writeFixture(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func legacyManifest(t *testing.T, exe string) string {
	t.Helper()
	path, err := json.Marshal(exe)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"name":"fox_webusb", "description":"Fox WebUSB native host", "path":%s, "type":"stdio", "allowed_extensions":["fox-webusb@all-the-shit-hub.github"]}`, path) + "\n"
}

func requireState(t *testing.T, r Registration, want State) {
	t.Helper()
	got, err := r.Status()
	if got != want || (err != nil && (want == Missing || want == Registered)) {
		t.Fatalf("Status() = %q, %v; want %q", got, err, want)
	}
}

func requireFixture(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != want {
		t.Fatalf("file %s = %q, %v; want %q", path, got, err, want)
	}
}

func TestRegistrationRoundTrip(t *testing.T) {
	r, path := windowsFixture(t)
	// HKCU Software is shared on supported Windows: opening either view of
	// the same key must not be mistaken for a second owner on uninstall.
	r.targets[1].path = r.targets[0].path
	key := fixtureKey(t, r.targets[0], "")
	child := fixtureKey(t, r.targets[0], `\other-child`)
	if err := key.SetStringValue("other-value", "keep"); err != nil {
		t.Fatal(err)
	}
	if err := child.SetDWordValue("", 42); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(filepath.Dir(path), "user.log")
	writeFixture(t, log, "keep log")
	requireState(t, r, Missing)
	if err := r.Register(); err != nil {
		t.Fatal(err)
	}
	requireState(t, r, Registered)
	if value, kind, err := key.GetStringValue(""); err != nil || kind != registry.SZ || value != path {
		t.Fatalf("default = %q, %v, %v; want REG_SZ %q", value, kind, err, path)
	}
	if err := r.Register(); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.Unregister(); err != nil {
			t.Fatal(err)
		}
	}
	requireState(t, r, Missing)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest still present or inaccessible: %v", err)
	}
	if _, _, err := key.GetValue("", nil); !errors.Is(err, registry.ErrNotExist) {
		t.Fatalf("default still present or inaccessible: %v", err)
	}
	if value, _, err := key.GetStringValue("other-value"); err != nil || value != "keep" {
		t.Fatalf("unrelated registry value = %q, %v", value, err)
	}
	if value, _, err := child.GetIntegerValue(""); err != nil || value != 42 {
		t.Fatalf("unrelated registry child = %d, %v", value, err)
	}
	requireFixture(t, r.exe, "host binary")
	requireFixture(t, log, "keep log")
}

func TestRegisterRepairsOwnedInstallation(t *testing.T) {
	t.Run("manifest missing", func(t *testing.T) {
		r, path := windowsFixture(t)
		key := fixtureKey(t, r.targets[0], "")
		alias := filepath.ToSlash(path)
		if err := key.SetStringValue("", alias); err != nil {
			t.Fatal(err)
		}
		requireState(t, r, Broken)
		if err := r.Register(); err != nil {
			t.Fatal(err)
		}
		requireState(t, r, Registered)
		if value, _, err := key.GetStringValue(""); err != nil || value != alias {
			t.Fatalf("repair replaced owned default: %q, %v", value, err)
		}
	})
	t.Run("legacy manifest not registered", func(t *testing.T) {
		r, path := windowsFixture(t)
		original := legacyManifest(t, filepath.ToSlash(r.exe))
		writeFixture(t, path, original)
		requireState(t, r, Missing)
		if err := r.Register(); err != nil {
			t.Fatal(err)
		}
		requireState(t, r, Registered)
		requireFixture(t, path, original)
	})
}

func TestRegisterRefusesCompetingViews(t *testing.T) {
	for i, name := range []string{"current user native", "current user alternate", "machine 32-bit", "machine 64-bit"} {
		t.Run(name, func(t *testing.T) {
			r, path := windowsFixture(t)
			key := fixtureKey(t, r.targets[i], "")
			other := filepath.Join(t.TempDir(), manifestName)
			if err := key.SetStringValue("", other); err != nil {
				t.Fatal(err)
			}
			requireState(t, r, Conflict)
			if err := r.Register(); err == nil {
				t.Fatal("registered over another installation")
			}
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("created manifest despite competing installation: %v", err)
			}
			if value, _, err := key.GetStringValue(""); err != nil || value != other {
				t.Fatalf("competing default = %q, %v; want %q", value, err, other)
			}
		})
	}
}

func TestUnregisterPreservesManifestUsedByAnotherBinding(t *testing.T) {
	for i, name := range []string{"alternate current-user", "32-bit machine", "64-bit machine"} {
		t.Run(name, func(t *testing.T) {
			r, path := windowsFixture(t)
			data := legacyManifest(t, r.exe)
			writeFixture(t, path, data)
			key := fixtureKey(t, r.targets[i+1], "")
			if err := key.SetStringValue("", path); err != nil {
				t.Fatal(err)
			}
			if err := r.Register(); err != nil {
				t.Fatal(err)
			}
			if err := r.Unregister(); err != nil {
				t.Fatal(err)
			}
			requireState(t, r, Missing)
			requireFixture(t, path, data)
			if value, _, err := key.GetStringValue(""); err != nil || value != path {
				t.Fatalf("shared default = %q, %v; want %q", value, err, path)
			}
		})
	}
}

func TestUnregisterExposesCompetingFallbackWithoutChangingIt(t *testing.T) {
	r, path := windowsFixture(t)
	if err := r.Register(); err != nil {
		t.Fatal(err)
	}
	key := fixtureKey(t, r.targets[2], "")
	other := filepath.Join(t.TempDir(), manifestName)
	data := legacyManifest(t, r.exe+"-other")
	writeFixture(t, other, data)
	if err := key.SetStringValue("", other); err != nil {
		t.Fatal(err)
	}
	requireState(t, r, Registered)
	if err := r.Unregister(); err != nil {
		t.Fatal(err)
	}
	requireState(t, r, Conflict)
	if value, _, err := key.GetStringValue(""); err != nil || value != other {
		t.Fatalf("fallback default = %q, %v; want %q", value, err, other)
	}
	requireFixture(t, other, data)
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the manifest could still be referenced by a path alias: %v", err)
	}
}

func TestUnregisterCleansBrokenOwnedDefault(t *testing.T) {
	r, path := windowsFixture(t)
	key := fixtureKey(t, r.targets[0], "")
	if err := key.SetStringValue("", path); err != nil {
		t.Fatal(err)
	}
	requireState(t, r, Broken)
	if err := r.Unregister(); err != nil {
		t.Fatal(err)
	}
	requireState(t, r, Missing)
}

func TestRegistrationRefusesUnsafeLocalManifest(t *testing.T) {
	for _, name := range []string{"wrong executable", "duplicate field", "malformed"} {
		t.Run(name, func(t *testing.T) {
			r, path := windowsFixture(t)
			var data string
			switch name {
			case "wrong executable":
				data = legacyManifest(t, filepath.Join(filepath.Dir(r.exe), "foreign.exe"))
			case "duplicate field":
				data = strings.Replace(legacyManifest(t, r.exe), `"name":`, `"name":"unrelated", "name":`, 1)
			case "malformed":
				data = `{"name":`
			}
			writeFixture(t, path, data)
			key := fixtureKey(t, r.targets[0], "")
			if err := key.SetStringValue("", path); err != nil {
				t.Fatal(err)
			}
			requireState(t, r, Conflict)
			if err := r.Register(); err == nil {
				t.Fatal("accepted unsafe manifest")
			}
			if err := r.Unregister(); err == nil {
				t.Fatal("allowed removing a potentially foreign registration")
			}
			requireFixture(t, path, data)
			if value, _, err := key.GetStringValue(""); err != nil || value != path {
				t.Fatalf("original default = %q, %v", value, err)
			}
		})
	}
}

func TestRegistrationRefusesManifestSymlink(t *testing.T) {
	r, path := windowsFixture(t)
	target := filepath.Join(t.TempDir(), manifestName)
	data := legacyManifest(t, r.exe)
	writeFixture(t, target, data)
	if err := os.Symlink(target, path); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) || errors.Is(err, windows.ERROR_ACCESS_DENIED) {
			t.Skipf("Windows symbolic links unavailable: %v", err)
		}
		t.Fatal(err)
	}
	requireState(t, r, Conflict)
	if err := r.Register(); err == nil {
		t.Fatal("accepted a manifest symlink")
	}
	if err := r.Unregister(); err == nil {
		t.Fatal("allowed deleting a manifest symlink")
	}
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Fatalf("manifest link = %q, %v; want %q", got, err, target)
	}
	requireFixture(t, target, data)
}
