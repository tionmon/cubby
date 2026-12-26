//go:build !linux

package config

// WarnNetworkFS is a no-op on non-Linux platforms.
func WarnNetworkFS(string) string { return "" }
