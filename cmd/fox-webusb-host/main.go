package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/hid"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/host"
	"github.com/ALL-THE-SHIT-HUB/ATSH_Fox-WebUsb-HID/internal/usb/libusb"
)

const extensionID = "fox-webusb@all-the-shit-hub.github"

func main() {
	if len(os.Args) != 3 || !filepath.IsAbs(os.Args[1]) || os.Args[2] != extensionID {
		fail("invalid startup arguments")
	}
	backend, err := libusb.New()
	if err != nil {
		fail("USB backend initialization failed")
	}
	if err := host.Serve(os.Stdin, os.Stdout, backend, hid.New(), func() { fail("HID driver timeout") }); err != nil {
		fail("native messaging connection failed")
	}
}

func fail(kind string) {
	fmt.Fprintln(os.Stderr, kind)
	os.Exit(1)
}
