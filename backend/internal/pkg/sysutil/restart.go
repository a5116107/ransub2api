// Package sysutil provides system-level utilities for process management.
package sysutil

import (
	"log"
	"runtime"
)

var restartRequests = make(chan struct{}, 1)

// RestartRequests notifies the process owner to drain before returning to its supervisor.
func RestartRequests() <-chan struct{} { return restartRequests }

// RequestRestart never waits for the HTTP handler that requested shutdown.
// Keep the first notification even if the server has not started waiting yet.
func RequestRestart() {
	if runtime.GOOS != "linux" {
		log.Println("Service restart requires Linux with a restart supervisor")
		return
	}
	select {
	case restartRequests <- struct{}{}:
		log.Println("Service restart requested, draining active requests")
	default:
	}
}
