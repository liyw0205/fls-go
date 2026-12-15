//go:build !windows

package main

import "io"

func windowsServiceMode() bool { return false }

func runWindowsService([]string, io.Writer) int { return 4 }
