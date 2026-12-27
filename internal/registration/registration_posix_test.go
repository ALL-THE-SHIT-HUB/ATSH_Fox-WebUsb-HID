//go:build linux || darwin

package registration

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func posixFixture(t *testing.T, alongside bool) (Registration, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "xdg"))
	dir := New(filepath.Join(home, "fox-webusb-host")).userDir
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	exeDir := home
	if alongside {
		exeDir = dir
	}
	r := New(filepath.Join(exeDir, "fox-webusb-host"))
	r.systemDirs = []string{filepath.Join(home, "system")}
	if err := os.WriteFile(r.exe, []byte("host binary"), 0700); err != nil {
		t.Fatal(err)
	}
	return r, filepath.Join(dir, manifestName)
}

func requirePosixState(t *testing.T, r Registration, want State) {
	t.Helper()
	got, err := r.Status()
	if got != want || (err != nil && (want == Missing || want == Registered)) {
		t.Fatalf("Status() = %q, %v; want %q", got, err, want)
	}
}

func writeLegacy(t *testing.T, path, exe string) string {
	t.Helper()
	encoded, err := json.Marshal(exe)
	if err != nil {
		t.Fatal(err)
	}
	data := fmt.Sprintf(`{"name":"fox_webusb","description":"Fox WebUSB native host","path":%s,"type":"stdio","allowed_extensions":["fox-webusb@all-the-shit-hub.github"]}`, encoded)
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return data
}

func TestPOSIXRegistrationRoundTrip(t *testing.T) {
	r, path := posixFixture(t, true)
	log := filepath.Join(filepath.Dir(path), "user.log")
	if err := os.WriteFile(log, []byte("user log"), 0600); err != nil {
		t.Fatal(err)
	}
	requirePosixState(t, r, Missing)
	if err := r.Register(); err != nil {
		t.Fatal(err)
	}
	requirePosixState(t, r, Registered)
	if err := r.Register(); err != nil {
		t.Fatal(err)
	}
	if stat, err := os.Stat(path); err != nil || stat.Mode().Perm()&0077 != 0 {
		t.Fatalf("manifest is not private: %v, %v", stat, err)
	}
	for range 2 {
		if err := r.Unregister(); err != nil {
			t.Fatal(err)
		}
	}
	requirePosixState(t, r, Missing)
	for path, want := range map[string]string{r.exe: "host binary", log: "user log"} {
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("%s = %q, %v; want %q", path, data, err, want)
		}
	}
}

func TestPOSIXRecognizesButDoesNotChangeDeveloperInstall(t *testing.T) {
	r, path := posixFixture(t, false)
	if err := r.Register(); err == nil || !strings.Contains(err.Error(), r.userDir) {
		t.Fatalf("Register() = %v; want required directory %s", err, r.userDir)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created manifest outside executable directory: %v", err)
	}
	original := writeLegacy(t, path, r.exe)
	requirePosixState(t, r, Registered)
	if err := r.Unregister(); err == nil || !strings.Contains(err.Error(), r.userDir) {
		t.Fatalf("Unregister() = %v; want required directory %s", err, r.userDir)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != original {
		t.Fatalf("developer manifest = %q, %v; want %q", data, err, original)
	}
}

func TestPOSIXDetectsForeignManifests(t *testing.T) {
	for _, location := range []string{"user", "system", "xdg"} {
		t.Run(location, func(t *testing.T) {
			r, path := posixFixture(t, true)
			other := path
			switch location {
			case "system":
				other = filepath.Join(r.systemDirs[0], manifestName)
			case "xdg":
				if r.preferred == "" {
					t.Skip("this Firefox port does not use XDG paths")
				}
				other = filepath.Join(r.preferred, manifestName)
			}
			if err := os.MkdirAll(filepath.Dir(other), 0700); err != nil {
				t.Fatal(err)
			}
			original := writeLegacy(t, other, r.exe+"-other")
			requirePosixState(t, r, Conflict)
			if err := r.Register(); err == nil {
				t.Fatal("registered over a foreign manifest")
			}
			if location != "user" {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("wrote a new manifest despite a foreign installation: %v", err)
				}
			}
			_ = r.Unregister() // Whether or not there is an owned user binding, the other file must remain.
			if data, err := os.ReadFile(other); err != nil || string(data) != original {
				t.Fatalf("foreign manifest = %q, %v; want %q", data, err, original)
			}
		})
	}
}

func TestPOSIXRejectsManifestSymlinkAndUsesRealDirectory(t *testing.T) {
	r, path := posixFixture(t, true)
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, manifestName)
	data := writeLegacy(t, target, r.exe)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	requirePosixState(t, r, Conflict)
	if err := r.Unregister(); err == nil {
		t.Fatal("removed symbolic link to a manifest outside executable directory")
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != data {
		t.Fatalf("link target = %q, %v; want %q", got, err, data)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(targetDir, "alias")
	if err := os.Symlink(filepath.Dir(path), alias); err != nil {
		t.Fatal(err)
	}
	r.exe = filepath.Join(alias, filepath.Base(r.exe))
	if err := r.Register(); err != nil {
		t.Fatal(err)
	}
	requirePosixState(t, r, Registered)
	if err := r.Unregister(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("manifest still present or inaccessible: %v", err)
	}
}
