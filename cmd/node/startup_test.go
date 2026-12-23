package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	processSync "github.com/klever-io/klever-go/core/process/sync"
	"github.com/klever-io/klever-go/data/endProcess"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli"
)

// newStartupContext builds a cli context with the startup flags under test
// registered and the given command line parsed, the way the node sees them.
func newStartupContext(t *testing.T, args ...string) *cli.Context {
	t.Helper()

	set := flag.NewFlagSet("node", flag.ContinueOnError)
	keepOldEpochsData.Apply(set)
	startInEpoch.Apply(set)
	startInEpochCheckpoint.Apply(set)
	require.NoError(t, set.Parse(args))

	return cli.NewContext(nil, set, nil)
}

func TestApplyStoragePruningFlags_KeepOldEpochsDataTurnsCleaningOff(t *testing.T) {
	t.Parallel()

	cfg := config.Config{StoragePruning: config.StoragePruningConfig{CleanOldEpochsData: true}}
	ctx := newStartupContext(t, "--keep-old-epochs-data")

	applyStoragePruningFlags(ctx, &cfg, logger.GetOrCreate("test"))

	require.False(t, cfg.StoragePruning.CleanOldEpochsData)
}

func TestApplyStoragePruningFlags_WithoutTheFlagKeepsTheConfig(t *testing.T) {
	t.Parallel()

	for _, cleanOldEpochsData := range []bool{true, false} {
		cfg := config.Config{StoragePruning: config.StoragePruningConfig{CleanOldEpochsData: cleanOldEpochsData}}
		ctx := newStartupContext(t)

		applyStoragePruningFlags(ctx, &cfg, logger.GetOrCreate("test"))

		require.Equal(t, cleanOldEpochsData, cfg.StoragePruning.CleanOldEpochsData)
	}
}

func TestApplyStoragePruningFlags_ExplicitFalseNeverTurnsCleaningOn(t *testing.T) {
	t.Parallel()

	cfg := config.Config{StoragePruning: config.StoragePruningConfig{CleanOldEpochsData: false}}
	ctx := newStartupContext(t, "--keep-old-epochs-data=false")

	applyStoragePruningFlags(ctx, &cfg, logger.GetOrCreate("test"))

	require.False(t, cfg.StoragePruning.CleanOldEpochsData)
}

func TestParseEpochStartCheckpoint(t *testing.T) {
	t.Parallel()

	hash := strings.Repeat("ab", 32)
	prevHash := strings.Repeat("cd", 32)

	checkpoint, err := parseEpochStartCheckpoint("12:"+hash+":"+prevHash, 32)
	require.NoError(t, err)
	require.Equal(t, uint32(12), checkpoint.Epoch)
	require.Equal(t, hash, hex.EncodeToString(checkpoint.Hash))
	require.Equal(t, prevHash, hex.EncodeToString(checkpoint.PrevHash))

	for _, value := range []string{
		"12:" + hash,
		"12:" + hash + ":" + prevHash + ":" + hash,
		"x:" + hash + ":" + prevHash,
		"4294967296:" + hash + ":" + prevHash,
		"12:" + hash[2:] + ":" + prevHash,
		"12:" + hash + ":zz" + prevHash[2:],
	} {
		_, err = parseEpochStartCheckpoint(value, 32)
		require.ErrorIs(t, err, common.ErrInvalidEpochStartCheckpoint, value)
	}
}

func testCheckpointValue() string {
	return "3:" + strings.Repeat("ab", 32) + ":" + strings.Repeat("cd", 32)
}

func TestApplyStartInEpochFlag_WithoutTheFlagKeepsTheConfig(t *testing.T) {
	t.Parallel()

	for _, fromConfig := range []bool{true, false} {
		cfg := config.Config{StartInEpoch: fromConfig}

		applyStartInEpochFlag(newStartupContext(t), &cfg, logger.GetOrCreate("test"))

		require.Equal(t, fromConfig, cfg.StartInEpoch)
	}
}

