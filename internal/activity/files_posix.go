//go:build linux || darwin

package activity

import "os"

func isReparsePoint(os.FileInfo) bool { return false }
