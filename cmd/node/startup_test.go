package main

import (
	"encoding/hex"
	"flag"
	"strings"
	"testing"

	logger "github.com/klever-io/klever-go-logger"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/config"
	"github.com/stretchr/testify/require"
	"github.com/urfave/cli"
)

// newStartupContext builds a cli context with the node's storage flags
// registered and the given command line parsed, the way the node sees them.
func newStartupContext(t *testing.T, args ...string) *cli.Context {
	t.Helper()

	set := flag.NewFlagSet("node", flag.ContinueOnError)
	keepOldEpochsData.Apply(set)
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

func TestApplyStartInEpochFlags_CheckpointImpliesStartInEpoch(t *testing.T) {
	t.Parallel()

	set := flag.NewFlagSet("node", flag.ContinueOnError)
	startInEpoch.Apply(set)
	startInEpochCheckpoint.Apply(set)
	checkpointValue := "3:" + strings.Repeat("ab", 32) + ":" + strings.Repeat("cd", 32)
	require.NoError(t, set.Parse([]string{"--start-in-epoch-checkpoint", checkpointValue}))

	cfg := config.Config{}
	require.NoError(t, applyStartInEpochFlags(cli.NewContext(nil, set, nil), &cfg, 32))

	require.True(t, cfg.StartInEpoch)
	require.Equal(t, uint32(3), cfg.StartInEpochCheckpoint.Epoch)
}

func TestApplyStartInEpochFlags_WithoutACheckpoint(t *testing.T) {
	t.Parallel()

	for _, args := range [][]string{nil, {"--start-in-epoch"}} {
		set := flag.NewFlagSet("node", flag.ContinueOnError)
		startInEpoch.Apply(set)
		startInEpochCheckpoint.Apply(set)
		require.NoError(t, set.Parse(args))

		cfg := config.Config{}
		require.NoError(t, applyStartInEpochFlags(cli.NewContext(nil, set, nil), &cfg, 32))

		require.Equal(t, len(args) > 0, cfg.StartInEpoch)
		require.Nil(t, cfg.StartInEpochCheckpoint)
	}
}

func TestApplyStartInEpochFlags_InvalidCheckpointFails(t *testing.T) {
	t.Parallel()

	set := flag.NewFlagSet("node", flag.ContinueOnError)
	startInEpoch.Apply(set)
	startInEpochCheckpoint.Apply(set)
	require.NoError(t, set.Parse([]string{"--start-in-epoch-checkpoint", "3:abc"}))

	cfg := config.Config{}
	err := applyStartInEpochFlags(cli.NewContext(nil, set, nil), &cfg, 32)

	require.ErrorIs(t, err, common.ErrInvalidEpochStartCheckpoint)
	require.False(t, cfg.StartInEpoch)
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

func TestApplyCompatibleConfigs_ImportDBTurnsOldEpochsCleaningOff(t *testing.T) {
	t.Parallel()

	cfg := importDBConfig(true)

	require.NoError(t, applyCompatibleConfigs(logger.GetOrCreate("test"), &cfg))

	require.False(t, cfg.StoragePruning.CleanOldEpochsData,
		"the import source must never be pruned, whatever cleanOldEpochsData says")
	require.Equal(t, cfg.StoragePruning.NumEpochsToKeep, cfg.StoragePruning.NumActivePersisters)
}

func TestApplyCompatibleConfigs_ImportDBWithKeepOldEpochsDataFlagKeepsCleaningOff(t *testing.T) {
	t.Parallel()

	cfg := importDBConfig(true)
	ctx := newStartupContext(t, "--keep-old-epochs-data")

	applyStoragePruningFlags(ctx, &cfg, logger.GetOrCreate("test"))
	require.NoError(t, applyCompatibleConfigs(logger.GetOrCreate("test"), &cfg))

	require.False(t, cfg.StoragePruning.CleanOldEpochsData)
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
