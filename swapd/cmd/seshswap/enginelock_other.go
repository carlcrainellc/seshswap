//go:build !windows

package main

func lockEngine(dir string) (busy bool, err error) { return false, nil }

func registerEngine()   {}
func unregisterEngine() {}