func TestApplyStartInEpochFlag_PassedFlagOverridesTheConfig(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		arg        string
		fromConfig bool
		want       bool
	}{
		{arg: "--start-in-epoch", fromConfig: false, want: true},
		{arg: "--start-in-epoch=true", fromConfig: false, want: true},
		{arg: "--start-in-epoch=false", fromConfig: true, want: false},
	} {
		cfg := config.Config{StartInEpoch: tc.fromConfig}

		applyStartInEpochFlag(newStartupContext(t, tc.arg), &cfg, logger.GetOrCreate("test"))

		require.Equal(t, tc.want, cfg.StartInEpoch, tc.arg)
	}
}

func TestApplyStartInEpochFlag_CheckpointImpliesStartInEpoch(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{
		{"--start-in-epoch-checkpoint", testCheckpointValue()},
		{"--start-in-epoch=false", "--start-in-epoch-checkpoint", testCheckpointValue()},
	} {
		cfg := config.Config{}

		applyStartInEpochFlag(newStartupContext(t, args...), &cfg, logger.GetOrCreate("test"))

		require.True(t, cfg.StartInEpoch, args)
	}
}

func TestApplyStartInEpochCheckpoint_ParsesTheCheckpoint(t *testing.T) {
	t.Parallel()

	cfg := config.Config{StartInEpoch: true}
	ctx := newStartupContext(t, "--start-in-epoch-checkpoint", testCheckpointValue())

	require.NoError(t, applyStartInEpochCheckpoint(ctx, &cfg, 32))

	require.True(t, cfg.StartInEpoch)
	require.Equal(t, uint32(3), cfg.StartInEpochCheckpoint.Epoch)
}

func TestApplyStartInEpochCheckpoint_WithoutACheckpoint(t *testing.T) {
	t.Parallel()

	for _, fromConfig := range []bool{true, false} {
		cfg := config.Config{StartInEpoch: fromConfig}

		require.NoError(t, applyStartInEpochCheckpoint(newStartupContext(t), &cfg, 32))

		require.Equal(t, fromConfig, cfg.StartInEpoch)
		require.Nil(t, cfg.StartInEpochCheckpoint)
	}
}

func TestApplyStartInEpochCheckpoint_InvalidCheckpointFails(t *testing.T) {
	t.Parallel()

	cfg := config.Config{StartInEpoch: true}
	ctx := newStartupContext(t, "--start-in-epoch-checkpoint", "3:abc")

	err := applyStartInEpochCheckpoint(ctx, &cfg, 32)

	require.ErrorIs(t, err, common.ErrInvalidEpochStartCheckpoint)
	require.Nil(t, cfg.StartInEpochCheckpoint)
}

// resolveStartInEpoch runs the start-in-epoch steps the way startNode does:
// applyStartupFlags, then the checkpoint parse once the hash size is known.
// Going through applyStartupFlags, a reorder of the flag and the import-db
// rule inside it fails the import-db cases below.
func resolveStartInEpoch(t *testing.T, cfg *config.Config, args ...string) error {
	t.Helper()

	ctx := newStartupContext(t, args...)
	err := applyStartupFlags(ctx, cfg, logger.GetOrCreate("test"))
	if err != nil {
		return err
	}

	return applyStartInEpochCheckpoint(ctx, cfg, 32)
}

func TestStartInEpoch_ImportDBRuleHasTheLastWord(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		importDB    bool
		importEpoch uint32
		fromConfig  bool
		args        []string
		want        bool
		wantErr     error
	}{
		{name: "import-db from epoch 0 ignores --start-in-epoch", importDB: true, args: []string{"--start-in-epoch"}},
		{name: "import-db from epoch 0 ignores config.yaml", importDB: true, fromConfig: true},
		{
			name: "import-db from epoch 0 refuses a checkpoint", importDB: true,
			args:    []string{"--start-in-epoch-checkpoint", testCheckpointValue()},
			wantErr: common.ErrEpochStartCheckpointWithoutStartInEpoch,
		},
		{name: "import-db from a later epoch keeps --start-in-epoch", importDB: true, importEpoch: 5, args: []string{"--start-in-epoch"}, want: true},
		{name: "import-db from a later epoch keeps config.yaml", importDB: true, importEpoch: 5, fromConfig: true, want: true},
		{name: "import-db from a later epoch takes --start-in-epoch=false", importDB: true, importEpoch: 5, fromConfig: true, args: []string{"--start-in-epoch=false"}},
		{name: "normal mode takes --start-in-epoch", args: []string{"--start-in-epoch"}, want: true},
		{name: "normal mode keeps config.yaml", fromConfig: true, want: true},
	} {
		cfg := importDBConfig(true)
		cfg.ImportDbConfig.IsImportDBMode = tc.importDB
		cfg.ImportDbConfig.ImportDBStartInEpoch = tc.importEpoch
		cfg.StartInEpoch = tc.fromConfig

		err := resolveStartInEpoch(t, &cfg, tc.args...)

		require.ErrorIs(t, err, tc.wantErr, tc.name)
		require.Equal(t, tc.want, cfg.StartInEpoch, tc.name)
	}
}

