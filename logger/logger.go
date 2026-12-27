package logger

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

type LogContext = map[string]any

type Config struct {
	Development    bool   `json:"development"`
	LogFile        string `json:"log_file"`
	CallerSkip     int    `json:"caller_skip"`
	DisableConsole bool   `json:"disable_console"`
	Level          string `json:"level"`       // debug (default), info, warn or error
	MaxSize        int    `json:"max_size"`    // MB after which a new file is started (default 100), -1: no limit
	MaxBackups     int    `json:"max_backups"` // old files to keep (default 10), -1: all
}

func (c *Config) Clone() *Config {
	return &Config{
		Development:    c.Development,
		LogFile:        c.LogFile,
		CallerSkip:     c.CallerSkip,
		DisableConsole: c.DisableConsole,
		Level:          c.Level,
		MaxSize:        c.MaxSize,
		MaxBackups:     c.MaxBackups,
	}
}

type Logger interface {
	Info(...any)
	Infof(string, ...any)
	Error(...any)
	Errorf(string, ...any)
	Debug(...any)
	Fatal(...any)
	Warn(...any)
	Panic(...any)
	DPanic(...any)
	WithContext(context LogContext, callerSkips ...int) Logger
}

type MockLoggerMessage struct {
	Type   string `json:"type"`
	Params []any  `json:"params"`
}

func (m MockLoggerMessage) String() string {
	return fmt.Sprintf("%s: %v", m.Type, m.Params)
}

type MockLogger struct {
	mu       sync.RWMutex
	Silence  bool
	Messages []*MockLoggerMessage
}

func CreateMockLogger(silences ...bool) *MockLogger {
	silences = append(silences, false)
	mockLogger := &MockLogger{
		Silence: silences[0],
	}

	return mockLogger
}

func (l *MockLogger) WithContext(context LogContext, callerSkips ...int) Logger {
	return l
}

func (l *MockLogger) Last() MockLoggerMessage {
	l.mu.RLock()
	defer l.mu.RUnlock()

	if len(l.Messages) == 0 {
		return MockLoggerMessage{}
	}
	return *l.Messages[len(l.Messages)-1]
}

// All returns the messages until now. Unlike the field, it can be used while others log.
func (l *MockLogger) All() []*MockLoggerMessage {
	l.mu.RLock()
	defer l.mu.RUnlock()

	return slices.Clone(l.Messages)
}

func (l *MockLogger) Info(params ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.Silence {
		printLog("info", params...)
	}
	l.Messages = append(l.Messages, &MockLoggerMessage{Type: "Info", Params: params})
}

func (l *MockLogger) Infof(msg string, params ...any) {
	msg = fmt.Sprintf(msg, params...)
	l.Info(msg)
}

func (l *MockLogger) Debug(params ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.Silence {
		printLog("debug", params...)
	}
	l.Messages = append(l.Messages, &MockLoggerMessage{Type: "Debug", Params: params})
}

func (l *MockLogger) Warn(params ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.Silence {
		printLog("warn", params...)
	}
	l.Messages = append(l.Messages, &MockLoggerMessage{Type: "Warn", Params: params})
}

func (l *MockLogger) Error(params ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.Silence {
		printLog("error", params...)
	}
	l.Messages = append(l.Messages, &MockLoggerMessage{Type: "Error", Params: params})
}

func (l *MockLogger) Errorf(msg string, params ...any) {
	msg = fmt.Sprintf(msg, params...)
	l.Error(msg)
}

func (l *MockLogger) DPanic(params ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.Silence {
		printLog("dpanic", params...)
	}
	l.Messages = append(l.Messages, &MockLoggerMessage{Type: "DPanic", Params: params})
}

func (l *MockLogger) Panic(params ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.Silence {
		printLog("panic", params...)
	}
	l.Messages = append(l.Messages, &MockLoggerMessage{Type: "Panic", Params: params})
}

func (l *MockLogger) Fatal(params ...any) {
	l.mu.Lock()
	defer l.mu.Unlock()

	if !l.Silence {
		printLog("fatal", params...)
	}
	l.Messages = append(l.Messages, &MockLoggerMessage{Type: "Fatal", Params: params})
}

func printLog(level string, a ...any) {
	timeStr := time.Now().Format(time.RFC3339Nano)
	a = append([]any{"[" + level + "]", timeStr}, a...)
	fmt.Println(a...)
}
