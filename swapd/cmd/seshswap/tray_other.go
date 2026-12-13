//go:build !windows

package main

// enterBackground: on Linux, quitting always stops the wallet and its router.
func enterBackground(n int, dir string, afterDetach func()) bool { return false }

func leaveBackground() {}

func detachConsole(afterDetach func()) {}
