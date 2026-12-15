package main

import "time"

// Deciding whether the process a watcher follows has ended.
//
// OpenProcess can fail for a process that is still running (for example access denied), so a failed
// open is not proof that it ended. Only a pid that is not a running SeshSwap any more counts as
// ended (Windows reports ERROR_INVALID_PARAMETER for a pid that is not running). Otherwise the
// answer is unknown and the watcher looks again later.

type parentState int

const (
	parentAlive parentState = iota
	parentEnded
	parentUnknown
)

// parentAfterOpenFailed classifies the parent after OpenProcess failed. isSeshSwap says whether the
// pid is a running seshswap process (checked separately). gone says the error means no such process.
func parentAfterOpenFailed(isSeshSwap, gone bool) parentState {
	if isSeshSwap {
		return parentAlive
	}
	if gone {
		return parentEnded
	}
	return parentUnknown
}

// waitParentEnd calls wait(pid), which waits on the process and reports whether it could open it and
// the error's meaning when it could not. It returns when the parent has ended. While the answer is
// unknown it tries again every retry, so it never reports an end it did not confirm. note is called
// once, the first time the answer is unknown.
func waitParentEnd(pid int, wait func(pid int) (opened bool, gone bool), isSeshSwap func(pid int) bool, retry time.Duration, note func()) {
	noted := false
	for {
		opened, gone := wait(pid)
		if opened {
			return // wait blocked until the process ended
		}
		if parentAfterOpenFailed(isSeshSwap(pid), gone) == parentEnded {
			return
		}
		if !noted && note != nil {
			note()
			noted = true
		}
		time.Sleep(retry)
	}
}
