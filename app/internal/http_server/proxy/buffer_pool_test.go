package proxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
)

func TestBufferPoolReusesBuffers(t *testing.T) {
	pool := newBufferPool(2)
	first := pool.Get()
	if len(first) != bufferSize {
		t.Fatalf("len = %d, want %d", len(first), bufferSize)
	}
	pool.Put(first)
	second := pool.Get()
	if &first[0] != &second[0] {
		t.Fatal("buffer was not reused")
	}
}

func TestBufferPoolIgnoresForeignBuffers(t *testing.T) {
	pool := newBufferPool(2)
	pool.Put(make([]byte, 10))
	if got := len(pool.buffers); got != 0 {
		t.Fatalf("pooled %d foreign buffers, want 0", got)
	}
}

func TestBufferPoolDropsWhenFull(t *testing.T) {
	pool := newBufferPool(1)
	pool.Put(make([]byte, bufferSize))
	pool.Put(make([]byte, bufferSize))
	if got := len(pool.buffers); got != 1 {
		t.Fatalf("pooled %d buffers, want 1", got)
	}
}

func TestBufferPoolConcurrentUse(t *testing.T) {
	pool := newBufferPool(8)
	var wait sync.WaitGroup
	for i := 0; i < 32; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for j := 0; j < 1000; j++ {
				buffer := pool.Get()
				if len(buffer) != bufferSize {
					t.Errorf("len = %d, want %d", len(buffer), bufferSize)
					return
				}
				pool.Put(buffer)
			}
		}()
	}
	wait.Wait()
}

func TestNewLoadBalancedProxyUsesSharedBufferPool(t *testing.T) {
	proxy := NewLoadBalancedProxy([]*url.URL{{Scheme: "http", Host: "one"}}, false)
	if proxy.BufferPool != sharedBufferPool {
		t.Fatal("proxy does not use the shared buffer pool")
	}
}

func TestProxyCopiesLargeBodyThroughPool(t *testing.T) {
	payload := make([]byte, 5*bufferSize+123)
	for i := range payload {
		payload[i] = byte(i % 251)
	}
	proxy := NewLoadBalancedProxy([]*url.URL{{Scheme: "http", Host: "upstream"}}, false)
	proxy.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode:    http.StatusOK,
			Header:        make(http.Header),
			ContentLength: int64(len(payload)),
			Body:          io.NopCloser(bytes.NewReader(payload)),
		}, nil
	})

	var wait sync.WaitGroup
	for i := 0; i < 16; i++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			for j := 0; j < 20; j++ {
				response := httptest.NewRecorder()
				proxy.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))
				if !bytes.Equal(response.Body.Bytes(), payload) {
					t.Error("proxied body differs from upstream body")
					return
				}
			}
		}()
	}
	wait.Wait()
}

func TestPickTargetDoesNotAllocate(t *testing.T) {
	targets := []*url.URL{
		{Scheme: "http", Host: "one"},
		{Scheme: "http", Host: "two"},
		{Scheme: "http", Host: "three"},
	}
	health := newTargetHealth()
	health.markDown(targetKey(targets[1]))
	var next uint64
	allocs := testing.AllocsPerRun(1000, func() {
		pickTarget(targets, &next, health)
	})
	if allocs != 0 {
		t.Fatalf("allocs = %v, want 0", allocs)
	}
}

type discardWriter struct {
	header http.Header
}

func (w *discardWriter) Header() http.Header         { return w.header }
func (w *discardWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *discardWriter) WriteHeader(int)             {}

func BenchmarkProxyResponse(b *testing.B) {
	for _, size := range []int{0, 1 << 10, 32 << 10, 1 << 20} {
		payload := make([]byte, size)
		for _, pooled := range []bool{false, true} {
			b.Run(fmt.Sprintf("size=%d/pool=%t", size, pooled), func(b *testing.B) {
				proxy := NewLoadBalancedProxy([]*url.URL{{Scheme: "http", Host: "upstream"}}, false)
				proxy.Transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
					return &http.Response{
						StatusCode:    http.StatusOK,
						Header:        make(http.Header),
						ContentLength: int64(size),
						Body:          io.NopCloser(bytes.NewReader(payload)),
					}, nil
				})
				if !pooled {
					proxy.BufferPool = nil
				}
				request := httptest.NewRequest(http.MethodGet, "/", nil)
				b.ReportAllocs()
				b.SetBytes(int64(size))
				b.ResetTimer()
				b.RunParallel(func(pb *testing.PB) {
					writer := &discardWriter{header: make(http.Header)}
					for pb.Next() {
						clear(writer.header)
						proxy.ServeHTTP(writer, request)
					}
				})
			})
		}
	}
}
