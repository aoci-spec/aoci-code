//go:build !linux

package fs

func currentPIDNamespace() string {
	return ""
}

func procReadable() bool {
	return true
}
