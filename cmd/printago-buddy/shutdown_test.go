package main

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

func TestShutdownBoundsDrain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var workers sync.WaitGroup
		workers.Go(func() { time.Sleep(2 * time.Minute) })
		start := time.Now()
		if drainWorkers(&workers, context.Background()) || time.Since(start) != time.Minute {
			t.Fatal("expected one minute drain limit")
		}
		workers.Wait()
		stopped, cancel := context.WithCancel(t.Context())
		cancel()
		if !drainWorkers(&workers, stopped) {
			t.Fatal("finished workers timed out")
		}
	})
}
