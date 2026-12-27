//go:build windows || linux || darwin

package registration

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unicode/utf8"
)

// ExtensionID is the Firefox extension allowed to launch this host.
const ExtensionID = "fox-webusb@all-the-shit-hub.github"

const (
	hostName     = "fox_webusb"
	manifestName = hostName + ".json"
	description  = "Fox WebUSB native host"
)

// State describes whether Firefox has a usable registration for this executable.
type State string

const (
	// Missing means this executable has no current-user binding. An owned,
	// unregistered manifest may already be present beside it.
	Missing State = "missing"
	// Registered means the current-user binding and manifest identify this executable.
	Registered State = "registered"
	// Conflict means another binding or an unowned file prevents a safe change.
	Conflict State = "conflict"
	// Broken means the binding lacks a manifest, the executable is missing, or
	// its registration could not be inspected.
	Broken State = "broken"
)

type manifest struct {
	Name              string   `json:"name"`
	Description       string   `json:"description"`
	Path              string   `json:"path"`
	Type              string   `json:"type"`
	AllowedExtensions []string `json:"allowed_extensions"`
}

// readManifest returns a nil FileInfo for an absent file, and never treats an
// unexpected file as ours. samePath handles platform path comparison rules.
func readManifest(dir *os.Root, exe string) (info os.FileInfo, owned bool, err error) {
	info, err = dir.Lstat(manifestName)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	const limit = 256 << 10
	if !info.Mode().IsRegular() || isReparsePoint(info) || info.Size() > limit {
		return info, false, nil
	}
	f, err := dir.OpenFile(manifestName, manifestReadFlags, 0)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	if !opened.Mode().IsRegular() || isReparsePoint(opened) || !os.SameFile(info, opened) {
		return info, false, nil
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, false, err
	}
	return info, len(data) <= limit && ownedManifest(data, exe), nil
}

func ownedManifest(data []byte, exe string) bool {
	if !utf8.Valid(data) {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return false
	}
	var m manifest
	fields := map[string]any{
		"name": &m.Name, "description": &m.Description, "path": &m.Path,
		"type": &m.Type, "allowed_extensions": &m.AllowedExtensions,
	}
	for d.More() {
		tok, err := d.Token()
		if err != nil {
			return false
		}
		key, ok := tok.(string)
		if !ok {
			return false
		}
		field, ok := fields[key]
		if !ok || d.Decode(field) != nil {
			return false // Unknown or duplicate property, or an unexpected type.
		}
		delete(fields, key)
	}
	if tok, err := d.Token(); err != nil || tok != json.Delim('}') {
		return false
	}
	if _, err := d.Token(); err != io.EOF {
		return false
	}
	return len(fields) == 0 && m.Name == hostName && m.Description == description &&
		m.Type == "stdio" && len(m.AllowedExtensions) == 1 && m.AllowedExtensions[0] == ExtensionID &&
		samePath(m.Path, exe)
}

// createManifest stages complete JSON in the executable directory and publishes
// it without replacing any existing file, including a concurrently created link.
func createManifest(dir *os.Root, exe string) (err error) {
	stage := ".fox-webusb-" + rand.Text()
	f, err := dir.OpenFile(stage, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer func() {
		if removeErr := dir.Remove(stage); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			err = errors.Join(err, removeErr)
		}
	}()
	encodeErr := json.NewEncoder(f).Encode(manifest{
		Name: hostName, Description: description, Path: exe, Type: "stdio",
		AllowedExtensions: []string{ExtensionID},
	})
	if err := errors.Join(encodeErr, f.Close()); err != nil {
		return err
	}
	return publishManifest(dir, stage)
}

func removeManifest(dir *os.Root, owned os.FileInfo) error {
	current, err := dir.Lstat(manifestName)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !current.Mode().IsRegular() || isReparsePoint(current) || !os.SameFile(current, owned) {
		return fmt.Errorf("native manifest changed: %s", filepath.Join(dir.Name(), manifestName))
	}
	return dir.Remove(manifestName)
}

func checkExecutable(dir *os.Root, exe string, allowMissing bool) (State, error) {
	info, err := dir.Lstat(filepath.Base(exe))
	if errors.Is(err, os.ErrNotExist) {
		if allowMissing {
			return "", nil
		}
		return Broken, fmt.Errorf("native host executable is missing: %s", exe)
	}
	if err != nil {
		return Broken, err
	}
	if !info.Mode().IsRegular() || isReparsePoint(info) {
		return Conflict, fmt.Errorf("native host executable is not an ordinary file: %s", exe)
	}
	return "", nil
}