func importDBConfig(cleanOldEpochsData bool) config.Config {
	return config.Config{
		ImportDbConfig: config.ImportDbConfig{
			IsImportDBMode:     true,
			ImportDBWorkingDir: "import-source",
		},
		StoragePruning: config.StoragePruningConfig{
			Enabled:             true,
			CleanOldEpochsData:  cleanOldEpochsData,
			NumEpochsToKeep:     4,
			NumActivePersisters: 2,
		},
	}
}

// The import source is opened with cleaning off by its own storage service
// factory, so the node's StoragePruning stays as configured and its own
// database keeps pruning during the import.
func TestApplyCompatibleConfigs_ImportDBLeavesOldEpochsCleaningAsConfigured(t *testing.T) {
	t.Parallel()

	for _, cleanOldEpochsData := range []bool{true, false} {
		cfg := importDBConfig(cleanOldEpochsData)

		require.NoError(t, applyCompatibleConfigs(logger.GetOrCreate("test"), &cfg))

		require.Equal(t, cleanOldEpochsData, cfg.StoragePruning.CleanOldEpochsData)
		require.Equal(t, cfg.StoragePruning.NumEpochsToKeep, cfg.StoragePruning.NumActivePersisters)
	}
}

func TestApplyCompatibleConfigs_OutsideImportDBKeepsTheConfig(t *testing.T) {
	t.Parallel()

	for _, cleanOldEpochsData := range []bool{true, false} {
		cfg := importDBConfig(cleanOldEpochsData)
		cfg.ImportDbConfig = config.ImportDbConfig{}

		require.NoError(t, applyCompatibleConfigs(logger.GetOrCreate("test"), &cfg))

		require.Equal(t, cleanOldEpochsData, cfg.StoragePruning.CleanOldEpochsData)
		require.Equal(t, uint64(2), cfg.StoragePruning.NumActivePersisters)
	}
}

// A failed import makes the node return an error, so it exits non-zero; any other stop does not.
func TestErrorForStopReason(t *testing.T) {
	t.Parallel()

	err := errorForStopReason(endProcess.ArgEndProcess{Reason: core.ImportFailed, Description: "Epoch_3 damaged"})
	require.ErrorContains(t, err, "Epoch_3 damaged")

	require.NoError(t, errorForStopReason(endProcess.ArgEndProcess{Reason: core.ImportComplete}))
	require.NoError(t, errorForStopReason(endProcess.ArgEndProcess{}))
}

type flusherStub func(ctx context.Context) error

func (f flusherStub) Flush(ctx context.Context) error { return f(ctx) }

type syncStopperStub func(ctx context.Context) error

func (s syncStopperStub) StopSyncing(ctx context.Context) error { return s(ctx) }

func TestFinishImport_OnlyWhenAnImportStopsByItself(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		importDB bool
		reason   string
		want     []string
	}{
		"import at its end":              {importDB: true, reason: core.ImportComplete, want: []string{"stop", "flush"}},
		"import that failed":             {importDB: true, reason: core.ImportFailed, want: []string{"stop", "flush"}},
		"import that reached sync-until": {importDB: true, reason: "EndSyncUntil", want: []string{"stop", "flush"}},
		"import stopped by a signal":     {importDB: true},
		"live node that restarts itself": {reason: "alarm"},
		"live node stopped by a signal":  {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var calls []string
			record := func(call string) func(context.Context) error {
				return func(context.Context) error {
					calls = append(calls, call)
					return nil
				}
			}
			err := finishImport(logger.GetOrCreate("test"), syncStopperStub(record("stop")), flusherStub(record("flush")),
				tt.importDB, endProcess.ArgEndProcess{Reason: tt.reason}, make(chan os.Signal))
			require.NoError(t, err)
			require.Equal(t, tt.want, calls, "the sync loop must have ended before the flush")
		})
	}
}

