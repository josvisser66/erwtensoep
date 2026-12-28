//go:build !linux && !darwin

package storage

import "errors"

func systemIDs() (string, string)      { return "", "" }
func processStart(int) (string, error) { return "", errors.ErrUnsupported }
