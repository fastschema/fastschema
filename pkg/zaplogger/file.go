package zaplogger

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/fastschema/fastschema/logger"
	"gopkg.in/natefinch/lumberjack.v2"
)

const (
	defaultMaxSize    = 100 // MB
	defaultMaxBackups = 10
)

// logFile discards messages that are logged after it is closed.
type logFile struct {
	mu     sync.Mutex
	writer io.WriteCloser
	closed bool
}

func openLogFile(config *logger.Config) (*logFile, error) {
	if err := os.MkdirAll(filepath.Dir(config.LogFile), 0755); err != nil {
		return nil, err
	}

	file, err := os.OpenFile(config.LogFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}

	// Devices and pipes, such as /dev/stderr, must not be renamed.
	info, err := file.Stat()
	if err != nil {
		return nil, errors.Join(err, file.Close())
	}
	if !info.Mode().IsRegular() || config.MaxSize < 0 {
		return &logFile{writer: file}, nil
	}

	if err := file.Close(); err != nil {
		return nil, err
	}

	rotated := &lumberjack.Logger{
		Filename:   config.LogFile,
		MaxSize:    config.MaxSize,
		MaxBackups: config.MaxBackups,
		LocalTime:  true,
	}
	if rotated.MaxSize == 0 {
		rotated.MaxSize = defaultMaxSize
	}
	if rotated.MaxBackups == 0 {
		rotated.MaxBackups = defaultMaxBackups
	} else if rotated.MaxBackups < 0 {
		rotated.MaxBackups = 0 // keep all
	}

	return &logFile{writer: rotated}, nil
}

func (f *logFile) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.closed {
		return len(p), nil
	}

	return f.writer.Write(p)
}

func (f *logFile) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.closed {
		return nil
	}
	f.closed = true

	return f.writer.Close()
}
