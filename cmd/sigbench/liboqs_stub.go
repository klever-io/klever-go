//go:build !liboqs || !cgo

package main

func liboqsAvailable() bool { return false }

func liboqsInfo() string { return "not built in (build with -tags liboqs and cgo)" }

func cgoNoop() {}

func liboqsSchemes() []scheme { return nil }

func liboqsCrossChecks([]byte) []crossCheck { return nil }
