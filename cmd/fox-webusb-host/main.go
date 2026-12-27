package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/desktop"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/hid"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/host"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/registration"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb/libusb"
)

func main() {
	exe, err := os.Executable()
	if err != nil {
		fail(err.Error())
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		fail(err.Error())
	}
	switch {
	case len(os.Args) == 1:
		if err := desktop.Run(exe); err != nil {
			fail(err.Error())
		}
	case len(os.Args) == 3 && filepath.IsAbs(os.Args[1]) && os.Args[2] == registration.ExtensionID:
		if err := runNative(filepath.Dir(exe)); err != nil {
			fail(err.Error())
		}
	default:
		fail("invalid startup arguments")
	}
}

func runNative(dir string) error {
	backend, err := libusb.New()
	if err != nil {
		return fmt.Errorf("USB backend initialization failed: %w", err)
	}
	journal := openJournal(dir)
	var observer host.Observer
	if journal != nil {
		observer = journal
		defer journal.close()
	}
	return host.Serve(os.Stdin, os.Stdout, backend, hid.New(), func() { fail("HID driver timeout") }, observer)
}

func fail(kind string) {
	fmt.Fprintln(os.Stderr, kind)
	os.Exit(1)
}
