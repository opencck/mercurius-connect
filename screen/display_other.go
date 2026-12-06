//go:build !windows && !linux

package screen

// Open: macOS and other systems have no display here — a signed app and repeated system consents would be needed.
func Open() (Display, error) {
	return nil, ErrUnavailable
}
