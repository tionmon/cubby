//go:build !linux

package httpapi

func readProcessRSSBytes() uint64 { return 0 }
