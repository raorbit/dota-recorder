package setup

import (
	"golang.org/x/sys/windows/registry"
)

// Registry reads one string value from the Windows registry. A missing key or value is
// registry.ErrNotExist.
type Registry interface {
	StringValue(root registry.Key, path, name string) (string, error)
}

// WindowsRegistry is the real registry.
type WindowsRegistry struct{}

// StringValue reads a REG_SZ value without expanding it.
func (WindowsRegistry) StringValue(root registry.Key, path, name string) (string, error) {
	key, err := registry.OpenKey(root, path, registry.QUERY_VALUE)
	if err != nil {
		return "", err
	}
	defer key.Close()
	value, _, err := key.GetStringValue(name)
	return value, err
}
