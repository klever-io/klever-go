package logging

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const logsDirectory = "logs"

func TestNewFileLogging_ShouldWork(t *testing.T) {
	t.Parallel()

	dir, _ := os.MkdirTemp("", "file_logging")
	defer func() {
		err := os.RemoveAll(dir)
		log.LogIfError(err)
	}()

	fl, err := NewFileLogging(dir, logsDirectory, "klever-go")

	assert.False(t, check.IfNil(fl))
	assert.Nil(t, err)
}

func TestNewFileLogging_CloseShouldStopCreatingLogFiles(t *testing.T) {
	t.Parallel()

	dir, _ := os.MkdirTemp("", "file_logging")
	defer func() {
		err := os.RemoveAll(dir)
		log.LogIfError(err)
	}()

	fl, _ := NewFileLogging(dir, logsDirectory, "klever-go")
	_ = fl.ChangeFileLifeSpan(time.Second)
	time.Sleep(time.Second*3 + time.Millisecond*200)

	err := fl.Close()
	assert.Nil(t, err)

	//wait to see if the generating go routine really stopped
	time.Sleep(time.Second * 2)

	dirToSearchFiles := filepath.Join(dir, logsDirectory)
	files, _ := os.ReadDir(dirToSearchFiles)

	assert.Equal(t, 4, len(files))
}

func TestNewFileLogging_CloseCallTwiceShouldWork(t *testing.T) {
	t.Parallel()

	dir, _ := os.MkdirTemp("", "file_logging")
	defer func() {
		err := os.RemoveAll(dir)
		log.LogIfError(err)
	}()

	fl, _ := NewFileLogging(dir, logsDirectory, "klever-go")

	err := fl.Close()
	assert.Nil(t, err)

	err = fl.Close()
	assert.Nil(t, err)
}

func TestFileLogging_ChangeFileLifeSpanInvalidValueShouldErr(t *testing.T) {
	t.Parallel()

	dir, _ := os.MkdirTemp("", "file_logging")
	defer func() {
		err := os.RemoveAll(dir)
		log.LogIfError(err)
	}()

	fl, _ := NewFileLogging(dir, logsDirectory, "klever-go")
	err := fl.ChangeFileLifeSpan(time.Millisecond)

	assert.True(t, errors.Is(err, common.ErrInvalidLogFileMinLifeSpan))
}

func TestFileLogging_ChangeFileLifeSpanAfterCloseShouldErr(t *testing.T) {
	t.Parallel()

	dir, _ := os.MkdirTemp("", "file_logging")
	defer func() {
		err := os.RemoveAll(dir)
		log.LogIfError(err)
	}()

	fl, _ := NewFileLogging(dir, logsDirectory, "klever-go")
	err := fl.ChangeFileLifeSpan(time.Second)
	assert.Nil(t, err)

	_ = fl.Close()

	err = fl.ChangeFileLifeSpan(time.Second)
	assert.True(t, errors.Is(err, common.ErrFileLoggingProcessIsClosed))
}

func createOldLogFiles(t *testing.T, logsDir string, prefix string, numFiles int) []string {
	t.Helper()

	err := os.MkdirAll(logsDir, os.ModePerm)
	require.Nil(t, err)

	names := make([]string, 0, numFiles)
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := 0; i < numFiles; i++ {
		name := prefix + "-" + start.Add(time.Duration(i)*time.Hour).Format(backupTimeFormat) + ".log"
		err = os.WriteFile(filepath.Join(logsDir, name), []byte("log"), 0600)
		require.Nil(t, err)
		names = append(names, name)
	}

	return names
}

