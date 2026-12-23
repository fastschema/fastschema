package zaplogger

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fastschema/fastschema/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLogFileIsRotated(t *testing.T) {
	dir := t.TempDir()
	config := &logger.Config{LogFile: filepath.Join(dir, "app.log"), DisableConsole: true, MaxSize: 1}
	log, err := NewZapLogger(config)
	require.NoError(t, err)

	message := strings.Repeat("x", 300*1024)
	for range 8 {
		log.Info(message)
	}
	require.NoError(t, log.Close())
	log.Info("after close")
	require.NoError(t, log.Close())

	files, err := filepath.Glob(filepath.Join(dir, "*.log"))
	require.NoError(t, err)
	assert.Greater(t, len(files), 1)
	for _, file := range files {
		info, err := os.Stat(file)
		require.NoError(t, err)
		assert.LessOrEqual(t, info.Size(), int64(1024*1024), file)
	}
}

func TestLogFileWithoutLimit(t *testing.T) {
	for _, config := range []*logger.Config{
		{LogFile: filepath.Join(t.TempDir(), "app.log"), MaxSize: -1},
		{LogFile: os.DevNull}, // never renamed
	} {
		file, err := openLogFile(config)
		require.NoError(t, err)
		assert.IsType(t, &os.File{}, file.writer)
		require.NoError(t, file.Close())
	}
}

func TestLogLevel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	log, err := NewZapLogger(&logger.Config{LogFile: path, DisableConsole: true, Level: "WARN"})
	require.NoError(t, err)
	log.Debug("a debug message")
	log.Info("an info message")
	log.Warn("a warning")
	require.NoError(t, log.Close())

	content, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.NotContains(t, string(content), "message")
	assert.Contains(t, string(content), "a warning")

	_, err = NewZapLogger(&logger.Config{Level: "loud"})
	assert.ErrorContains(t, err, "loud")
}
