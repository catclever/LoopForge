//go:build !unix

package repo

import "os"

func storageRegularFile(info os.FileInfo) bool { return info.Mode().IsRegular() }
