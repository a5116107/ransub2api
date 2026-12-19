package sysutil

import (
	"sync"
	"testing"
	"time"
)

func TestRestartRequestsCoalesceBeforeServerWaits(t *testing.T) {
	done := make(chan struct{})
	go func() {
		var callers sync.WaitGroup
		for range 32 {
			callers.Go(RequestRestart)
		}
		callers.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("restart blocked waiting for server")
	}
	select {
	case <-RestartRequests():
	default:
		t.Fatal("early restart was lost")
	}
	select {
	case <-RestartRequests():
		t.Fatal("duplicate restart queued")
	default:
	}
}
