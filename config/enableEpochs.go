package config

import "fmt"

// EnableEpochsConfig-
type EnableEpochsConfig struct {
	// Shuffler
	MaxNodesChangeEnableEpoch []MaxNodesChangeConfig `yaml:"maxNodesChangeEnableEpoch"`
	EnableEpochs              EnableEpochs           `yaml:"enableEpochs"`
	GasSchedule               GasScheduleConfig      `yaml:"gasSchedule"`
}

// GasScheduleConfig represents the versioning config area for the gas schedule toml
type GasScheduleConfig struct {
	GasScheduleByEpochs []GasScheduleByEpochs `yaml:"gasScheduleByEpochs"`
}

// EnableEpochs will hold the configuration for activation epochs
type EnableEpochs struct {
	ClaimKFI                uint32 `yaml:"claimKFI"`
	ProcessorFlowITOPrice   uint32 `yaml:"processorFlowITOPrice"`
	FixStakingBuckets       uint32 `yaml:"fixStakingBuckets"`
	KdaFpr                  uint32 `yaml:"kdaFpr"`
	BigBucketsCompute       uint32 `yaml:"bigBucketsCompute"`
	FPRComputeAndKdaFeeFlow uint32 `yaml:"fprComputeAndKdaFeeFlow"`
	FixDelegationSameEpoch  uint32 `yaml:"fixDelegationSameEpoch"`
	SmartContracts          uint32 `yaml:"smartContracts"`
	FixAuditChanges         uint32 `yaml:"fixAuditChanges"`
	EpochRewardsV2          uint32 `yaml:"epochRewardsV2"`
	FixAuditChangesV2       uint32 `yaml:"fixAuditChangesV2"`
	FixMarketBuyOverflow    uint32 `yaml:"fixMarketBuyOverflow"`
	FixAuditChangesV3       uint32 `yaml:"fixAuditChangesV3"`
	FixAuditChangesV4       uint32 `yaml:"fixAuditChangesV4"`
	FixAuditChangesV5       uint32 `yaml:"fixAuditChangesV5"`
	FixAuditChangesV6       uint32 `yaml:"fixAuditChangesV6"`
	FixAuditChangesV7       uint32 `yaml:"fixAuditChangesV7"`
	VersionAttestation      uint32 `yaml:"versionAttestation"`
}

// Validate checks that the configured activation epochs are mutually consistent. It runs
// on the operator config at node start-up, so an inconsistent schedule fails loudly
// instead of silently disabling the behaviour it was meant to activate.
func (e EnableEpochs) Validate() error {
	// SFT transfers rely on the accounts cache (enabled by processorFlowITOPrice) to
	// persist balances, so smartContracts must not activate before it.
	if e.SmartContracts < e.ProcessorFlowITOPrice {
		return fmt.Errorf("smartContracts (%d) must not be before processorFlowITOPrice (%d), "+
			"otherwise semi-fungible transfers are not persisted",
			e.SmartContracts, e.ProcessorFlowITOPrice)
	}

	// The account freeze (common.IsAccountFrozen) holds an account only while
	// fixMarketBuyOverflow is active and fixAuditChangesV4 is not, so a thaw epoch that
	// is not strictly after the freeze epoch leaves an empty window and the listed
	// accounts are never immobilised. Epoch 0 is the template placeholder rather than a
	// real schedule, so only a configured freeze epoch is checked.
	if e.FixMarketBuyOverflow != 0 && e.FixAuditChangesV4 <= e.FixMarketBuyOverflow {
		return fmt.Errorf("fixAuditChangesV4 (%d) must be after fixMarketBuyOverflow (%d), "+
			"otherwise the account freeze window is empty",
			e.FixAuditChangesV4, e.FixMarketBuyOverflow)
	}

	// fixAuditChangesV5 must be strictly after fixAuditChangesV4: sharing or preceding it
	// would apply the V5 changes to blocks already committed under V4 rules. A V4 left at
	// the placeholder is not a real schedule, so it is not checked.
	if e.FixAuditChangesV4 != 0 && e.FixAuditChangesV5 <= e.FixAuditChangesV4 {
		return fmt.Errorf("fixAuditChangesV5 (%d) must be after fixAuditChangesV4 (%d), "+
			"otherwise the V5 changes apply retroactively to blocks committed under V4 rules",
			e.FixAuditChangesV5, e.FixAuditChangesV4)
	}

	if e.FixAuditChangesV6 < e.BigBucketsCompute {
		return fmt.Errorf("fixAuditChangesV6 (%d) must not be before bigBucketsCompute (%d), "+
			"otherwise V6 claims would use the legacy APR arithmetic",
			e.FixAuditChangesV6, e.BigBucketsCompute)
	}

	// fixAuditChangesV7 must be strictly after fixAuditChangesV6: sharing or preceding it
	// would apply the V7 changes to blocks already committed under V6 rules. A V6 left at
	// the placeholder is not a real schedule, so it is not checked.
	if e.FixAuditChangesV6 != 0 && e.FixAuditChangesV7 <= e.FixAuditChangesV6 {
		return fmt.Errorf("fixAuditChangesV7 (%d) must be after fixAuditChangesV6 (%d), "+
			"otherwise the V7 changes apply retroactively to blocks committed under V6 rules",
			e.FixAuditChangesV7, e.FixAuditChangesV6)
	}

	// Version demotions run through the fixAuditChangesV7 election tracker, which bounds
	// them by the elected-seat floor; without it nothing is demoted, so an earlier
	// versionAttestation would only record attestations and never enforce them. A
	// versionAttestation left at the placeholder is not a real schedule, so it is not checked.
	if e.VersionAttestation != 0 && e.VersionAttestation < e.FixAuditChangesV7 {
		return fmt.Errorf("versionAttestation (%d) must not be before fixAuditChangesV7 (%d), "+
			"otherwise version demotions have no seat budget and are skipped",
			e.VersionAttestation, e.FixAuditChangesV7)
	}

	return nil
}

// GasScheduleByEpochs represents a gas schedule toml entry that will be applied from the provided epoch
type GasScheduleByEpochs struct {
	StartEpoch uint32 `yaml:"startEpoch"`
	FileName   string `yaml:"fileName"`
}
