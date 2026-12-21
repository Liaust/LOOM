//go:build !linux && !darwin

package cloudstorage

import "fmt"

func foreignArchiveMounts() ([]string, error) {
	return nil, fmt.Errorf("whole-root mount validation is unsupported on this platform")
}

func isLocalArchiveFilesystem(string) bool { return false }
