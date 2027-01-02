//go:build windows

package files

import "os"

// umask: Windows has none, the rights of a new file come from its folder.
var umask os.FileMode