func waitForContext(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestFinishImport_ASignalEndsTheWaitWithAnError(t *testing.T) {
	t.Parallel()

	finish := func(stopper syncStopperStub, flusher flusherStub) error {
		sigs := make(chan os.Signal, 1)
		sigs <- os.Interrupt
		return finishImport(logger.GetOrCreate("test"), stopper, flusher, true,
			endProcess.ArgEndProcess{Reason: core.ImportComplete}, sigs)
	}

	t.Run("while the indexer is flushed", func(t *testing.T) {
		t.Parallel()

		stopped := func(context.Context) error { return nil }
		require.ErrorIs(t, finish(stopped, waitForContext), context.Canceled)
	})

	t.Run("while the sync loop ends", func(t *testing.T) {
		t.Parallel()

		mustNotFlush := func(context.Context) error {
			t.Error("the indexer was flushed while blocks could still be handed to it")
			return nil
		}
		require.ErrorIs(t, finish(waitForContext, mustNotFlush), context.Canceled)
	})
}

func TestImportSyncCloser(t *testing.T) {
	t.Parallel()

	t.Run("outside import mode there is nothing to close", func(t *testing.T) {
		t.Parallel()

		require.Nil(t, importSyncCloser(syncStopperStub(waitForContext), closerFunc(nil), false))
	})

	t.Run("a loop that ends leaves the indexer open", func(t *testing.T) {
		t.Parallel()

		stopper := syncStopperStub(func(ctx context.Context) error {
			deadline, ok := ctx.Deadline()
			require.True(t, ok)
			require.Less(t, time.Until(deadline), maxTimeToClose, "the databases still have to close after the wait")
			return nil
		})
		indexer := closerFunc(func() error {
			t.Error("the indexer was closed")
			return nil
		})
		require.NoError(t, importSyncCloser(stopper, indexer, true).Close())
	})

	t.Run("a loop that waits for the indexer ends once that is closed", func(t *testing.T) {
		t.Parallel()

		closed := false
		stopper := syncStopperStub(func(context.Context) error {
			if closed {
				return nil
			}
			return processSync.ErrSyncNotStopped
		})
		indexer := closerFunc(func() error {
			closed = true
			return nil
		})
		require.NoError(t, importSyncCloser(stopper, indexer, true).Close())
	})

	t.Run("a loop that does not end is reported", func(t *testing.T) {
		t.Parallel()

		stopper := syncStopperStub(func(context.Context) error { return processSync.ErrSyncNotStopped })
		indexer := closerFunc(func() error { return nil })
		require.ErrorIs(t, importSyncCloser(stopper, indexer, true).Close(), processSync.ErrSyncNotStopped)
	})
}

func TestCloseAllComponents_KeepsTheDatabasesOpenUnderABlock(t *testing.T) {
	t.Parallel()

	closers := []io.Closer{
		closerFunc(func() error { return processSync.ErrSyncNotStopped }),
		nil,
		closerFunc(func() error { return nil }),
	}
	mustNotClose := closerFunc(func() error {
		t.Error("closed although a block was still being written")
		return nil
	})

	err := closeAllComponents(logger.GetOrCreate("test"), mustNotClose, nil, nil, nil, closers)
	require.ErrorIs(t, err, processSync.ErrSyncNotStopped)
}

func TestCloseBackground_OtherErrorsDoNotKeepTheDatabasesOpen(t *testing.T) {
	t.Parallel()

	closers := []io.Closer{closerFunc(func() error { return errors.New("close failed") })}
	require.NoError(t, closeBackground(logger.GetOrCreate("test"), closers))
}
