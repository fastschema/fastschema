package zaplogger

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/fastschema/fastschema/logger"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
)

type ZapLogger struct {
	*zap.Logger
	logger.LogContext

	config *logger.Config
	file   *os.File
}

// Close closes the log file. Messages that are logged later are only written to
// the console.
func (l *ZapLogger) Close() error {
	if l.file == nil {
		return nil
	}

	return l.file.Close()
}

func NewZapLogger(config *logger.Config) (_ *ZapLogger, err error) {
	zapConfig := zap.NewProductionEncoderConfig()
	// zapConfig.EncodeTime = zapcore.ISO8601TimeEncoder
	zapConfig.EncodeTime = zapcore.TimeEncoderOfLayout(time.RFC3339Nano)
	defaultLogLevel := zapcore.DebugLevel
	core := zapcore.NewNopCore()

	var logFile *os.File
	if config.LogFile != "" {
		if err := os.MkdirAll(filepath.Dir(config.LogFile), 0755); err != nil {
			return nil, err
		}

		logFile, err = os.OpenFile(config.LogFile, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0644)
		if err != nil {
			return nil, err
		}

		core = zapcore.NewCore(zapcore.NewJSONEncoder(zapConfig), zapcore.AddSync(logFile), defaultLogLevel)
	}

	if !config.DisableConsole {
		consoleEncoder := zapcore.NewConsoleEncoder(zapConfig)
		core = zapcore.NewTee(
			core,
			zapcore.NewCore(consoleEncoder, zapcore.AddSync(os.Stdout), defaultLogLevel),
		)
	}

	callerSkip := 1
	if config.CallerSkip > 0 {
		callerSkip = config.CallerSkip
	}

	zapLogger := zap.New(
		core,
		zap.AddCaller(),
		zap.AddCallerSkip(callerSkip),
		zap.AddStacktrace(zapcore.ErrorLevel),
	)

	defer func() {
		// Currently, there always an error when calling Sync()
		// sync /dev/stdout: invalid argument
		// Skip this error for now
		e := zapLogger.Sync()
		if e != nil {
			// check if the error is related to /dev/stdout
			errStr := e.Error()
			if strings.Contains(errStr, "sync /dev/stdout: invalid argument") ||
				strings.Contains(errStr, "sync /dev/stdout: The handle is invalid") ||
				strings.Contains(errStr, "sync /dev/stdout: inappropriate ioctl for device") {
				return
			}

			err = e
		}
	}()

	return &ZapLogger{
		Logger:     zapLogger,
		LogContext: logger.LogContext{},
		config:     config,
		file:       logFile,
	}, nil
}

func (l *ZapLogger) WithContext(context logger.LogContext, callerSkips ...int) logger.Logger {
	callerSkips = append(callerSkips, 0)
	return &ZapLogger{
		Logger:     l.WithOptions(zap.AddCallerSkip(callerSkips[0])),
		LogContext: context,
		config:     l.config,
		file:       l.file,
	}
}

func (l *ZapLogger) Debug(params ...any) {
	msg, contexts := l.getLogContext(params...)
	l.Logger.Debug(msg, getZapFields(contexts...)...)
}

func (l *ZapLogger) Info(params ...any) {
	msg, contexts := l.getLogContext(params...)
	l.Logger.Info(msg, getZapFields(contexts...)...)
}

func (l *ZapLogger) Infof(msg string, params ...any) {
	msg = fmt.Sprintf(msg, params...)
	l.Info(msg)
}

func (l *ZapLogger) Warn(params ...any) {
	msg, contexts := l.getLogContext(params...)
	l.Logger.Warn(msg, getZapFields(contexts...)...)
}

func (l *ZapLogger) Error(params ...any) {
	msg, contexts := l.getLogContext(params...)
	l.Logger.Error(msg, getZapFields(contexts...)...)
}

func (l *ZapLogger) Errorf(msg string, params ...any) {
	l.Error(fmt.Errorf(msg, params...))
}

func (l *ZapLogger) DPanic(params ...any) {
	msg, contexts := l.getLogContext(params...)
	l.Logger.DPanic(msg, getZapFields(contexts...)...)
}

func (l *ZapLogger) Panic(params ...any) {
	msg, contexts := l.getLogContext(params...)
	l.Logger.Panic(msg, getZapFields(contexts...)...)
}

func (l *ZapLogger) Fatal(params ...any) {
	msg, contexts := l.getLogContext(params...)
	l.Logger.Fatal(msg, getZapFields(contexts...)...)
}

func getZapFields(contexts ...logger.LogContext) []zapcore.Field {
	var contextFields []zapcore.Field
	for _, context := range contexts {
		for key, val := range context {
			keyIndex := key
			contextFields = append(contextFields, zap.Any(keyIndex, val))
		}
	}
	return contextFields
}