func TestFileLogging_CheckAndRemoveShouldKeepLessThanMaxBackups(t *testing.T) {
	t.Parallel()

	t.Run("as many files as max backups", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		names := createOldLogFiles(t, filepath.Join(dir, logsDirectory), "klever-go", 10)
		fl := &fileLogging{
			workingDir:      dir,
			defaultLogsPath: logsDirectory,
			logFilePrefix:   "klever-go",
			MaxBackups:      10,
		}

		err := fl.checkAndRemove(fl.MaxBackups - 1)
		assert.Nil(t, err)

		files, _ := fl.oldLogFiles()
		assert.Equal(t, 9, len(files))
		_, err = os.Stat(filepath.Join(dir, logsDirectory, names[0]))
		assert.True(t, os.IsNotExist(err), "oldest file should have been removed")
	})
	t.Run("more files than max backups", func(t *testing.T) {
		t.Parallel()

		dir := t.TempDir()
		names := createOldLogFiles(t, filepath.Join(dir, logsDirectory), "klever-go", 10)
		fl := &fileLogging{
			workingDir:      dir,
			defaultLogsPath: logsDirectory,
			logFilePrefix:   "klever-go",
			MaxBackups:      5,
		}

		err := fl.checkAndRemove(fl.MaxBackups - 1)
		assert.Nil(t, err)

		files, _ := fl.oldLogFiles()
		assert.Equal(t, 4, len(files))
		for _, name := range names[6:] {
			_, err = os.Stat(filepath.Join(dir, logsDirectory, name))
			assert.Nil(t, err, "newest files should be kept")
		}
	})
}

func TestFileLogging_StartupShouldPruneWithConfiguredMaxBackups(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name       string
		onDisk     int
		maxBackups int
		expected   int
	}{
		{name: "limit above the default keeps the startup default", onDisk: 30, maxBackups: 100, expected: defaultMaxBackups},
		{name: "limit below the default prunes down to it", onDisk: 30, maxBackups: 5, expected: 5},
		{name: "non-positive limit keeps the startup default", onDisk: 30, maxBackups: 0, expected: defaultMaxBackups},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			createOldLogFiles(t, filepath.Join(dir, logsDirectory), "klever-go", tc.onDisk)

			fl, err := NewFileLogging(dir, logsDirectory, "klever-go")
			require.Nil(t, err)
			defer func() {
				_ = fl.Close()
			}()

			err = fl.SetFileRotation(time.Hour, time.Minute, tc.maxBackups, defaultFileSize)
			require.Nil(t, err)

			files, err := fl.oldLogFiles()
			require.Nil(t, err)
			require.Equal(t, tc.expected, len(files))
		})
	}
}

func TestNewFileLogging_RestartLoopShouldNotGrowPastDefaultMaxBackups(t *testing.T) {
	t.Parallel()

	// a node that fails before SetFileRotation (bad config) restarts over and over
	dir := t.TempDir()
	createOldLogFiles(t, filepath.Join(dir, logsDirectory), "klever-go", 30)

	fl, err := NewFileLogging(dir, logsDirectory, "klever-go")
	require.Nil(t, err)
	_ = fl.Close()

	files, err := fl.oldLogFiles()
	require.Nil(t, err)
	require.Equal(t, defaultMaxBackups, len(files))
}

func TestFileLogging_CheckAndRemoveShouldNeverRemoveTheCurrentFile(t *testing.T) {
	t.Parallel()

	// files from a previous run named in the future (clock went back: TZ change, DST, NTP step)
	// sort newer than the file the node is writing to now
	dir := t.TempDir()
	logsDir := filepath.Join(dir, logsDirectory)
	err := os.MkdirAll(logsDir, os.ModePerm)
	require.Nil(t, err)
	start := time.Now().Add(48 * time.Hour)
	for i := 0; i < 8; i++ {
		name := "klever-go-" + start.Add(time.Duration(i)*time.Hour).Format(backupTimeFormat) + ".log"
		err = os.WriteFile(filepath.Join(logsDir, name), []byte("log"), 0600)
		require.Nil(t, err)
	}

	fl, err := NewFileLogging(dir, logsDirectory, "klever-go")
	require.Nil(t, err)
	defer func() {
		_ = fl.Close()
	}()

	err = fl.SetFileRotation(time.Hour, time.Minute, 5, defaultFileSize)
	require.Nil(t, err)

	_, err = os.Stat(fl.currentFile.Name())
	require.Nil(t, err, "the file being written must not be removed")
	files, err := fl.oldLogFiles()
	require.Nil(t, err)
	require.Equal(t, 5, len(files))
}
