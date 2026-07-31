package vmess

import (
	"sync"
	"sync/atomic"
	"testing"
)

func TestTimedUserValidatorConcurrentGet(t *testing.T) {
	validator := &TimedUserValidator{
		userHash: make(map[[16]byte]indexTimePair),
	}

	const goroutines = 16
	start := make(chan struct{})
	var wait sync.WaitGroup
	wait.Add(goroutines)
	for i := 0; i < goroutines; i++ {
		go func() {
			defer wait.Done()
			<-start
			for j := 0; j < 100; j++ {
				_, _, _, _ = validator.Get(make([]byte, 16))
			}
		}()
	}

	close(start)
	wait.Wait()
	if atomic.LoadUint32(&validator.behaviorFused) != 1 {
		t.Fatal("validator behavior was not fused")
	}
}
