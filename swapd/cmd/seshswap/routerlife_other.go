//go:build !windows

package main

const routerWatchArg = "router-watch"

// startRouterLife: on Linux the wallet runs its own bundled router and stops it on quit.
func startRouterLife(cfg *config, dir string) func() { return func() {} }

func routerWatchMain(args []string) int { return 2 }
