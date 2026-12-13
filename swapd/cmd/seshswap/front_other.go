//go:build !windows

package main

// runFront: only Windows splits the window from the wallet.
func runFront(dir string) (int, bool) { return 0, false }

func watchParent(pid int, onExit func()) {}
