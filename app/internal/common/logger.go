package common

import (
	"bufio"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const maxLogBytes int64 = 50 << 20
const maxRequestIDLength = 64
const logQueueSize = 4096
const logBufferSize = 64 * 1024

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func (w *statusWriter) WriteHeader(status int) {
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *statusWriter) Write(data []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(data)
}

func (w *statusWriter) Flush() {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

type logFile struct {
	path   string
	file   *os.File
	writer *bufio.Writer
	size   int64
}

func (l *logFile) close() error {
	if l.file == nil {
		return nil
	}
	flushErr := l.writer.Flush()
	closeErr := l.file.Close()
	l.file = nil
	l.writer = nil
	return errors.Join(flushErr, closeErr)
}

func (l *logFile) flush() {
	if l.writer == nil {
		return
	}
	if err := l.writer.Flush(); err != nil {
		_ = l.file.Close()
		l.file = nil
		l.writer = nil
		log.Printf("flush log file %s: %v", l.path, err)
	}
}

func (l *logFile) open() bool {
	file, err := os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		log.Printf("open log file %s: %v", l.path, err)
		return false
	}
	l.size = 0
	if info, err := file.Stat(); err == nil {
		l.size = info.Size()
	}
	l.file = file
	l.writer = bufio.NewWriterSize(file, logBufferSize)
	return true
}

func (l *logFile) write(message string) {
	if l.file == nil && !l.open() {
		return
	}
	if l.size >= maxLogBytes {
		_ = l.close()
		_ = os.Rename(l.path, l.path+".1")
		if !l.open() {
			return
		}
	}
	n, err := l.writer.WriteString(time.Now().Format("2006/01/02 15:04:05 ") + message + "\n")
	l.size += int64(n)
	if err != nil {
		_ = l.file.Close()
		l.file = nil
		l.writer = nil
		log.Printf("write log file %s: %v", l.path, err)
	}
}

type logEntryRecord struct {
	method    string
	path      string
	ip        string
	requestID string
	status    int
	duration  time.Duration
}

type requestLogger struct {
	mutex    sync.RWMutex
	request  logFile
	failed   logFile
	entries  chan logEntryRecord
	done     chan struct{}
	closeErr error
	closed   bool
}

type requestLoggerHandler struct {
	next      http.Handler
	logger    *requestLogger
	trusted   []*net.IPNet
	skipPaths []string
}

func (h *requestLoggerHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestID := strings.TrimSpace(r.Header.Get("X-Request-ID"))
	if !validRequestID(requestID) {
		requestID = newRequestID()
	}
	r.Header.Set("X-Request-ID", requestID)
	w.Header().Set("X-Request-ID", requestID)
	start := time.Now()
	writer := &statusWriter{ResponseWriter: w}

	h.next.ServeHTTP(writer, r)

	status := writer.status
	if status == 0 {
		status = http.StatusOK
	}
	if status < http.StatusBadRequest && skipLogging(r.URL.Path, h.skipPaths) {
		return
	}
	h.logger.write(logEntryRecord{
		method:    r.Method,
		path:      r.URL.Path,
		ip:        GetClientIP(r, h.trusted),
		requestID: requestID,
		status:    status,
		duration:  time.Since(start),
	})
}

func skipLogging(value string, prefixes []string) bool {
	if len(prefixes) == 0 {
		return false
	}
	cleaned := path.Clean(value)
	for _, prefix := range prefixes {
		if cleaned == prefix || strings.HasPrefix(cleaned, prefix+"/") {
			return true
		}
	}
	return false
}

func normalizeSkipPaths(values []string) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if !strings.HasPrefix(value, "/") {
			value = "/" + value
		}
		if cleaned := path.Clean(value); cleaned != "/" {
			result = append(result, cleaned)
		}
	}
	return result
}

func (h *requestLoggerHandler) Close() error {
	h.logger.mutex.Lock()
	if !h.logger.closed {
		h.logger.closed = true
		close(h.logger.entries)
	}
	h.logger.mutex.Unlock()
	<-h.logger.done
	return h.logger.closeErr
}

func CloseRequestLogger(handler http.Handler) error {
	if closer, ok := handler.(interface{ Close() error }); ok {
		return closer.Close()
	}
	return nil
}

var requestSequence uint64

func RequestLogger(next http.Handler) http.Handler {
	return RequestLoggerWithSkip(next, nil, nil)
}

func RequestLoggerTrusted(next http.Handler, trusted []*net.IPNet) http.Handler {
	return RequestLoggerWithSkip(next, trusted, nil)
}

func RequestLoggerWithSkip(next http.Handler, trusted []*net.IPNet, skipPaths []string) http.Handler {
	dir := "leoxy/log"
	if err := os.MkdirAll(dir, 0700); err != nil {
		log.Fatal(err)
	}
	logger := &requestLogger{
		request: logFile{path: filepath.Join(dir, "request.log")},
		failed:  logFile{path: filepath.Join(dir, "error.log")},
		entries: make(chan logEntryRecord, logQueueSize),
		done:    make(chan struct{}),
	}
	go logger.writeLoop()

	return &requestLoggerHandler{next: next, logger: logger, trusted: trusted, skipPaths: normalizeSkipPaths(skipPaths)}
}

func formatEntry(record logEntryRecord) string {
	entry := map[string]interface{}{
		"method":      record.method,
		"path":        record.path,
		"remote_ip":   record.ip,
		"status":      record.status,
		"status_text": http.StatusText(record.status),
		"duration_ms": record.duration.Milliseconds(),
		"request_id":  record.requestID,
		"error":       record.status >= http.StatusBadRequest,
		"message":     record.method + " " + record.path,
	}
	data, err := json.Marshal(entry)
	if err != nil {
		return record.method + " " + record.path
	}
	return string(data)
}

func (logger *requestLogger) write(record logEntryRecord) {
	logger.mutex.RLock()
	defer logger.mutex.RUnlock()
	if logger.closed {
		return
	}
	select {
	case logger.entries <- record:
	default:
	}
}

func (logger *requestLogger) writeLoop() {
	for record := range logger.entries {
		message := formatEntry(record)
		logger.request.write(message)
		if record.status >= http.StatusBadRequest {
			logger.failed.write(message)
		}
		if len(logger.entries) == 0 {
			logger.request.flush()
			logger.failed.flush()
		}
	}
	logger.closeErr = errors.Join(logger.request.close(), logger.failed.close())
	close(logger.done)
}

func validRequestID(value string) bool {
	if value == "" || len(value) > maxRequestIDLength {
		return false
	}
	for _, c := range value {
		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		digit := c >= '0' && c <= '9'
		if !letter && !digit && c != '-' && c != '_' && c != '.' {
			return false
		}
	}
	return true
}

func newRequestID() string {
	return strconv.FormatUint(atomic.AddUint64(&requestSequence, 1), 36)
}
