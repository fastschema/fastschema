package utils

import (
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func BenchmarkIsValidEmail(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if !IsValidEmail("someone@site.local") {
			b.Fatal("email is not valid")
		}
	}
}

// BenchmarkCheckHashParallel measures the memory that 8 logins at once need.
func BenchmarkCheckHashParallel(b *testing.B) {
	hash, err := GenerateHash("password")
	if err != nil {
		b.Fatal(err)
	}

	var peak atomic.Uint64
	done := make(chan struct{})
	var sampler sync.WaitGroup
	sampler.Add(1)
	go func() {
		defer sampler.Done()
		var stats runtime.MemStats
		for {
			select {
			case <-done:
				return
			case <-time.After(5 * time.Millisecond):
				runtime.ReadMemStats(&stats)
				peak.Store(max(peak.Load(), stats.HeapInuse))
			}
		}
	}()

	for b.Loop() {
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if CheckHash("password", hash) != nil {
					b.Error("wrong result")
				}
			}()
		}
		wg.Wait()
	}
	close(done)
	sampler.Wait()
	b.ReportMetric(float64(peak.Load())/(1<<20), "peak-MB")
}
