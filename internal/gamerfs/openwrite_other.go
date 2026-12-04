//go:build !unix

package gamerfs

import "os"

func openWriteAt(string, []string, os.FileMode, mkdirSpec, bool) (*os.File, error) {
	return nil, errUnsupported
}
