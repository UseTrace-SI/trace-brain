//go:build unix

package platform

// IsSharingViolation reports whether err is a Windows sharing violation;
// Unix has none.
func IsSharingViolation(error) bool { return false }
