package proxy

const (
	bufferSize     = 32 * 1024
	bufferPoolSize = 256
)

type bufferPool struct {
	buffers chan []byte
}

func newBufferPool(size int) *bufferPool {
	return &bufferPool{buffers: make(chan []byte, size)}
}

func (p *bufferPool) Get() []byte {
	select {
	case buffer := <-p.buffers:
		return buffer
	default:
		return make([]byte, bufferSize)
	}
}

func (p *bufferPool) Put(buffer []byte) {
	if cap(buffer) != bufferSize {
		return
	}
	select {
	case p.buffers <- buffer[:bufferSize]:
	default:
	}
}

var sharedBufferPool = newBufferPool(bufferPoolSize)
