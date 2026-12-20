package validators

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strings"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/rating"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/kvm/mock/stub"
	"github.com/klever-io/klever-go/sharding"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func getValidators(n int) [][]byte {
	validators := make([][]byte, n)
	for i := 0; i < n; i++ {
		validators[i] = []byte(fmt.Sprintf("validator%02d", i))
	}
	return validators
}

const (
	validatorIncreaseRatingStep        = int32(1)
	validatorDecreaseRatingStep        = int32(-2)
	proposerIncreaseRatingStep         = int32(2)
	proposerDecreaseRatingStep         = int32(-4)
	minRating                          = uint32(1)
	maxRating                          = uint32(10000000)
	startRating                        = uint32(5000001)
	consecutiveMissedBlocksPenaltyMeta = 1.2
)

func createDefaultChances() []process.SelectionChance {
	chances := []process.SelectionChance{
		&rating.SelectionChance{MaxThreshold: 0, ChancePercent: 5},
		&rating.SelectionChance{MaxThreshold: 1000000, ChancePercent: 0},
		&rating.SelectionChance{MaxThreshold: 2000000, ChancePercent: 16},
		&rating.SelectionChance{MaxThreshold: 3000000, ChancePercent: 17},
		&rating.SelectionChance{MaxThreshold: 4000000, ChancePercent: 18},
		&rating.SelectionChance{MaxThreshold: 5000000, ChancePercent: 19},
		&rating.SelectionChance{MaxThreshold: 6000000, ChancePercent: 20},
		&rating.SelectionChance{MaxThreshold: 7000000, ChancePercent: 21},
		&rating.SelectionChance{MaxThreshold: 8000000, ChancePercent: 22},
		&rating.SelectionChance{MaxThreshold: 9000000, ChancePercent: 23},
		&rating.SelectionChance{MaxThreshold: 10000000, ChancePercent: 24},
	}

	return chances
}

func createDefaultRatingsData() *mock.RatingsInfoMock {
	ratingsData := &mock.RatingsInfoMock{
		StartRatingProperty: startRating,
		MaxRatingProperty:   maxRating,
		MinRatingProperty:   minRating,
		RatingsStepDataProperty: &mock.RatingStepMock{
			ProposerIncreaseRatingStepProperty:     proposerIncreaseRatingStep,
			ProposerDecreaseRatingStepProperty:     proposerDecreaseRatingStep,
			ValidatorIncreaseRatingStepProperty:    validatorIncreaseRatingStep,
			ValidatorDecreaseRatingStepProperty:    validatorDecreaseRatingStep,
			ConsecutiveMissedBlocksPenaltyProperty: consecutiveMissedBlocksPenaltyMeta,
		},
		SignedBlocksThresholdProperty: 0.5,
		SelectionChancesProperty:      createDefaultChances(),
	}

	return ratingsData
}

func setupValidatorsKApp(t *testing.T) *validatorsKApp {
	args := createMockArgs()

	v, err := NewValidatorKApp(args)
	require.NoError(t, err)
	require.NotNil(t, v)

	accCacher := &mock.AccountsCacherStub{
		LoadPeerCalled: func(peer []byte) (state.PeerAccountHandler, error) {
			return state.NewPeerAccount(peer)
		},
	}
	require.NoError(t, v.SetAccountsCacher(accCacher))

	// set functional rater
	rd := createDefaultRatingsData()
	bsr, err := rating.NewBlockSigningRater(rd)
	require.NoError(t, err)
	v.SetRater(bsr)

	return v
}

func addFunctionalCacher(t *testing.T, v *validatorsKApp) {
	peersMapper := make(map[string]state.PeerAccountHandler)
	usersMapper := make(map[string]state.UserAccountHandler)
	// The real cacher mutates in place while enabled and persists on UpdatePeer while
	// disabled. ResetAll flips this. Tests that leave it on share one peer object.
	cacheOn := true

	accCacher := &mock.AccountsCacherStub{
		ResetAllCalled: func(enableCache bool) {
			cacheOn = enableCache
		},
		LoadPeerCalled: func(peer []byte) (state.PeerAccountHandler, error) {
			acc, ok := peersMapper[string(peer)]
			if !ok {
				created, err := state.NewPeerAccount(peer)
				if err != nil {
					return nil, err
				}
				peersMapper[string(peer)] = created
				acc = created
			}
			if cacheOn {
				return acc, nil
			}
			return clonePeer(acc)
		},
		UpdatePeerCalled: func(account state.AccountHandler) error {
			if cacheOn {
				return nil
			}
			peer, ok := account.(state.PeerAccountHandler)
			if !ok {
				return common.ErrWrongTypeAssertion
			}
			cloned, err := clonePeer(peer)
			if err != nil {
				return err
			}
			peersMapper[string(peer.AddressBytes())] = cloned
			return nil
		},
		GetExistingPeerCalled: func(peer []byte) (state.PeerAccountHandler, error) {
			if acc, ok := peersMapper[string(peer)]; ok {
				return acc, nil
			}

			return nil, common.ErrAccNotFound
		},
		LoadUserCalled: func(user []byte) (state.UserAccountHandler, error) {
			if _, ok := usersMapper[string(user)]; ok {
				return usersMapper[string(user)], nil
			}

			acc, err := state.NewUserAccount(user)
			if err != nil {
				return nil, err
			}

			usersMapper[string(user)] = acc
			return acc, nil
		},
		GetExistingUserCalled: func(user []byte) (state.UserAccountHandler, error) {
			if acc, ok := usersMapper[string(user)]; ok {
				return acc, nil
			}

			return nil, common.ErrAccNotFound
		},
	}

	require.NoError(t, v.SetAccountsCacher(accCacher))
}

// clonePeer copies the fields a cache-off load must not share with the stored peer.
func clonePeer(src state.PeerAccountHandler) (state.PeerAccountHandler, error) {
	dst, err := state.NewPeerAccount(src.AddressBytes())
	if err != nil {
		return nil, err
	}
	if bls := src.GetBLSPublicKey(); len(bls) > 0 {
		if err = dst.SetBLSPublicKey(bls); err != nil {
			return nil, err
		}
	}
	if len(src.GetOwnerAddress()) > 0 {
		if err = dst.SetOwnerAddress(src.GetOwnerAddress()); err != nil {
			return nil, err
		}
	}
	if src.GetRevoked() {
		dst.SetRevoked()
	}
	if err = dst.CopyFrom(src); err != nil {
		return nil, err
	}
	return dst, nil
}

func updatePeers(addresses [][]byte, v *validatorsKApp, f func(state.PeerAccountHandler) error) error {
	for _, address := range addresses {
		peerAcc, err := v.accountsCacher.LoadPeer(address)
		if err != nil {
			return err
		}

		err = f(peerAcc)
		if err != nil {
			return err
		}
	}

	return nil
}

func checkPeers(addresses [][]byte, v *validatorsKApp, f func(state.PeerAccountHandler) error) error {
	for _, address := range addresses {
		peerAcc, err := v.accountsCacher.GetExistingPeer(address)
		if err != nil {
			return err
		}

		err = f(peerAcc)
		if err != nil {
			return err
		}
	}

	return nil
}

func addPeersFromValidatorInfo(validators []*state.ValidatorInfo, v *validatorsKApp) {
	// set peers info in cache
	for _, val := range validators {
		peerAcc, _ := v.accountsCacher.LoadPeer(val.PublicKey)
		peerAcc.SetListAndIndex(state.List(state.List_value[val.List]), 0)
		peerAcc.SetTempRating(val.TempRating)
	}
}

func TestDecreaseAll(t *testing.T) {
	t.Parallel()

	// 21 validators
	validators := getValidators(21)

	t.Run("Basic Decrease Calculation prior fork", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)
		v.forkController.(*mock.ForkControllerStub).EnableSmartContractsValue = false
		v.forkController.(*mock.ForkControllerStub).FixAuditChangesV6Value = false

		missedSlots := uint64(100)
		consensusGroupSize := 21

		err := v.DecreaseAll(validators, missedSlots, consensusGroupSize)
		assert.NoError(t, err)

		// Verify calculations
		expectedLeaderAppearances := uint32(5)      // 100 / 21 + 1 rounded down
		expectedValidatorAppearances := uint32(101) // 21 * 4.7619... + 1 rounded down

		for _, validator := range validators {
			peerAcc, err := v.accountsCacher.GetExistingPeer(validator)
			assert.NoError(t, err)
			assert.Equal(t, expectedLeaderAppearances, peerAcc.GetLeaderSuccessRateFailure())
			assert.Equal(t, expectedValidatorAppearances, peerAcc.GetValidatorSuccessRateFailure())
		}
	})

	t.Run("Basic Decrease Calculation post fork", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		missedSlots := uint64(100)
		consensusGroupSize := 21

		err := v.DecreaseAll(validators, missedSlots, consensusGroupSize)
		assert.NoError(t, err)

		// Verify calculations
		expectedLeaderAppearances := uint32(5)     // 100 / 21 + 1 rounded down
		expectedValidatorAppearances := uint32(96) // 20 * 4.7619... + 1  rounded down

		for _, validator := range validators {
			peerAcc, err := v.accountsCacher.GetExistingPeer(validator)
			assert.NoError(t, err)
			assert.Equal(t, expectedLeaderAppearances, peerAcc.GetLeaderSuccessRateFailure())
			assert.Equal(t, expectedValidatorAppearances, peerAcc.GetValidatorSuccessRateFailure())
		}
	})

	t.Run("Rating Decrease", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)
		validators := getValidators(21)
		missedSlots := uint64(100)
		consensusGroupSize := 21

		// set initial rating
		err := updatePeers(validators, v, func(peerAcc state.PeerAccountHandler) error {
			peerAcc.SetTempRating(startRating)
			return nil
		})
		assert.NoError(t, err)

		// missed slots = 100
		// consensus group size = 21
		// estimate leader appearances = 5
		// estimate validator appearances = 96
		// leader decrease step = -4 * 5 = -20
		// validator decrease step = -2 * 96 = -192
		// estimate final rating = 5000001 - 20 - 192 = 4999789
		estimateFinalRating := uint32(4999789)

		err = v.DecreaseAll(validators, missedSlots, consensusGroupSize)
		assert.NoError(t, err)

		err = checkPeers(validators, v, func(peerAcc state.PeerAccountHandler) error {
			assert.Less(t, peerAcc.GetTempRating(), startRating)
			assert.Equal(t, estimateFinalRating, peerAcc.GetTempRating())
			return nil
		})

		assert.NoError(t, err)
	})

	t.Run("Jailing Check", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)
		validators := [][]byte{[]byte("validator1")}
		missedSlots := uint64(100) // Large number to ensure rating drops significantly
		consensusGroupSize := 21

		err := updatePeers(validators, v, func(peerAcc state.PeerAccountHandler) error {
			// Set temp rating closer 0 change
			peerAcc.SetTempRating(1000000)
			return nil
		})
		assert.NoError(t, err)

		err = v.DecreaseAll(validators, missedSlots, consensusGroupSize)
		assert.NoError(t, err)

		err = checkPeers(validators, v, func(peerAcc state.PeerAccountHandler) error {
			assert.Equal(t, state.List_jailed, peerAcc.GetList())
			return nil
		})
		assert.NoError(t, err)
	})

	t.Run("Exact multiple of validators count", func(t *testing.T) {
		tests := []struct {
			name                         string
			fixV6                        bool
			validatorsCount              int
			missedSlots                  uint64
			expectedLeaderAppearances    uint32
			expectedValidatorAppearances uint32
		}{
			{"pre-fork keeps the legacy rounding", false, 21, 105, 6, 101},
			{"post-fork is the exact ceiling", true, 21, 105, 5, 100},
			{"pre-fork two validators", false, 2, 104, 53, 53},
			{"post-fork two validators", true, 2, 104, 52, 52},
		}

		for _, tc := range tests {
			tc := tc
			t.Run(tc.name, func(t *testing.T) {
				v := setupValidatorsKApp(t)
				addFunctionalCacher(t, v)
				v.forkController.(*mock.ForkControllerStub).FixAuditChangesV6Value = tc.fixV6
				validators := getValidators(tc.validatorsCount)

				err := v.DecreaseAll(validators, tc.missedSlots, tc.validatorsCount)
				require.NoError(t, err)

				for _, validator := range validators {
					peerAcc, err := v.accountsCacher.GetExistingPeer(validator)
					require.NoError(t, err)
					assert.Equal(t, tc.expectedLeaderAppearances, peerAcc.GetLeaderSuccessRateFailure())
					assert.Equal(t, tc.expectedValidatorAppearances, peerAcc.GetValidatorSuccessRateFailure())
				}
			})
		}
	})

	t.Run("No validators post fork", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		err := v.DecreaseAll([][]byte{}, 150, 21)
		assert.NoError(t, err)
	})
}

func TestComputeDecreaseAllAppearances(t *testing.T) {
	t.Parallel()

	newKApp := func(t *testing.T, fixV6 bool) *validatorsKApp {
		v := setupValidatorsKApp(t)
		v.forkController.(*mock.ForkControllerStub).FixAuditChangesV6Value = fixV6
		return v
	}

	t.Run("post-fork matches the integer ceiling", func(t *testing.T) {
		t.Parallel()

		v := newKApp(t, true)
		for validatorsCount := 1; validatorsCount <= 64; validatorsCount++ {
			for groupSize := 0; groupSize <= validatorsCount; groupSize++ {
				for missedSlots := uint64(1); missedSlots <= 600; missedSlots++ {
					leader, validator := v.computeDecreaseAllAppearances(missedSlots, validatorsCount, groupSize)

					vc := uint64(validatorsCount)
					expectedLeader := uint32((missedSlots + vc - 1) / vc)
					expectedValidator := uint32((uint64(groupSize)*missedSlots + vc - 1) / vc)
					require.Equal(t, expectedLeader, leader, "missedSlots=%d validators=%d groupSize=%d", missedSlots, validatorsCount, groupSize)
					require.Equal(t, expectedValidator, validator, "missedSlots=%d validators=%d groupSize=%d", missedSlots, validatorsCount, groupSize)
				}
			}
		}
	})

	t.Run("pre-fork and post-fork differ only when the division is exact", func(t *testing.T) {
		t.Parallel()

		legacy := newKApp(t, false)
		fixed := newKApp(t, true)
		for validatorsCount := 1; validatorsCount <= 64; validatorsCount++ {
			vc := uint64(validatorsCount)
			for groupSize := 0; groupSize <= validatorsCount; groupSize++ {
				for missedSlots := uint64(1); missedSlots <= 600; missedSlots++ {
					legacyLeader, legacyValidator := legacy.computeDecreaseAllAppearances(missedSlots, validatorsCount, groupSize)
					fixedLeader, fixedValidator := fixed.computeDecreaseAllAppearances(missedSlots, validatorsCount, groupSize)

					if missedSlots%vc == 0 {
						require.Equal(t, fixedLeader+1, legacyLeader, "missedSlots=%d validators=%d", missedSlots, validatorsCount)
					} else {
						require.Equal(t, fixedLeader, legacyLeader, "missedSlots=%d validators=%d", missedSlots, validatorsCount)
					}

					if (uint64(groupSize)*missedSlots)%vc != 0 {
						require.Equal(t, fixedValidator, legacyValidator, "missedSlots=%d validators=%d groupSize=%d", missedSlots, validatorsCount, groupSize)
						continue
					}

					require.LessOrEqual(t, fixedValidator, legacyValidator, "missedSlots=%d validators=%d groupSize=%d", missedSlots, validatorsCount, groupSize)
					require.LessOrEqual(t, legacyValidator-fixedValidator, uint32(1), "missedSlots=%d validators=%d groupSize=%d", missedSlots, validatorsCount, groupSize)
				}
			}
		}
	})

	t.Run("pre-fork adds one validator appearance without an exact multiple of validators", func(t *testing.T) {
		t.Parallel()

		legacyLeader, legacyValidator := newKApp(t, false).computeDecreaseAllAppearances(105, 30, 20)
		fixedLeader, fixedValidator := newKApp(t, true).computeDecreaseAllAppearances(105, 30, 20)

		assert.Equal(t, uint32(4), legacyLeader)
		assert.Equal(t, uint32(4), fixedLeader)
		assert.Equal(t, uint32(71), legacyValidator)
		assert.Equal(t, uint32(70), fixedValidator)
	})

	t.Run("post-fork handles degenerate sizes", func(t *testing.T) {
		t.Parallel()

		v := newKApp(t, true)

		leader, validator := v.computeDecreaseAllAppearances(150, 0, 20)
		assert.Equal(t, uint32(0), leader)
		assert.Equal(t, uint32(0), validator)

		leader, validator = v.computeDecreaseAllAppearances(150, 1, 0)
		assert.Equal(t, uint32(150), leader)
		assert.Equal(t, uint32(0), validator)

		leader, validator = v.computeDecreaseAllAppearances(150, 1, -1)
		assert.Equal(t, uint32(150), leader)
		assert.Equal(t, uint32(0), validator)
	})

	t.Run("post-fork saturates instead of overflowing", func(t *testing.T) {
		t.Parallel()

		v := newKApp(t, true)

		leader, validator := v.computeDecreaseAllAppearances(math.MaxUint64, 21, 20)
		assert.Equal(t, uint32(math.MaxUint32), leader)
		assert.Equal(t, uint32(math.MaxUint32), validator)
	})
}

func TestProcessRatingsEndOfEpoch(t *testing.T) {
	t.Parallel()

	t.Run("Happy path - process eligible validators", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		// Create test validators
		validators := []*state.ValidatorInfo{
			{
				PublicKey:        []byte("validator1"),
				List:             string(core.ElectedList),
				TempRating:       5000000,
				ValidatorSuccess: 60,
				ValidatorFailure: 40,
			},
			{
				PublicKey:        []byte("validator2"),
				List:             string(core.WaitingList),
				TempRating:       5000000,
				ValidatorSuccess: 40,
				ValidatorFailure: 60,
			},
		}
		// set peers info in cache
		addPeersFromValidatorInfo(validators, v)

		err := v.ProcessRatingsEndOfEpoch(validators)
		assert.NoError(t, err)

		// Check that the eligible validator's rating was processed
		peerAcc1, _ := v.accountsCacher.GetExistingPeer([]byte("validator1"))
		assert.Equal(t, uint32(5000000), peerAcc1.GetTempRating()) // Rating unchanged as it's above threshold

		// Check that the ineligible validator's rating was not processed
		peerAcc2, _ := v.accountsCacher.GetExistingPeer([]byte("validator2"))
		assert.Equal(t, uint32(5000000), peerAcc2.GetTempRating()) // Rating unchanged as it wasn't elected
	})

	t.Run("Process validator leaving elected list", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		validators := []*state.ValidatorInfo{
			{
				PublicKey:        []byte("validator1"),
				List:             string(core.LeavingList),
				TempRating:       5000000,
				ValidatorSuccess: 40,
				ValidatorFailure: 60,
			},
		}
		addPeersFromValidatorInfo(validators, v)

		err := v.ProcessRatingsEndOfEpoch(validators)
		assert.NoError(t, err)

		peerAcc, _ := v.accountsCacher.GetExistingPeer([]byte("validator1"))
		// Rating decreased by 40 (revert success block steps as it did not reach the threshold)
		assert.Equal(t, peerAcc.GetTempRating(), uint32(5000000-40))
	})

	t.Run("Error in verifySignaturesBelowSignedThreshold", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		v.accountsCacher = &mock.AccountsCacherStub{
			LoadPeerCalled: func(peer []byte) (state.PeerAccountHandler, error) {
				return nil, common.ErrNilTrie
			},
		}

		validators := []*state.ValidatorInfo{
			{
				PublicKey: []byte("validator1"),
				List:      string(core.ElectedList),
			},
		}

		err := v.ProcessRatingsEndOfEpoch(validators)

		assert.Error(t, err)
		assert.Equal(t, common.ErrNilTrie, err)
	})

	t.Run("Error getting KApp", func(t *testing.T) {
		v := setupValidatorsKApp(t)

		v.accountsCacher = &mock.AccountsCacherStub{
			LoadKAppCalled: func(address []byte) (state.KAppAccountHandler, error) {
				return nil, common.ErrNilTrie
			},
		}

		validators := []*state.ValidatorInfo{
			{
				PublicKey: []byte("validator1"),
				List:      string(core.ElectedList),
			},
		}

		err := v.ProcessRatingsEndOfEpoch(validators)

		assert.Error(t, err)
		assert.Equal(t, common.ErrNilTrie, err)
	})
}

func TestResetValidatorStatisticsAtNewEpoch(t *testing.T) {
	t.Parallel()

	t.Run("Happy path - all validators processed", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		// Create test validators
		validators := []*state.ValidatorInfo{
			{
				PublicKey:       []byte("validator1"),
				IsPubKeyRevoked: false,
			},
			{
				PublicKey:       []byte("validator2"),
				IsPubKeyRevoked: false,
			},
		}

		// Set initial state for validators
		for _, val := range validators {
			peerAcc, _ := v.accountsCacher.LoadPeer(val.PublicKey)
			peerAcc.IncreaseLeaderSuccessRate(5)
			peerAcc.IncreaseValidatorSuccessRate(10)
			peerAcc.SetListAndIndex(state.List_eligible, 0)
		}

		updatedList, err := v.ResetValidatorStatisticsAtNewEpoch(validators)

		assert.NoError(t, err)
		assert.Len(t, updatedList, 2)

		for _, updatedVal := range updatedList {
			peerAcc, _ := v.accountsCacher.GetExistingPeer(updatedVal.PublicKey)
			assert.Equal(t, uint32(0), peerAcc.GetLeaderSuccessRate().NumSuccess)
			assert.Equal(t, uint32(0), peerAcc.GetValidatorSuccessRate().NumSuccess)
			assert.Equal(t, uint32(5), peerAcc.GetTotalLeaderSuccessRate().NumSuccess)
			assert.Equal(t, uint32(10), peerAcc.GetTotalValidatorSuccessRate().NumSuccess)
		}
	})

	t.Run("Skip revoked validator", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		validators := []*state.ValidatorInfo{
			{
				PublicKey:       []byte("validator1"),
				IsPubKeyRevoked: false,
			},
			{
				PublicKey:       []byte("validator2"),
				IsPubKeyRevoked: true,
			},
		}

		updatedList, err := v.ResetValidatorStatisticsAtNewEpoch(validators)

		assert.NoError(t, err)
		assert.Len(t, updatedList, 1)
		assert.Equal(t, []byte("validator1"), updatedList[0].PublicKey)
	})

	t.Run("Jail validator if needed", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		validators := []*state.ValidatorInfo{
			{
				PublicKey:       []byte("validator1"),
				IsPubKeyRevoked: false,
				List:            string(state.List_waiting),
			},
		}

		// Set initial state for validator
		peerAcc, _ := v.accountsCacher.LoadPeer(validators[0].PublicKey)
		peerAcc.SetTempRating(1) // Set a very low rating to trigger jailing

		updatedList, err := v.ResetValidatorStatisticsAtNewEpoch(validators)

		assert.NoError(t, err)
		assert.Len(t, updatedList, 1)

		peerAcc, _ = v.accountsCacher.GetExistingPeer(updatedList[0].PublicKey)
		assert.Equal(t, state.List_jailed, peerAcc.GetList())
	})

	t.Run("Error loading peer account", func(t *testing.T) {
		v := setupValidatorsKApp(t)

		// Mock an error when loading peer account
		v.accountsCacher = &mock.AccountsCacherStub{
			LoadPeerCalled: func(peer []byte) (state.PeerAccountHandler, error) {
				return nil, errors.New("load error")
			},
		}

		validators := []*state.ValidatorInfo{
			{
				PublicKey:       []byte("validator1"),
				IsPubKeyRevoked: false,
			},
		}

		updatedList, err := v.ResetValidatorStatisticsAtNewEpoch(validators)

		assert.Error(t, err)
		assert.Nil(t, updatedList)
	})
}

func TestUpdateMissedBlocksCounters(t *testing.T) {
	t.Parallel()

	t.Run("Update counters for multiple validators prior fork", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		v.forkController.(*mock.ForkControllerStub).EnableSmartContractsValue = false

		validators := map[string]*ValidatorData{
			"addr1": {BlsPubKey: []byte("bls1")},
			"addr2": {BlsPubKey: []byte("bls2")},
		}

		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(address []byte) (state.KAppAccountHandler, error) {
			return &mock.KAppAccountHandlerStub{
				GetStorageCalled: func(key []byte) []byte {
					data, _ := v.marshalizer.Marshal(validators[strings.Replace(string(key), "VAL/", "", 1)])
					return data
				},
			}, nil
		}

		// Create test data
		mb := map[string]kapp.RateChange{
			"addr1": {Leader: 5, Validator: 10},
			"addr2": {Leader: 3, Validator: 7},
		}

		err := v.UpdateMissedBlocksCounters(mb)
		assert.NoError(t, err)

		// Verify the counters were updated correctly
		for addr, counters := range mb {
			peerAcc, _ := v.accountsCacher.GetExistingPeer(validators[addr].BlsPubKey)
			assert.Equal(t, counters.Leader+counters.Validator, peerAcc.GetLeaderSuccessRate().NumFailure)
			assert.Equal(t, uint32(0), peerAcc.GetValidatorSuccessRate().NumFailure)
		}
	})

	t.Run("Update counters for multiple validators after fork", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		validators := map[string]*ValidatorData{
			"addr1": {BlsPubKey: []byte("bls1")},
			"addr2": {BlsPubKey: []byte("bls2")},
		}

		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(address []byte) (state.KAppAccountHandler, error) {
			return &mock.KAppAccountHandlerStub{
				GetStorageCalled: func(key []byte) []byte {
					data, _ := v.marshalizer.Marshal(validators[strings.Replace(string(key), "VAL/", "", 1)])
					return data
				},
			}, nil
		}

		// Create test data
		mb := map[string]kapp.RateChange{
			"addr1": {Leader: 5, Validator: 10},
			"addr2": {Leader: 3, Validator: 7},
		}

		err := v.UpdateMissedBlocksCounters(mb)
		assert.NoError(t, err)

		// Verify the counters were updated correctly
		for addr, counters := range mb {
			peerAcc, _ := v.accountsCacher.GetExistingPeer(validators[addr].BlsPubKey)
			assert.Equal(t, counters.Leader, peerAcc.GetLeaderSuccessRate().NumFailure)
			assert.Equal(t, counters.Validator, peerAcc.GetValidatorSuccessRate().NumFailure)
		}
	})

	t.Run("No missed blocks", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		saveAllCalled := false
		v.accountsCacher.(*mock.AccountsCacherStub).SaveAllCalled = func() error {
			saveAllCalled = true
			return nil
		}

		mb := map[string]kapp.RateChange{}

		err := v.UpdateMissedBlocksCounters(mb)
		assert.NoError(t, err)
		// Verify that SaveAll was called even with empty input
		assert.True(t, saveAllCalled)
	})

	t.Run("Error getting KApp", func(t *testing.T) {
		v := setupValidatorsKApp(t)

		v.accountsCacher = &mock.AccountsCacherStub{
			LoadKAppCalled: func(address []byte) (state.KAppAccountHandler, error) {
				return nil, common.ErrNilTrie
			},
		}

		mb := map[string]kapp.RateChange{
			"addr1": {Leader: 5, Validator: 10},
		}

		err := v.UpdateMissedBlocksCounters(mb)

		assert.Error(t, err)
		assert.Equal(t, common.ErrNilTrie, err)
	})

	t.Run("Error getting validator", func(t *testing.T) {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(address []byte) (state.KAppAccountHandler, error) {
			return &mock.KAppAccountHandlerStub{
				GetStorageCalled: func(key []byte) []byte {
					return make([]byte, 0)
				},
			}, nil
		}

		mb := map[string]kapp.RateChange{
			"addr1": {Leader: 5, Validator: 10},
		}

		err := v.UpdateMissedBlocksCounters(mb)

		assert.Error(t, err)
		assert.Equal(t, common.ErrValidatorNotFound, err)
	})

	t.Run("Error loading peer account", func(t *testing.T) {
		v := setupValidatorsKApp(t)

		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(address []byte) (state.KAppAccountHandler, error) {
			return &mock.KAppAccountHandlerStub{
				GetStorageCalled: func(key []byte) []byte {
					data, _ := v.marshalizer.Marshal(&ValidatorData{BlsPubKey: []byte("bls1")})
					return data
				},
			}, nil
		}
		v.accountsCacher.(*mock.AccountsCacherStub).LoadPeerCalled = func(peer []byte) (state.PeerAccountHandler, error) {
			return nil, common.ErrNilTrie
		}

		mb := map[string]kapp.RateChange{
			"addr1": {Leader: 5, Validator: 10},
		}

		err := v.UpdateMissedBlocksCounters(mb)

		assert.Error(t, err)
		assert.Equal(t, common.ErrNilTrie, err)
	})
}
func TestSaveUpdatesForNodesMap(t *testing.T) {
	t.Parallel()

	setupTest := func() *validatorsKApp {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(address []byte) (state.KAppAccountHandler, error) {
			return &mock.KAppAccountHandlerStub{
				GetStorageCalled: func(key []byte) []byte {
					blsPubKey := strings.Replace(string(key), "VAL/", "", 1)
					data, _ := v.marshalizer.Marshal(&ValidatorData{BlsPubKey: []byte(blsPubKey)})
					return data
				},
			}, nil
		}

		return v
	}

	t.Run("Happy path - no nodes forced to remain", func(t *testing.T) {
		v := setupTest()

		nodeOwners := [][]byte{[]byte("owner1"), []byte("owner2")}
		peerType := state.List_eligible.String()

		// Setup initial peer accounts
		for _, owner := range nodeOwners {
			peerAcc, _ := v.accountsCacher.LoadPeer(owner)
			peerAcc.SetRating(6000000) // High rating
			peerAcc.SetListAndIndex(state.List_eligible, 0)
		}

		nodeForcedToRemain, err := v.SaveUpdatesForNodesMap(nodeOwners, peerType)
		assert.NoError(t, err)
		assert.False(t, nodeForcedToRemain)

		// Check that peer accounts were updated correctly
		for _, owner := range nodeOwners {
			peerAcc, _ := v.accountsCacher.GetExistingPeer(owner)
			assert.Equal(t, state.List_eligible, peerAcc.GetList())
		}
	})

	t.Run("Some nodes forced to remain", func(t *testing.T) {
		v := setupTest()

		nodeOwners := [][]byte{[]byte("owner1"), []byte("owner2")}
		peerType := state.List_eligible.String()

		// Setup initial peer accounts
		validators := []*state.ValidatorInfo{
			{
				PublicKey: []byte("owner1"),
				List:      state.List_eligible.String(),
				Rating:    6000000,
			},
			{
				PublicKey: []byte("owner2"),
				List:      state.List_waiting.String(),
				Rating:    6000000,
			},
		}
		addPeersFromValidatorInfo(validators, v)

		nodeForcedToRemain, err := v.SaveUpdatesForNodesMap(nodeOwners, peerType)
		assert.NoError(t, err)
		assert.True(t, nodeForcedToRemain)

		// Check that peer accounts were updated correctly
		peerAcc1, _ := v.accountsCacher.GetExistingPeer(nodeOwners[0])
		assert.Equal(t, state.List_eligible, peerAcc1.GetList())

		peerAcc2, _ := v.accountsCacher.GetExistingPeer(nodeOwners[1])
		assert.Equal(t, state.List_eligible, peerAcc2.GetList())
	})

	t.Run("Node with low rating gets jailed", func(t *testing.T) {
		v := setupTest()

		nodeOwners := [][]byte{[]byte("owner1")}
		peerType := state.List_eligible.String()

		// Setup initial peer account with low rating
		peerAcc, _ := v.accountsCacher.LoadPeer(nodeOwners[0])
		peerAcc.SetTempRating(100000) // Low rating
		peerAcc.SetListAndIndex(state.List_eligible, 0)

		nodeForcedToRemain, err := v.SaveUpdatesForNodesMap(nodeOwners, peerType)

		assert.NoError(t, err)
		assert.False(t, nodeForcedToRemain)

		// Check that peer account was jailed
		peerAcc, _ = v.accountsCacher.GetExistingPeer(nodeOwners[0])
		assert.Equal(t, state.List_jailed, peerAcc.GetList())
	})

	t.Run("Error getting KApp", func(t *testing.T) {
		v := setupTest()
		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(address []byte) (state.KAppAccountHandler, error) {
			return nil, common.ErrNilTrie
		}

		nodeOwners := [][]byte{[]byte("owner1")}
		peerType := state.List_eligible.String()

		nodeForcedToRemain, err := v.SaveUpdatesForNodesMap(nodeOwners, peerType)

		assert.Error(t, err)
		assert.Equal(t, common.ErrNilTrie, err)
		assert.False(t, nodeForcedToRemain)
	})

	t.Run("Error getting validator", func(t *testing.T) {
		v := setupTest()
		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(address []byte) (state.KAppAccountHandler, error) {
			return &mock.KAppAccountHandlerStub{
				GetStorageCalled: func(key []byte) []byte {
					return make([]byte, 0)
				},
			}, nil
		}

		nodeOwners := [][]byte{[]byte("owner1")}
		peerType := state.List_eligible.String()

		nodeForcedToRemain, err := v.SaveUpdatesForNodesMap(nodeOwners, peerType)

		assert.Error(t, err)
		assert.Equal(t, common.ErrValidatorNotFound, err)
		assert.False(t, nodeForcedToRemain)
	})

	t.Run("Different peer types", func(t *testing.T) {
		v := setupTest()

		nodeOwners := [][]byte{[]byte("owner1")}
		tests := []struct {
			peerType    state.List
			currentList state.List
			expected    bool
		}{
			{state.List_eligible, state.List_elected, false},
			{state.List_waiting, state.List_elected, false},
			{state.List_elected, state.List_elected, false},
			{state.List_leaving, state.List_elected, false},
			{state.List_eligible, state.List_waiting, true},
			{state.List_waiting, state.List_waiting, false},
			{state.List_elected, state.List_waiting, true},
			{state.List_leaving, state.List_waiting, false},
		}
		for _, test := range tests {
			// Setup initial peer account
			peerAcc, _ := v.accountsCacher.LoadPeer(nodeOwners[0])
			peerAcc.SetListAndIndex(test.currentList, 0)

			nodeForcedToRemain, err := v.SaveUpdatesForNodesMap(nodeOwners, test.peerType.String())

			assert.NoError(t, err)
			assert.Equal(t, test.expected, nodeForcedToRemain)

			// Check that peer account was updated correctly
			peerAcc, _ = v.accountsCacher.GetExistingPeer(nodeOwners[0])
			assert.Equal(t, test.peerType, peerAcc.GetList())
		}
	})
}

func TestDecreaseTempRating(t *testing.T) {
	t.Parallel()

	setupTest := func() *validatorsKApp {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(address []byte) (state.KAppAccountHandler, error) {
			return &mock.KAppAccountHandlerStub{
				GetStorageCalled: func(key []byte) []byte {
					blsPubKey := strings.Replace(string(key), "VAL/", "", 1)
					data, _ := v.marshalizer.Marshal(&ValidatorData{BlsPubKey: []byte(blsPubKey)})
					return data
				},
			}, nil
		}

		// Setup mock rater
		v.rater = &mock.RaterMock{
			ComputeDecreaseProposerCalled: func(previous uint32, consecutiveMisses uint32) uint32 {
				return previous - 100 // Simple decrease for testing
			},
			ComputeDecreaseValidatorCalled: func(previous uint32) uint32 {
				return previous - 50 // Simple decrease for testing
			},
			GetChancesCalled: func(val uint32) uint32 {
				// mock results for jail validator
				if val == 0 {
					return 5
				}

				if val < 4000000 {
					return 0
				}

				return 10
			},
		}

		return v
	}

	t.Run("Decrease proposer rating", func(t *testing.T) {
		v := setupTest()
		validator := []byte("validator1")

		// Setup initial peer account
		peerAcc, _ := v.accountsCacher.LoadPeer(validator)
		peerAcc.SetTempRating(5000000)
		peerAcc.SetConsecutiveProposerMisses(0)

		err := v.DecreaseTempRating(validator, true)
		assert.NoError(t, err)

		updatedPeerAcc, _ := v.accountsCacher.GetExistingPeer(validator)
		assert.Equal(t, uint32(4999900), updatedPeerAcc.GetTempRating())
		assert.Equal(t, uint32(1), updatedPeerAcc.GetConsecutiveProposerMisses())
	})

	t.Run("Decrease validator rating", func(t *testing.T) {
		v := setupTest()
		validator := []byte("validator2")

		// Setup initial peer account
		peerAcc, _ := v.accountsCacher.LoadPeer(validator)
		peerAcc.SetTempRating(5000000)

		err := v.DecreaseTempRating(validator, false)
		assert.NoError(t, err)

		updatedPeerAcc, _ := v.accountsCacher.GetExistingPeer(validator)
		assert.Equal(t, uint32(4999950), updatedPeerAcc.GetTempRating())
	})

	t.Run("Jail validator due to low rating", func(t *testing.T) {
		v := setupTest()
		validator := []byte("validator3")

		// Setup initial peer account with low rating
		peerAcc, _ := v.accountsCacher.LoadPeer(validator)
		peerAcc.SetTempRating(1000050)
		peerAcc.SetListAndIndex(state.List_eligible, 0)

		err := v.DecreaseTempRating(validator, false)
		assert.NoError(t, err)

		updatedPeerAcc, _ := v.accountsCacher.GetExistingPeer(validator)
		assert.Equal(t, uint32(1000000), updatedPeerAcc.GetTempRating())
		assert.Equal(t, state.List_jailed, updatedPeerAcc.GetList())
	})

	t.Run("Error getting KApp", func(t *testing.T) {
		v := setupTest()

		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(address []byte) (state.KAppAccountHandler, error) {
			return nil, common.ErrNilTrie
		}

		err := v.DecreaseTempRating([]byte("validator"), true)
		assert.Error(t, err)
		assert.Equal(t, common.ErrNilTrie, err)
	})

	t.Run("Error getting peer account", func(t *testing.T) {
		v := setupTest()
		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = func(address []byte) (state.KAppAccountHandler, error) {
			return &mock.KAppAccountHandlerStub{
				GetStorageCalled: func(key []byte) []byte {
					return make([]byte, 0)
				},
			}, nil
		}

		err := v.DecreaseTempRating([]byte("validator"), true)
		assert.Error(t, err)
		assert.Equal(t, common.ErrValidatorNotFound, err)
	})

	t.Run("Error updating peer", func(t *testing.T) {
		v := setupTest()
		validator := []byte("validator4")

		// Setup initial peer account
		peerAcc, _ := v.accountsCacher.LoadPeer(validator)
		peerAcc.SetTempRating(5000000)

		// Mock UpdatePeer to return an error
		v.accountsCacher.(*mock.AccountsCacherStub).GetExistingPeerCalled = func(address []byte) (state.PeerAccountHandler, error) {
			return peerAcc, nil
		}
		v.accountsCacher.(*mock.AccountsCacherStub).UpdatePeerCalled = func(account state.AccountHandler) error {
			return errors.New("update peer error")
		}

		err := v.DecreaseTempRating(validator, true)
		assert.Error(t, err)
		assert.Equal(t, "update peer error", err.Error())
	})

	t.Run("Multiple consecutive proposer misses", func(t *testing.T) {
		v := setupTest()
		validator := []byte("validator5")

		// Setup initial peer account
		peerAcc, _ := v.accountsCacher.LoadPeer(validator)
		peerAcc.SetTempRating(5000000)
		peerAcc.SetConsecutiveProposerMisses(2)
		require.NoError(t, v.accountsCacher.UpdatePeer(peerAcc))

		err := v.DecreaseTempRating(validator, true)
		assert.NoError(t, err)

		updatedPeerAcc, _ := v.accountsCacher.GetExistingPeer(validator)
		assert.Equal(t, uint32(4999900), updatedPeerAcc.GetTempRating())
		assert.Equal(t, uint32(3), updatedPeerAcc.GetConsecutiveProposerMisses())
	})
}

func TestUpdateValidatorInfoOnSuccessfulBlock(t *testing.T) {
	t.Parallel()

	setupTest := func() *validatorsKApp {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		v.KAppController = &stub.KAppControllerStub{
			GetProposalControllerCalled: func() kapps.ActiveProposalController {
				return &mock.ProposalControllerStub{
					GetParameterUintCalled: func(param kapps.EnumParameter) uint64 {
						if param == kapps.EnumParameter_LeaderValidatorRewardsPercentage {
							return 3000 // 30% for leader, 70% for validators
						}
						return 0
					},
				}
			},
		}

		// Setup mock rater
		v.rater = &mock.RaterMock{
			ComputeIncreaseProposerCalled: func(previous uint32) uint32 {
				return previous + 100
			},
			ComputeIncreaseValidatorCalled: func(previous uint32) uint32 {
				return previous + 50
			},
		}

		return v
	}

	createMockValidators := func(count int, v *validatorsKApp) []sharding.Validator {
		validators := make([]sharding.Validator, count)
		for i := 0; i < count; i++ {
			validators[i] = &mock.ValidatorMock{
				PubKeyCalled: func() []byte {
					return []byte(fmt.Sprintf("validator%d", i))
				},
			}

			// initiate peer account
			peerAcc, _ := v.accountsCacher.LoadPeer(validators[i].PubKey())
			peerAcc.SetTempRating(startRating)

		}
		return validators
	}

	t.Run("All validators signed", func(t *testing.T) {
		v := setupTest()
		validatorList := createMockValidators(4, v)
		signingBitmap := []byte{0b11111111} // All validators signed
		accumulatedFees := int64(1000)

		err := v.UpdateValidatorInfoOnSuccessfulBlock(validatorList, signingBitmap, accumulatedFees)
		assert.NoError(t, err)

		// Check leader
		leaderAcc, _ := v.accountsCacher.GetExistingPeer(validatorList[0].PubKey())
		assert.Equal(t, uint32(1), leaderAcc.GetLeaderSuccessRate().NumSuccess)
		assert.Equal(t, uint32(0), leaderAcc.GetConsecutiveProposerMisses())
		assert.Equal(t, int64(301), leaderAcc.GetAccumulatedFees()) // 30% of 1000 + 1(rounding)
		assert.Equal(t, uint32(5000101), leaderAcc.GetTempRating()) // Assuming initial rating of 5000001

		// Check validators
		for i := 1; i < len(validatorList); i++ {
			validatorAcc, _ := v.accountsCacher.GetExistingPeer(validatorList[i].PubKey())
			assert.Equal(t, uint32(1), validatorAcc.GetValidatorSuccessRate().NumSuccess)
			assert.Equal(t, int64(233), validatorAcc.GetAccumulatedFees()) // (70% of 1000) / 3
			assert.Equal(t, uint32(5000051), validatorAcc.GetTempRating()) // Assuming initial rating of 5000001
		}
	})

	t.Run("Some validators didn't sign", func(t *testing.T) {
		v := setupTest()
		validatorList := createMockValidators(4, v)
		signingBitmap := []byte{0b00001011} // Leader and two validators signed
		accumulatedFees := int64(1000)
		missedValidatorIndex := 2

		err := v.UpdateValidatorInfoOnSuccessfulBlock(validatorList, signingBitmap, accumulatedFees)
		assert.NoError(t, err)

		// Check leader
		leaderAcc, _ := v.accountsCacher.GetExistingPeer(validatorList[0].PubKey())
		assert.Equal(t, uint32(1), leaderAcc.GetLeaderSuccessRate().NumSuccess)
		assert.Equal(t, int64(300), leaderAcc.GetAccumulatedFees())

		// Check signed validators
		for i := 1; i < 4; i++ {
			validatorAcc, _ := v.accountsCacher.GetExistingPeer(validatorList[i].PubKey())
			if i == missedValidatorIndex {
				// Check unsigned validator
				assert.Equal(t, uint32(1), validatorAcc.GetValidatorIgnoredSignaturesRate())
				assert.Equal(t, int64(0), validatorAcc.GetAccumulatedFees())
			} else {
				assert.Equal(t, uint32(1), validatorAcc.GetValidatorSuccessRate().NumSuccess)
				assert.Equal(t, int64(350), validatorAcc.GetAccumulatedFees()) // (70% of 1000) / 2
			}
		}
	})

	t.Run("Only leader signed", func(t *testing.T) {
		v := setupTest()
		validatorList := createMockValidators(4, v)
		signingBitmap := []byte{0b00000001} // Only leader signed
		accumulatedFees := int64(1000)

		err := v.UpdateValidatorInfoOnSuccessfulBlock(validatorList, signingBitmap, accumulatedFees)
		assert.NoError(t, err)

		// Check leader
		leaderAcc, _ := v.accountsCacher.GetExistingPeer(validatorList[0].PubKey())
		assert.Equal(t, uint32(1), leaderAcc.GetLeaderSuccessRate().NumSuccess)
		assert.Equal(t, int64(1000), leaderAcc.GetAccumulatedFees()) // Leader gets all fees

		// Check validators
		for i := 1; i < len(validatorList); i++ {
			validatorAcc, _ := v.accountsCacher.GetExistingPeer(validatorList[i].PubKey())
			assert.Equal(t, uint32(1), validatorAcc.GetValidatorIgnoredSignaturesRate())
			assert.Equal(t, int64(0), validatorAcc.GetAccumulatedFees())
		}
	})

	t.Run("Error loading peer account", func(t *testing.T) {
		v := setupTest()
		validatorList := createMockValidators(1, v)
		signingBitmap := []byte{0b00000001}
		accumulatedFees := int64(1000)

		v.accountsCacher.(*mock.AccountsCacherStub).LoadPeerCalled = func(key []byte) (state.PeerAccountHandler, error) {
			return nil, common.ErrNilTrie
		}

		err := v.UpdateValidatorInfoOnSuccessfulBlock(validatorList, signingBitmap, accumulatedFees)
		assert.Equal(t, common.ErrNilTrie, err)
	})
}

func TestUpdateValidatorInfoOnSuccessfulBlock_FeeSplit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		leaderPercent   uint64
		accumulatedFees int64
		leaderFees      int64
		validatorFees   int64
	}{
		{"30% leader gets the exact floor the float split lost", 3000, 90, 27, 63},
		{"60% leader default", 6000, 508001, 304801, 203200},
		{"leader percent above 100% is clamped to 100%", 12000, 90, 90, 0},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			v, validatorList := setupFeeSplitKApp(t, tc.leaderPercent, 2)

			err := v.UpdateValidatorInfoOnSuccessfulBlock(validatorList, []byte{0b00000011}, tc.accumulatedFees)
			require.NoError(t, err)

			leaderFees, validatorFees := feeSplitAccumulatedFees(t, v, validatorList)
			assert.Equal(t, tc.leaderFees, leaderFees)
			assert.Equal(t, tc.validatorFees, validatorFees)
		})
	}

	t.Run("non-signers get nothing and the signers share the rest", func(t *testing.T) {
		t.Parallel()

		v, validatorList := setupFeeSplitKApp(t, 6000, 5)
		accumulatedFees := int64(1001)

		// leader and validators 1, 3 and 4 signed; validator 2 did not
		err := v.UpdateValidatorInfoOnSuccessfulBlock(validatorList, []byte{0b00011011}, accumulatedFees)
		require.NoError(t, err)

		fees := make([]int64, len(validatorList))
		for i := range validatorList {
			acc, err := v.accountsCacher.GetExistingPeer(validatorList[i].PubKey())
			require.NoError(t, err)
			fees[i] = acc.GetAccumulatedFees()
		}

		// 40% of 1001 = 400.4 -> 400, over 3 signers = 133 each, leader keeps 1001 - 399
		assert.Equal(t, []int64{602, 133, 0, 133, 133}, fees)

		total := int64(0)
		for _, f := range fees {
			total += f
		}
		assert.Equal(t, accumulatedFees, total)
	})
}

// setupFeeSplitKApp returns a validators kApp with numPeers peers loaded (the first is the leader),
// the given LeaderValidatorRewardsPercentage and a rater that leaves ratings unchanged
func setupFeeSplitKApp(t *testing.T, leaderPercent uint64, numPeers int) (*validatorsKApp, []sharding.Validator) {
	v := setupValidatorsKApp(t)
	addFunctionalCacher(t, v)
	v.KAppController = &stub.KAppControllerStub{
		GetProposalControllerCalled: func() kapps.ActiveProposalController {
			return &mock.ProposalControllerStub{
				GetParameterUintCalled: func(param kapps.EnumParameter) uint64 {
					if param == kapps.EnumParameter_LeaderValidatorRewardsPercentage {
						return leaderPercent
					}
					return 0
				},
			}
		},
	}
	v.rater = &mock.RaterMock{
		ComputeIncreaseProposerCalled:  func(previous uint32) uint32 { return previous },
		ComputeIncreaseValidatorCalled: func(previous uint32) uint32 { return previous },
	}

	validatorList := make([]sharding.Validator, numPeers)
	for i := range validatorList {
		pk := []byte(fmt.Sprintf("validator%d", i))
		validatorList[i] = &mock.ValidatorMock{PubKeyCalled: func() []byte { return pk }}
		_, err := v.accountsCacher.LoadPeer(pk)
		require.NoError(t, err)
	}

	return v, validatorList
}

// feeSplitAccumulatedFees returns the accumulated fees of the leader and of the validator
func feeSplitAccumulatedFees(t *testing.T, v *validatorsKApp, validatorList []sharding.Validator) (int64, int64) {
	leaderAcc, err := v.accountsCacher.GetExistingPeer(validatorList[0].PubKey())
	require.NoError(t, err)
	validatorAcc, err := v.accountsCacher.GetExistingPeer(validatorList[1].PubKey())
	require.NoError(t, err)

	return leaderAcc.GetAccumulatedFees(), validatorAcc.GetAccumulatedFees()
}

// ratFloorValidatorFees is floor(fees * validatorPercent / (HundredPercent * numValidators)) computed
// with big.Rat, independently of the integer formula splitAccumulatedFees uses
func ratFloorValidatorFees(accumulatedFees int64, validatorPercent uint32, numValidators int64) int64 {
	share := new(big.Rat).SetFrac(
		new(big.Int).Mul(big.NewInt(accumulatedFees), big.NewInt(int64(validatorPercent))),
		big.NewInt(int64(core.HundredPercent)*numValidators),
	)
	return new(big.Int).Quo(share.Num(), share.Denom()).Int64()
}

// legacyFloatValidatorFees is the float64 split splitAccumulatedFees replaced
func legacyFloatValidatorFees(accumulatedFees int64, validatorPercent uint32, numValidators int64) int64 {
	parsedValidatorPercent := float64(validatorPercent) / float64(core.HundredPercent)
	return int64(float64(accumulatedFees) * parsedValidatorPercent / float64(numValidators))
}

func TestSplitAccumulatedFees(t *testing.T) {
	t.Parallel()

	t.Run("matches hand-computed splits", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			fees, leaderPercent, numValidators, leader, validator int64
		}{
			{90, 3000, 1, 27, 63},       // 63 exactly
			{100, 6000, 3, 61, 13},      // 40 / 3 = 13.33
			{9999, 6666, 2, 6667, 1666}, // 3333.67 -> 3333, / 2 = 1666.5
			{1, 0, 1, 0, 1},             // leader takes nothing
			{20000, 10000, 4, 20000, 0}, // leader takes everything
		}
		for _, tc := range tests {
			validatorPercent := core.HundredPercent - uint32(tc.leaderPercent)
			leader, validator, err := splitAccumulatedFees(tc.fees, validatorPercent, tc.numValidators)
			require.NoError(t, err)
			assert.Equal(t, tc.leader, leader, "fees=%d leader%%=%d validators=%d", tc.fees, tc.leaderPercent, tc.numValidators)
			assert.Equal(t, tc.validator, validator, "fees=%d leader%%=%d validators=%d", tc.fees, tc.leaderPercent, tc.numValidators)
		}
	})

	t.Run("matches the exact rational floor and conserves the total", func(t *testing.T) {
		t.Parallel()

		for _, leaderPercent := range []uint32{0, 3000, 6000, 6666, 7000, 10000} {
			validatorPercent := core.HundredPercent - leaderPercent
			for numValidators := int64(1); numValidators <= 5; numValidators++ {
				for fees := int64(0); fees <= 20000; fees++ {
					leader, validator, err := splitAccumulatedFees(fees, validatorPercent, numValidators)
					require.NoError(t, err)

					exact := ratFloorValidatorFees(fees, validatorPercent, numValidators)
					require.Equal(t, exact, validator, "fees=%d leader%%=%d validators=%d", fees, leaderPercent, numValidators)
					require.Equal(t, fees, leader+validator*numValidators)
				}
			}
		}
	})

	// The split is not fork-gated, so replaying history must give the same result as the float
	// split it replaced. LeaderValidatorRewardsPercentage has only ever been the 6000 genesis
	// default on mainnet and testnet, and a missing parameter reads as 0.
	t.Run("matches the legacy float split at the percentages the networks have used", func(t *testing.T) {
		t.Parallel()

		for _, leaderPercent := range []uint32{6000, 0} {
			validatorPercent := core.HundredPercent - leaderPercent
			for numValidators := int64(1); numValidators <= 100; numValidators++ {
				for fees := int64(0); fees <= 20000; fees++ {
					_, validator, err := splitAccumulatedFees(fees, validatorPercent, numValidators)
					require.NoError(t, err)
					require.Equal(t, legacyFloatValidatorFees(fees, validatorPercent, numValidators), validator,
						"fees=%d leader%%=%d validators=%d", fees, leaderPercent, numValidators)
				}

				// worst case for the float split: fees whose exact share sits 1/b below an integer,
				// where share = fees*a/b in lowest terms, up to 10^15 units (10^9 KLV) in one block
				numerator := big.NewInt(int64(validatorPercent))
				denominator := big.NewInt(int64(core.HundredPercent) * numValidators)
				gcd := new(big.Int).GCD(nil, nil, numerator, denominator)
				a := new(big.Int).Quo(numerator, gcd).Int64()
				b := new(big.Int).Quo(denominator, gcd).Int64()
				if b == 1 {
					continue
				}
				inverse := new(big.Int).ModInverse(big.NewInt(a%b), big.NewInt(b)).Int64()
				residue := (b - inverse) % b
				for scale := int64(1_000_000); scale <= 1_000_000_000_000_000; scale *= 10 {
					fees := scale/b*b + residue
					_, validator, err := splitAccumulatedFees(fees, validatorPercent, numValidators)
					require.NoError(t, err)
					require.Equal(t, legacyFloatValidatorFees(fees, validatorPercent, numValidators), validator,
						"fees=%d leader%%=%d validators=%d", fees, leaderPercent, numValidators)
				}
			}
		}
	})

	t.Run("fixes the float truncation at a 30% leader", func(t *testing.T) {
		t.Parallel()

		leader, validator, err := splitAccumulatedFees(90, 7000, 1)
		require.NoError(t, err)
		assert.Equal(t, int64(62), legacyFloatValidatorFees(90, 7000, 1))
		assert.Equal(t, int64(63), validator)
		assert.Equal(t, int64(27), leader)
	})

	t.Run("does not overflow on huge fees", func(t *testing.T) {
		t.Parallel()

		leader, validator, err := splitAccumulatedFees(math.MaxInt64, 7000, 3)
		require.NoError(t, err)

		expected := new(big.Int).Mul(big.NewInt(math.MaxInt64), big.NewInt(7000))
		expected.Quo(expected, big.NewInt(30000))
		assert.Equal(t, expected.Int64(), validator)
		assert.Equal(t, int64(math.MaxInt64), leader+validator*3)
	})
}

// TestProcessEconomicsEndOfEpoch_V1V2 tests epoch rewards distribution for both v1 and v2 modes
// V1 (EpochRewardsV2=false): rewards go directly to user account allowance
// V2 (EpochRewardsV2=true): rewards go to KApp pending rewards trie
func TestProcessEconomicsEndOfEpoch_V1V2(t *testing.T) {
	t.Parallel()

	setupTest := func() *validatorsKApp {
		v := setupValidatorsKApp(t)
		addFunctionalCacher(t, v)

		// Setup mock KAppController
		mockProposalController := &mock.ProposalControllerStub{
			GetParameterIntCalled: func(param kapps.EnumParameter) int64 {
				switch param {
				case kapps.EnumParameter_MinSelfDelegatedAmount:
					return 100000
				case kapps.EnumParameter_MinTotalDelegatedAmount:
					return 500000
				default:
					return 0
				}
			},
		}
		v.KAppController = &stub.KAppControllerStub{
			GetProposalControllerCalled: func() kapps.ActiveProposalController {
				return mockProposalController
			},
		}

		return v
	}

	createMockValidatorInfo := func(ownerAddress []byte, blsPubKey []byte) *state.ValidatorInfo {
		return &state.ValidatorInfo{
			PublicKey:    blsPubKey,
			OwnerAddress: ownerAddress,
			List:         string(state.List_eligible),
			TempRating:   5000000,
		}
	}

	kappStorage := func(storage map[string]any, v *validatorsKApp) {
		rawData := make(map[string][]byte)
		for key, value := range storage {
			data, _ := v.marshalizer.Marshal(value)
			rawData[key] = data
		}

		loadKApp := func(address []byte) (state.KAppAccountHandler, error) {
			return &mock.KAppAccountHandlerStub{
				GetStorageCalled: func(key []byte) []byte {
					return rawData[string(key)]
				},
				SetStorageCalled: func(key []byte, value []byte) error {
					rawData[string(key)] = value
					return nil
				},
			}, nil
		}
		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = loadKApp
		v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppUncachedCalled = loadKApp
	}

	// getRewards is a helper that retrieves rewards for an address based on fork mode
	getRewards := func(v *validatorsKApp, address []byte, isV2 bool) int64 {
		if isV2 {
			rewards, err := v.GetPendingRewards(address)
			if err != nil {
				return 0
			}
			return rewards
		}
		// V1: rewards in user account allowance
		userAcc, err := v.accountsCacher.LoadUser(address)
		if err != nil {
			return 0
		}
		return userAcc.GetAllowance()
	}

	// Common test fixtures
	validatorAddress := []byte("validator1")
	blsPubKey := []byte("blspubkey1")
	delegatorAddress := []byte("delegator1")
	const currentEpoch = uint32(10)

	// defaultStorageData creates the standard storage data for single validator tests
	defaultStorageData := func() map[string]any {
		return map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            200000,
						Address:          validatorAddress,
					},
					"bucket2": {
						DelegatedEpoch:   8,
						UndelegatedEpoch: math.MaxUint32,
						Value:            100000,
						Address:          delegatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     1000, // 10%
				SelfStake:      200000,
			},
		}
	}

	t.Run("V1 vs V2 - Single validator happy path", func(t *testing.T) {
		storageData := defaultStorageData()

		tests := []struct {
			name                    string
			epochRewardsV2          bool
			expectedValidatorReward int64
			expectedDelegatorReward int64
		}{
			{
				name:           "V1 - rewards to user allowance",
				epochRewardsV2: false,
				// Validator: 2/3 of rewards (200k/300k) + 10% commission = 666666 + 33333 = 699999
				// Plus remaining fees (1): 700000
				expectedValidatorReward: 700000,
				// Delegator: 1/3 of rewards (100k/300k) - 10% commission = 333333 - 33333 = 300000
				expectedDelegatorReward: 300000,
			},
			{
				name:           "V2 - rewards to KApp pending trie",
				epochRewardsV2: true,
				// Same distribution but stored in KApp trie
				expectedValidatorReward: 700000,
				expectedDelegatorReward: 300000,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				kappStorage(storageData, v)

				// Set accumulated fees
				peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.AddToAccumulatedFees(1000000)

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				// Verify rewards distribution
				validatorReward := getRewards(v, validatorAddress, tc.epochRewardsV2)
				delegatorReward := getRewards(v, delegatorAddress, tc.epochRewardsV2)

				assert.Equal(t, tc.expectedValidatorReward, validatorReward,
					"validator reward mismatch for %s", tc.name)
				assert.Equal(t, tc.expectedDelegatorReward, delegatorReward,
					"delegator reward mismatch for %s", tc.name)

				// Verify validator state updates (same for both v1 and v2)
				kappHandler, err := v.getKApp()
				require.NoError(t, err)
				updatedValidator, _ := v.getValidator(kappHandler, validatorAddress)
				assert.True(t, updatedValidator.SelfStaked)
				assert.False(t, updatedValidator.Jailed)
				assert.Equal(t, int64(1000000), updatedValidator.TotalRewards)
			})
		}
	})

	t.Run("V1 vs V2 - Zero accumulated fees", func(t *testing.T) {
		storageData := map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            200000,
						Address:          validatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     1000,
				SelfStake:      200000,
			},
		}

		tests := []struct {
			name           string
			epochRewardsV2 bool
		}{
			{name: "V1 - zero fees", epochRewardsV2: false},
			{name: "V2 - zero fees", epochRewardsV2: true},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				kappStorage(storageData, v)
				// No fees accumulated

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				// Verify no rewards distributed
				validatorReward := getRewards(v, validatorAddress, tc.epochRewardsV2)
				assert.Equal(t, int64(0), validatorReward)
			})
		}
	})

	t.Run("V1 vs V2 - Maximum commission (100%)", func(t *testing.T) {
		storageData := map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            200000,
						Address:          validatorAddress,
					},
					"bucket2": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            100000,
						Address:          delegatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     10000, // 100% commission
				SelfStake:      200000,
			},
		}

		tests := []struct {
			name                    string
			epochRewardsV2          bool
			expectedValidatorReward int64
			expectedDelegatorReward int64
		}{
			{
				name:                    "V1 - max commission",
				epochRewardsV2:          false,
				expectedValidatorReward: 1000000, // All rewards go to validator
				expectedDelegatorReward: 0,       // Delegator gets nothing
			},
			{
				name:                    "V2 - max commission",
				epochRewardsV2:          true,
				expectedValidatorReward: 1000000,
				expectedDelegatorReward: 0,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				kappStorage(storageData, v)

				peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.AddToAccumulatedFees(1000000)

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				validatorReward := getRewards(v, validatorAddress, tc.epochRewardsV2)
				delegatorReward := getRewards(v, delegatorAddress, tc.epochRewardsV2)

				assert.Equal(t, tc.expectedValidatorReward, validatorReward)
				assert.Equal(t, tc.expectedDelegatorReward, delegatorReward)
			})
		}
	})

	t.Run("V1 vs V2 - Remaining fees distribution", func(t *testing.T) {
		storageData := map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            200000,
						Address:          validatorAddress,
					},
					"bucket2": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            100000,
						Address:          delegatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     1000, // 10%
				SelfStake:      200000,
			},
		}

		tests := []struct {
			name                    string
			epochRewardsV2          bool
			enableSmartContracts    bool
			expectedValidatorReward int64
			expectedDelegatorReward int64
		}{
			{
				name:                    "V1 - with smart contracts (remaining fees to validator)",
				epochRewardsV2:          false,
				enableSmartContracts:    true,
				expectedValidatorReward: 700001, // 700000 + 1 remaining
				expectedDelegatorReward: 300000,
			},
			{
				name:                    "V1 - without smart contracts",
				epochRewardsV2:          false,
				enableSmartContracts:    false,
				expectedValidatorReward: 700000, // No remaining fees added
				expectedDelegatorReward: 300000,
			},
			{
				name:                    "V2 - with smart contracts (remaining fees to validator)",
				epochRewardsV2:          true,
				enableSmartContracts:    true,
				expectedValidatorReward: 700001,
				expectedDelegatorReward: 300000,
			},
			{
				name:                    "V2 - without smart contracts",
				epochRewardsV2:          true,
				enableSmartContracts:    false,
				expectedValidatorReward: 700000,
				expectedDelegatorReward: 300000,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2
				v.forkController.(*mock.ForkControllerStub).EnableSmartContractsValue = tc.enableSmartContracts

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				kappStorage(storageData, v)

				peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.AddToAccumulatedFees(1000001) // Odd number to create remaining fees

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				validatorReward := getRewards(v, validatorAddress, tc.epochRewardsV2)
				delegatorReward := getRewards(v, delegatorAddress, tc.epochRewardsV2)

				assert.Equal(t, tc.expectedValidatorReward, validatorReward,
					"validator reward mismatch for %s", tc.name)
				assert.Equal(t, tc.expectedDelegatorReward, delegatorReward,
					"delegator reward mismatch for %s", tc.name)
			})
		}
	})

	t.Run("V1 vs V2 - Multiple validators", func(t *testing.T) {
		validator2Address := []byte("validator2")
		blsPubKey2 := []byte("blspubkey2")

		storageData := map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            200000,
						Address:          validatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     1000,
				SelfStake:      200000,
			},
			"VALB/validator2": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            400000,
						Address:          validator2Address,
					},
				},
			},
			"VAL/validator2": &ValidatorData{
				BlsPubKey:      blsPubKey2,
				RewardsAddress: validator2Address,
				Commission:     2000, // 20%
				SelfStake:      400000,
			},
		}

		tests := []struct {
			name                     string
			epochRewardsV2           bool
			expectedValidator1Reward int64
			expectedValidator2Reward int64
		}{
			{
				name:                     "V1 - multiple validators",
				epochRewardsV2:           false,
				expectedValidator1Reward: 1000000, // 100% of 1M (only self-staked)
				expectedValidator2Reward: 2000000, // 100% of 2M (only self-staked)
			},
			{
				name:                     "V2 - multiple validators",
				epochRewardsV2:           true,
				expectedValidator1Reward: 1000000,
				expectedValidator2Reward: 2000000,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					{
						PublicKey:    blsPubKey,
						OwnerAddress: validatorAddress,
						List:         string(state.List_eligible),
						TempRating:   5000000,
					},
					{
						PublicKey:    blsPubKey2,
						OwnerAddress: validator2Address,
						List:         string(state.List_waiting),
						TempRating:   5000000,
					},
				}

				kappStorage(storageData, v)

				peerAcc1, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc1.AddToAccumulatedFees(1000000)
				peerAcc1.SetList(state.List_eligible)

				peerAcc2, _ := v.accountsCacher.LoadPeer(blsPubKey2)
				peerAcc2.AddToAccumulatedFees(2000000)
				peerAcc2.SetList(state.List_waiting)

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				validator1Reward := getRewards(v, validatorAddress, tc.epochRewardsV2)
				validator2Reward := getRewards(v, validator2Address, tc.epochRewardsV2)

				assert.Equal(t, tc.expectedValidator1Reward, validator1Reward)
				assert.Equal(t, tc.expectedValidator2Reward, validator2Reward)
			})
		}
	})

	t.Run("V1 vs V2 - Accumulated rewards across epochs", func(t *testing.T) {
		storageData := map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            200000,
						Address:          validatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     0, // No commission for simplicity
				SelfStake:      200000,
			},
		}

		tests := []struct {
			name                           string
			epochRewardsV2                 bool
			expectedRewardAfterFirstEpoch  int64
			expectedRewardAfterSecondEpoch int64
		}{
			{
				name:                           "V1 - accumulates in allowance",
				epochRewardsV2:                 false,
				expectedRewardAfterFirstEpoch:  500000,
				expectedRewardAfterSecondEpoch: 1000000,
			},
			{
				name:                           "V2 - accumulates in pending rewards",
				epochRewardsV2:                 true,
				expectedRewardAfterFirstEpoch:  500000,
				expectedRewardAfterSecondEpoch: 1000000,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					{
						PublicKey:    blsPubKey,
						OwnerAddress: validatorAddress,
						List:         string(state.List_eligible),
						TempRating:   5000000,
					},
				}

				kappStorage(storageData, v)

				// First epoch
				peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.AddToAccumulatedFees(500000)

				err := v.ProcessEconomicsEndOfEpoch(10, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				rewardAfterFirst := getRewards(v, validatorAddress, tc.epochRewardsV2)
				assert.Equal(t, tc.expectedRewardAfterFirstEpoch, rewardAfterFirst)

				// Second epoch - reload peer account (it was reset)
				peerAcc, _ = v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.AddToAccumulatedFees(500000)

				err = v.ProcessEconomicsEndOfEpoch(11, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				rewardAfterSecond := getRewards(v, validatorAddress, tc.epochRewardsV2)
				assert.Equal(t, tc.expectedRewardAfterSecondEpoch, rewardAfterSecond)
			})
		}
	})

	t.Run("V2 - Verify pending rewards storage mechanism", func(t *testing.T) {
		v := setupTest()
		v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = true

		storageData := defaultStorageData()

		validatorInfos := []*state.ValidatorInfo{
			createMockValidatorInfo(validatorAddress, blsPubKey),
		}

		kappStorage(storageData, v)

		peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
		peerAcc.AddToAccumulatedFees(1000000)

		err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
		assert.NoError(t, err)

		// V2 specific: Verify rewards are in KApp trie, NOT in user account
		validatorPendingRewards, err := v.GetPendingRewards(validatorAddress)
		assert.NoError(t, err)
		assert.Equal(t, int64(700000), validatorPendingRewards)

		delegatorPendingRewards, err := v.GetPendingRewards(delegatorAddress)
		assert.NoError(t, err)
		assert.Equal(t, int64(300000), delegatorPendingRewards)

		// Verify user accounts have NO allowance in V2 (rewards not directly added)
		validatorUserAcc, _ := v.accountsCacher.LoadUser(validatorAddress)
		assert.Equal(t, int64(0), validatorUserAcc.GetAllowance(),
			"V2 should NOT add rewards to user allowance directly")

		delegatorUserAcc, _ := v.accountsCacher.LoadUser(delegatorAddress)
		assert.Equal(t, int64(0), delegatorUserAcc.GetAllowance(),
			"V2 should NOT add rewards to user allowance directly")
	})

	t.Run("V1 vs V2 - Undelegated buckets removal and rewards", func(t *testing.T) {
		delegator1Address := []byte("delegator1")
		delegator2Address := []byte("delegator2")

		// Setup: 3 buckets with different undelegation states
		// - bucket1: undelegated in epoch 9 (previous epoch) -> should be deleted, no rewards
		// - bucket2: undelegated in epoch 10 (current epoch) -> should be deleted, no rewards
		// - bucket3: still delegated (MaxUint32) -> should remain, receives rewards
		storageData := map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: 9, // Undelegated in previous epoch
						Value:            100000,
						Address:          delegator1Address,
					},
					"bucket2": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: 10, // Undelegated in current epoch
						Value:            200000,
						Address:          delegator2Address,
					},
					"bucket3": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32, // Still delegated
						Value:            300000,
						Address:          validatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     0, // No commission for simpler calculation
				SelfStake:      300000,
			},
		}

		tests := []struct {
			name                     string
			epochRewardsV2           bool
			expectedValidatorReward  int64
			expectedDelegator1Reward int64
			expectedDelegator2Reward int64
		}{
			{
				name:                     "V1 - undelegated buckets deleted, only active gets rewards",
				epochRewardsV2:           false,
				expectedValidatorReward:  1000000, // All rewards (only active bucket)
				expectedDelegator1Reward: 0,       // Undelegated, no rewards
				expectedDelegator2Reward: 0,       // Undelegated, no rewards
			},
			{
				name:                     "V2 - undelegated buckets deleted, only active gets rewards",
				epochRewardsV2:           true,
				expectedValidatorReward:  1000000,
				expectedDelegator1Reward: 0,
				expectedDelegator2Reward: 0,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				kappStorage(storageData, v)

				peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.AddToAccumulatedFees(1000000)

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				// Verify undelegated buckets are removed (same for V1 and V2)
				kappHandler, err := v.getKApp()
				require.NoError(t, err)
				updatedBuckets, err := v.getValidatorBuckets(kappHandler, validatorAddress)
				require.NoError(t, err)

				assert.Len(t, updatedBuckets.Buckets, 1, "only 1 bucket should remain")
				assert.NotContains(t, updatedBuckets.Buckets, "bucket1", "bucket1 should be deleted")
				assert.NotContains(t, updatedBuckets.Buckets, "bucket2", "bucket2 should be deleted")
				assert.Contains(t, updatedBuckets.Buckets, "bucket3", "bucket3 should remain")

				// Verify rewards distribution
				validatorReward := getRewards(v, validatorAddress, tc.epochRewardsV2)
				delegator1Reward := getRewards(v, delegator1Address, tc.epochRewardsV2)
				delegator2Reward := getRewards(v, delegator2Address, tc.epochRewardsV2)

				assert.Equal(t, tc.expectedValidatorReward, validatorReward,
					"validator should receive all rewards as only active delegation")
				assert.Equal(t, tc.expectedDelegator1Reward, delegator1Reward,
					"delegator1 should not receive rewards (undelegated)")
				assert.Equal(t, tc.expectedDelegator2Reward, delegator2Reward,
					"delegator2 should not receive rewards (undelegated)")
			})
		}
	})

	t.Run("V1 vs V2 - Delegation and undelegation same epoch", func(t *testing.T) {
		// Setup: bucket delegated and undelegated in the same epoch should be removed
		// and should not receive any rewards
		storageData := map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   10, // Delegated in current epoch
						UndelegatedEpoch: 10, // Undelegated in current epoch
						Value:            100000,
						Address:          delegatorAddress,
					},
					"bucket2": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32, // Still delegated
						Value:            200000,
						Address:          validatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     0,
				SelfStake:      200000,
			},
		}

		tests := []struct {
			name                    string
			epochRewardsV2          bool
			expectedValidatorReward int64
			expectedDelegatorReward int64
		}{
			{
				name:                    "V1 - same epoch delegate/undelegate removed",
				epochRewardsV2:          false,
				expectedValidatorReward: 1000000, // All rewards
				expectedDelegatorReward: 0,
			},
			{
				name:                    "V2 - same epoch delegate/undelegate removed",
				epochRewardsV2:          true,
				expectedValidatorReward: 1000000,
				expectedDelegatorReward: 0,
			},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				kappStorage(storageData, v)

				peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.AddToAccumulatedFees(1000000)

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				// Verify bucket1 (same epoch delegate/undelegate) is removed
				kappHandler, err := v.getKApp()
				require.NoError(t, err)
				updatedBuckets, err := v.getValidatorBuckets(kappHandler, validatorAddress)
				require.NoError(t, err)

				assert.Len(t, updatedBuckets.Buckets, 1)
				assert.NotContains(t, updatedBuckets.Buckets, "bucket1",
					"bucket delegated and undelegated in same epoch should be removed")
				assert.Contains(t, updatedBuckets.Buckets, "bucket2")

				// Verify rewards
				validatorReward := getRewards(v, validatorAddress, tc.epochRewardsV2)
				delegatorReward := getRewards(v, delegatorAddress, tc.epochRewardsV2)

				assert.Equal(t, tc.expectedValidatorReward, validatorReward)
				assert.Equal(t, tc.expectedDelegatorReward, delegatorReward,
					"delegator should not receive rewards (same epoch undelegate)")
			})
		}
	})

	t.Run("V1 vs V2 - Validator gets jailed", func(t *testing.T) {
		storageData := defaultStorageData()

		tests := []struct {
			name           string
			epochRewardsV2 bool
		}{
			{name: "V1 - validator jailed", epochRewardsV2: false},
			{name: "V2 - validator jailed", epochRewardsV2: true},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				kappStorage(storageData, v)

				peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.AddToAccumulatedFees(1000000)
				peerAcc.SetList(state.List_jailed) // Peer is jailed

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				// Verify validator is marked as jailed
				kappHandler, err := v.getKApp()
				require.NoError(t, err)
				updatedValidator, err := v.getValidator(kappHandler, validatorAddress)
				require.NoError(t, err)
				assert.True(t, updatedValidator.Jailed)
				assert.Equal(t, currentEpoch, updatedValidator.JailedEpoch)
				assert.Equal(t, uint32(1), updatedValidator.NumJailed)
			})
		}
	})

	t.Run("V1 vs V2 - Validator becomes inactive due to low self stake", func(t *testing.T) {
		tests := []struct {
			name           string
			epochRewardsV2 bool
		}{
			{name: "V1 - low self stake becomes inactive", epochRewardsV2: false},
			{name: "V2 - low self stake becomes inactive", epochRewardsV2: true},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				storageData := map[string]any{
					"VALB/validator1": &PeerData{
						Buckets: map[string]*PeerBucket{
							"bucket1": {
								DelegatedEpoch:   5,
								UndelegatedEpoch: math.MaxUint32,
								Value:            50000, // Below minSelfDelegated
								Address:          validatorAddress,
							},
						},
					},
					"VAL/validator1": &ValidatorData{
						BlsPubKey:      blsPubKey,
						RewardsAddress: validatorAddress,
						Commission:     1000,
						SelfStake:      50000, // Below minSelfDelegated (100000)
					},
				}

				kappStorage(storageData, v)

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				// Verify validator becomes inactive
				updatedPeerAcc, _ := v.loadPeerAccount(blsPubKey)
				assert.Equal(t, state.List_inactive, updatedPeerAcc.GetList())
			})
		}
	})

	t.Run("V1 vs V2 - Validator becomes eligible", func(t *testing.T) {
		storageData := map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            600000, // Above minTotalDelegatedAmount
						Address:          validatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     1000,
				SelfStake:      600000, // Above minSelfDelegatedAmount
			},
		}

		tests := []struct {
			name           string
			epochRewardsV2 bool
		}{
			{name: "V1 - waiting becomes eligible", epochRewardsV2: false},
			{name: "V2 - waiting becomes eligible", epochRewardsV2: true},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				kappStorage(storageData, v)

				peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.SetList(state.List_waiting) // Start as waiting

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				// Verify validator becomes eligible
				updatedPeerAcc, _ := v.loadPeerAccount(blsPubKey)
				assert.Equal(t, state.List_eligible, updatedPeerAcc.GetList())
			})
		}
	})

	t.Run("V1 vs V2 - Jailed validator gets unjailed", func(t *testing.T) {
		// Validator data has Jailed=true, but peer account is NOT jailed
		// This means validator should be unjailed
		storageData := map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            200000,
						Address:          validatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     1000,
				SelfStake:      200000,
				Jailed:         true, // Validator data says jailed
				JailedEpoch:    5,
			},
		}

		tests := []struct {
			name           string
			epochRewardsV2 bool
		}{
			{name: "V1 - jailed validator unjailed", epochRewardsV2: false},
			{name: "V2 - jailed validator unjailed", epochRewardsV2: true},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				kappStorage(storageData, v)

				peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.SetList(state.List_eligible) // Peer is NOT jailed

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				// Verify validator is unjailed
				kappHandler, _ := v.getKApp()
				updatedValidator, _ := v.getValidator(kappHandler, validatorAddress)
				assert.False(t, updatedValidator.Jailed)
				assert.Equal(t, uint32(math.MaxUint32), updatedValidator.JailedEpoch)
			})
		}
	})

	t.Run("V1 vs V2 - Validator remains jailed", func(t *testing.T) {
		// Both validator data and peer account are jailed
		storageData := map[string]any{
			"VALB/validator1": &PeerData{
				Buckets: map[string]*PeerBucket{
					"bucket1": {
						DelegatedEpoch:   5,
						UndelegatedEpoch: math.MaxUint32,
						Value:            200000,
						Address:          validatorAddress,
					},
				},
			},
			"VAL/validator1": &ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				Commission:     1000,
				SelfStake:      200000,
				Jailed:         true,
				JailedEpoch:    5,
			},
		}

		tests := []struct {
			name           string
			epochRewardsV2 bool
		}{
			{name: "V1 - validator remains jailed", epochRewardsV2: false},
			{name: "V2 - validator remains jailed", epochRewardsV2: true},
		}

		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				v := setupTest()
				v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = tc.epochRewardsV2

				validatorInfos := []*state.ValidatorInfo{
					createMockValidatorInfo(validatorAddress, blsPubKey),
				}

				kappStorage(storageData, v)

				peerAcc, _ := v.accountsCacher.LoadPeer(blsPubKey)
				peerAcc.SetList(state.List_jailed) // Peer is also jailed

				err := v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
				assert.NoError(t, err)

				// Verify validator remains jailed
				kappHandler, _ := v.getKApp()
				updatedValidator, _ := v.getValidator(kappHandler, validatorAddress)
				assert.True(t, updatedValidator.Jailed)
				assert.Equal(t, uint32(5), updatedValidator.JailedEpoch) // Original jailed epoch preserved
			})
		}
	})

}

// TestProcessEconomicsEndOfEpoch_PropagatesPerValidatorError pins the two lines this
// package's ProcessEconomicsEndOfEpochV1/V2 loops had zero coverage on: the `return err`
// bodies that surface a single validator's processing failure from the whole epoch call,
// for both fork versions. A peer-account load failure (used here as a concrete, easy to
// trigger error) must abort the epoch call instead of being silently skipped.
func TestProcessEconomicsEndOfEpoch_PropagatesPerValidatorError(t *testing.T) {
	t.Parallel()

	validatorAddress := []byte("validator1")
	blsPubKey := []byte("blspubkey1")
	const currentEpoch = uint32(10)
	loadPeerErr := errors.New("peer load failed")

	for _, isV2 := range []bool{false, true} {
		t.Run(fmt.Sprintf("V2=%t", isV2), func(t *testing.T) {
			v := setupValidatorsKApp(t)
			addFunctionalCacher(t, v)
			v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = isV2
			v.KAppController = &stub.KAppControllerStub{
				GetProposalControllerCalled: func() kapps.ActiveProposalController {
					return &mock.ProposalControllerStub{}
				},
			}

			rawData := make(map[string][]byte)
			data, err := v.marshalizer.Marshal(&ValidatorData{
				BlsPubKey:      blsPubKey,
				RewardsAddress: validatorAddress,
				SelfStake:      200000,
			})
			require.NoError(t, err)
			rawData["VAL/"+string(validatorAddress)] = data
			loadKApp := func(address []byte) (state.KAppAccountHandler, error) {
				return &mock.KAppAccountHandlerStub{
					GetStorageCalled: func(key []byte) []byte { return rawData[string(key)] },
					SetStorageCalled: func(key []byte, value []byte) error {
						rawData[string(key)] = value
						return nil
					},
				}, nil
			}
			v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppCalled = loadKApp
			v.accountsCacher.(*mock.AccountsCacherStub).LoadKAppUncachedCalled = loadKApp
			v.accountsCacher.(*mock.AccountsCacherStub).LoadPeerCalled = func(peer []byte) (state.PeerAccountHandler, error) {
				return nil, loadPeerErr
			}

			validatorInfos := []*state.ValidatorInfo{
				{PublicKey: blsPubKey, OwnerAddress: validatorAddress, List: string(state.List_eligible)},
			}

			err = v.ProcessEconomicsEndOfEpoch(currentEpoch, validatorInfos, kapp.ElectionParams{})
			require.ErrorIs(t, err, loadPeerErr)
		})
	}
}

func TestV2CommissionBigIntHandlesOverflow(t *testing.T) {
	rewardsAddr := makeAddress("rewards-address")
	delegatorAddr := makeAddress("delegator-1")
	const delegatedAmount int64 = 1_000_000

	run := func(t *testing.T, accumulatedFees int64, commission uint32) map[string]int64 {
		require.Less(t, accumulatedFees*int64(commission), int64(0),
			"scenario must be in the int64 overflow regime so it exercises the fix")

		args := createMockArgs()
		v, err := NewValidatorKApp(args)
		require.NoError(t, err)
		v.forkController.(*mock.ForkControllerStub).EnableSmartContractsValue = true

		val := &ValidatorData{
			RewardsAddress: rewardsAddr,
			Commission:     commission,
		}
		accumulatedDelegations := map[string]int64{
			string(delegatorAddr): delegatedAmount,
		}

		return v.calculateDelegationRewardsV2(val, accumulatedFees, accumulatedDelegations, delegatedAmount)
	}

	sumOf := func(m map[string]int64) int64 {
		var sum int64
		for _, amt := range m {
			sum += amt
		}
		return sum
	}

	t.Run("FullRateCommission", func(t *testing.T) {
		accumulatedFees := int64(1_000_000_000_000_000)
		local := run(t, accumulatedFees, uint32(core.HundredPercent))

		require.Equal(t, accumulatedFees, local[string(rewardsAddr)],
			"full-rate commission must equal accumulatedFees with big.Int, not overflow negative")
		require.GreaterOrEqual(t, local[string(rewardsAddr)], int64(0),
			"commission must not be negative")
		require.Equal(t, accumulatedFees, sumOf(local),
			"distribution must telescope to accumulatedFees")
	})

	t.Run("PartialRateExercisesDistribution", func(t *testing.T) {
		accumulatedFees := int64(2_000_000_000_000_000)
		commission := uint32(core.HundredPercent / 2)
		local := run(t, accumulatedFees, commission)

		commissionEntry := local[string(rewardsAddr)]
		delegatorEntry := local[string(delegatorAddr)]

		require.GreaterOrEqual(t, commissionEntry, int64(0),
			"commission must not be negative")
		require.Greater(t, delegatorEntry, int64(0),
			"delegator share must be non-zero so the distribution path is genuinely exercised")
		require.LessOrEqual(t, commissionEntry, accumulatedFees,
			"commission must not exceed accumulatedFees")
		require.Equal(t, accumulatedFees, sumOf(local),
			"distribution must telescope to accumulatedFees through the delegator-share path")
	})
}

type electionTestValidator struct {
	name       string
	list       state.List
	selfStake  int64
	delegated  int64
	tempRating uint32
	jailed     bool
}

const (
	electionTestEpoch          = uint32(10)
	electionTestMinSelf        = int64(100000)
	electionTestMinTotal       = int64(500000)
	electionTestMinNodes       = uint32(5)
	electionTestNodesToShuffle = uint32(2)
	electionTestGoodRating     = uint32(5000000)
	electionTestLowRating      = uint32(500000)
)

var electionTestRewardsModes = []struct {
	name           string
	epochRewardsV2 bool
}{
	{name: "V1", epochRewardsV2: false},
	{name: "V2", epochRewardsV2: true},
}

func electionTestParams() kapp.ElectionParams {
	return kapp.ElectionParams{
		Randomness:     []byte("prev-rand-seed"),
		MinNodes:       electionTestMinNodes,
		NodesToShuffle: electionTestNodesToShuffle,
	}
}

func electionTestOwner(name string) []byte {
	return []byte("owner-" + name)
}

func electionTestKey(name string) []byte {
	return []byte("bls-" + name)
}

func electedBelowTotal(name string) electionTestValidator {
	return electionTestValidator{name: name, list: state.List_elected, selfStake: 200000, delegated: 300000, tempRating: electionTestGoodRating}
}

func electedBelowSelf(name string) electionTestValidator {
	return electionTestValidator{name: name, list: state.List_elected, selfStake: 50000, delegated: 600000, tempRating: electionTestGoodRating}
}

func electedQualified(name string) electionTestValidator {
	return electionTestValidator{name: name, list: state.List_elected, selfStake: 200000, delegated: 600000, tempRating: electionTestGoodRating}
}

func waitingQualified(name string) electionTestValidator {
	return electionTestValidator{name: name, list: state.List_waiting, selfStake: 200000, delegated: 600000, tempRating: electionTestGoodRating}
}

func namedValidators(prefix string, count int, build func(string) electionTestValidator) []electionTestValidator {
	validators := make([]electionTestValidator, count)
	for i := range validators {
		validators[i] = build(fmt.Sprintf("%s%d", prefix, i))
	}
	return validators
}

func electionTestNames(validators []electionTestValidator) []string {
	names := make([]string, len(validators))
	for i, val := range validators {
		names[i] = val.name
	}
	return names
}

func electionTestShuffledNames(names []string, randomness []byte) []string {
	keys := make([][]byte, len(names))
	nameByKey := make(map[string]string, len(names))
	for i, name := range names {
		keys[i] = electionTestKey(name)
		nameByKey[string(keys[i])] = name
	}

	shuffled := sharding.ShufflePublicKeys(keys, randomness)
	result := make([]string, len(shuffled))
	for i, key := range shuffled {
		result[i] = nameByKey[string(key)]
	}
	return result
}

func setupElectionTest(t *testing.T, epochRewardsV2 bool, validators []electionTestValidator) (*validatorsKApp, []*state.ValidatorInfo) {
	v := setupValidatorsKApp(t)
	addFunctionalCacher(t, v)
	v.forkController.(*mock.ForkControllerStub).EpochRewardsV2Value = epochRewardsV2

	proposalController := &mock.ProposalControllerStub{
		GetParameterIntCalled: func(param kapps.EnumParameter) int64 {
			switch param {
			case kapps.EnumParameter_MinSelfDelegatedAmount:
				return electionTestMinSelf
			case kapps.EnumParameter_MinTotalDelegatedAmount:
				return electionTestMinTotal
			default:
				return 0
			}
		},
	}
	v.KAppController = &stub.KAppControllerStub{
		GetProposalControllerCalled: func() kapps.ActiveProposalController {
			return proposalController
		},
	}

	rawData := make(map[string][]byte)
	validatorInfos := make([]*state.ValidatorInfo, 0, len(validators))
	for _, val := range validators {
		owner := electionTestOwner(val.name)
		key := electionTestKey(val.name)

		buckets, err := v.marshalizer.Marshal(&PeerData{
			Buckets: map[string]*PeerBucket{
				"bucket": {
					DelegatedEpoch:   5,
					UndelegatedEpoch: math.MaxUint32,
					Value:            val.delegated,
					Address:          owner,
				},
			},
		})
		require.NoError(t, err)
		rawData[string(v.validatorBucketsKey(owner))] = buckets

		data := &ValidatorData{
			BlsPubKey:      key,
			RewardsAddress: owner,
			SelfStake:      val.selfStake,
			JailedEpoch:    math.MaxUint32,
		}
		peerList := val.list
		if val.jailed {
			data.Jailed = true
			data.JailedEpoch = electionTestEpoch - 1
			peerList = state.List_jailed
		}
		encoded, err := v.marshalizer.Marshal(data)
		require.NoError(t, err)
		rawData[string(v.validatorKey(owner))] = encoded

		peerAcc, err := v.accountsCacher.LoadPeer(key)
		require.NoError(t, err)
		peerAcc.SetListAndIndex(peerList, 0)
		peerAcc.SetTempRating(val.tempRating)

		validatorInfos = append(validatorInfos, &state.ValidatorInfo{
			PublicKey:    key,
			OwnerAddress: owner,
			List:         val.list.String(),
			TempRating:   val.tempRating,
		})
	}

	loadKApp := func(_ []byte) (state.KAppAccountHandler, error) {
		return &mock.KAppAccountHandlerStub{
			GetStorageCalled: func(key []byte) []byte {
				return rawData[string(key)]
			},
			SetStorageCalled: func(key []byte, value []byte) error {
				rawData[string(key)] = value
				return nil
			},
		}, nil
	}
	cacher := v.accountsCacher.(*mock.AccountsCacherStub)
	cacher.LoadKAppCalled = loadKApp
	cacher.LoadKAppUncachedCalled = loadKApp

	return v, validatorInfos
}

func electionTestList(t *testing.T, v *validatorsKApp, name string) state.List {
	peerAcc, err := v.accountsCacher.GetExistingPeer(electionTestKey(name))
	require.NoError(t, err)
	return peerAcc.GetList()
}

func electionTestData(t *testing.T, v *validatorsKApp, name string) *ValidatorData {
	app, err := v.getKApp()
	require.NoError(t, err)
	data, err := v.getValidator(app, electionTestOwner(name))
	require.NoError(t, err)
	return data
}

func electionTestNotElected(t *testing.T, v *validatorsKApp, names []string) []string {
	result := make([]string, 0)
	for _, name := range names {
		if electionTestList(t, v, name) != state.List_elected {
			result = append(result, name)
		}
	}
	return result
}

func TestProcessEconomicsEndOfEpoch_ElectedBelowMinimumDemotedBeforeElectionRuleEpoch(t *testing.T) {
	t.Parallel()

	activation := electionTestEpoch + 1
	gates := []struct {
		name  string
		setup func(fc *mock.ForkControllerStub)
	}{
		{name: "gate disabled", setup: func(fc *mock.ForkControllerStub) { fc.FixAuditChangesV7Value = false }},
		{name: "activation after current epoch", setup: func(fc *mock.ForkControllerStub) {
			fc.FixAuditChangesV7Value = true
			fc.FixAuditChangesV7Epoch = &activation
		}},
	}

	for _, mode := range electionTestRewardsModes {
		for _, gate := range gates {
			t.Run(mode.name+" "+gate.name, func(t *testing.T) {
				elected := namedValidators("e", 5, electedBelowTotal)
				waiting := namedValidators("w", 3, waitingQualified)
				v, infos := setupElectionTest(t, mode.epochRewardsV2, append(elected, waiting...))
				gate.setup(v.forkController.(*mock.ForkControllerStub))

				require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, electionTestParams()))

				for _, name := range electionTestNames(elected) {
					assert.Equal(t, state.List_waiting, electionTestList(t, v, name), name)
					assert.True(t, electionTestData(t, v, name).Waiting, name)
				}
				for _, name := range electionTestNames(waiting) {
					assert.Equal(t, state.List_eligible, electionTestList(t, v, name), name)
				}
			})
		}
	}
}

func TestProcessEconomicsEndOfEpoch_ElectedBelowMinimumDemotedWithoutMinNodes(t *testing.T) {
	t.Parallel()

	for _, mode := range electionTestRewardsModes {
		t.Run(mode.name, func(t *testing.T) {
			elected := namedValidators("e", 5, electedBelowTotal)
			v, infos := setupElectionTest(t, mode.epochRewardsV2, elected)
			v.forkController.(*mock.ForkControllerStub).FixAuditChangesV7Value = true

			params := electionTestParams()
			params.MinNodes = 0
			require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, params))

			for _, name := range electionTestNames(elected) {
				assert.Equal(t, state.List_waiting, electionTestList(t, v, name), name)
				assert.True(t, electionTestData(t, v, name).Waiting, name)
			}
		})
	}
}

func TestProcessEconomicsEndOfEpoch_ElectedBelowMinimumKeepsSeatWithoutReplacement(t *testing.T) {
	t.Parallel()

	for _, mode := range electionTestRewardsModes {
		t.Run(mode.name, func(t *testing.T) {
			elected := namedValidators("e", 5, electedBelowTotal)
			waitingBelowSelf := electionTestValidator{name: "ws", list: state.List_waiting, selfStake: 50000, delegated: 600000, tempRating: electionTestGoodRating}
			eligibleBelowTotal := electionTestValidator{name: "et", list: state.List_eligible, selfStake: 200000, delegated: 300000, tempRating: electionTestGoodRating}
			v, infos := setupElectionTest(t, mode.epochRewardsV2, append(elected, waitingBelowSelf, eligibleBelowTotal))
			fc := v.forkController.(*mock.ForkControllerStub)
			activation := electionTestEpoch
			fc.FixAuditChangesV7Epoch = &activation

			require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, electionTestParams()))

			for _, name := range electionTestNames(elected) {
				assert.Equal(t, state.List_elected, electionTestList(t, v, name), name)
				assert.False(t, electionTestData(t, v, name).Waiting, name)
			}
			assert.Equal(t, state.List_inactive, electionTestList(t, v, "ws"))
			assert.Equal(t, state.List_waiting, electionTestList(t, v, "et"))
			assert.True(t, electionTestData(t, v, "et").Waiting)
		})
	}
}

func TestProcessEconomicsEndOfEpoch_ElectedDemotionsCappedByNodesToShuffle(t *testing.T) {
	t.Parallel()

	for _, mode := range electionTestRewardsModes {
		t.Run(mode.name, func(t *testing.T) {
			elected := namedValidators("e", 5, electedBelowTotal)
			waiting := namedValidators("w", 4, waitingQualified)
			v, infos := setupElectionTest(t, mode.epochRewardsV2, append(elected, waiting...))

			params := electionTestParams()
			require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, params))

			electedNames := electionTestNames(elected)
			expected := electionTestShuffledNames(electedNames, params.Randomness)[:electionTestNodesToShuffle]
			require.NotElementsMatch(t, electedNames[:electionTestNodesToShuffle], expected)
			require.NotElementsMatch(t, electedNames[len(electedNames)-int(electionTestNodesToShuffle):], expected)

			demoted := electionTestNotElected(t, v, electedNames)
			assert.ElementsMatch(t, expected, demoted)
			for _, name := range demoted {
				assert.Equal(t, state.List_waiting, electionTestList(t, v, name), name)
				assert.True(t, electionTestData(t, v, name).Waiting, name)
			}
			for _, name := range electionTestNames(waiting) {
				assert.Equal(t, state.List_eligible, electionTestList(t, v, name), name)
			}
		})
	}
}

func TestProcessEconomicsEndOfEpoch_ElectedDemotionsCappedBySpareReplacements(t *testing.T) {
	t.Parallel()

	for _, mode := range electionTestRewardsModes {
		t.Run(mode.name, func(t *testing.T) {
			elected := namedValidators("e", 5, electedBelowTotal)
			v, infos := setupElectionTest(t, mode.epochRewardsV2, append(elected, waitingQualified("w0")))

			params := electionTestParams()
			require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, params))

			electedNames := electionTestNames(elected)
			expected := electionTestShuffledNames(electedNames, params.Randomness)[:1]
			assert.Equal(t, expected, electionTestNotElected(t, v, electedNames))
			assert.Equal(t, state.List_eligible, electionTestList(t, v, "w0"))
		})
	}
}

func TestProcessEconomicsEndOfEpoch_JailedElectedSeatReducesDemotions(t *testing.T) {
	t.Parallel()

	for _, mode := range electionTestRewardsModes {
		t.Run(mode.name, func(t *testing.T) {
			jailed := electedBelowTotal("j0")
			jailed.jailed = true
			elected := namedValidators("e", 4, electedBelowTotal)
			waiting := namedValidators("w", 4, waitingQualified)
			validators := append([]electionTestValidator{jailed}, elected...)
			v, infos := setupElectionTest(t, mode.epochRewardsV2, append(validators, waiting...))

			params := electionTestParams()
			require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, params))

			electedNames := electionTestNames(elected)
			expected := electionTestShuffledNames(electedNames, params.Randomness)[:1]
			assert.Equal(t, expected, electionTestNotElected(t, v, electedNames))
			assert.Equal(t, state.List_jailed, electionTestList(t, v, "j0"))
		})
	}
}

func TestProcessEconomicsEndOfEpoch_DemotedElectedGetsListForMissedMinimum(t *testing.T) {
	t.Parallel()

	for _, mode := range electionTestRewardsModes {
		t.Run(mode.name, func(t *testing.T) {
			validators := []electionTestValidator{electedBelowSelf("s0"), electedBelowTotal("t0")}
			validators = append(validators, namedValidators("q", 3, electedQualified)...)
			validators = append(validators, namedValidators("w", 5, waitingQualified)...)
			v, infos := setupElectionTest(t, mode.epochRewardsV2, validators)

			require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, electionTestParams()))

			assert.Equal(t, state.List_inactive, electionTestList(t, v, "s0"))
			belowSelf := electionTestData(t, v, "s0")
			assert.False(t, belowSelf.Waiting)
			assert.False(t, belowSelf.SelfStaked)

			assert.Equal(t, state.List_waiting, electionTestList(t, v, "t0"))
			belowTotal := electionTestData(t, v, "t0")
			assert.True(t, belowTotal.Waiting)
			assert.True(t, belowTotal.SelfStaked)

			for _, name := range []string{"q0", "q1", "q2"} {
				assert.Equal(t, state.List_elected, electionTestList(t, v, name), name)
			}
		})
	}
}

func TestProcessEconomicsEndOfEpoch_ElectedMeetingMinimumsStayElected(t *testing.T) {
	t.Parallel()

	for _, mode := range electionTestRewardsModes {
		t.Run(mode.name, func(t *testing.T) {
			elected := namedValidators("q", 5, electedQualified)
			waiting := namedValidators("w", 3, waitingQualified)
			v, infos := setupElectionTest(t, mode.epochRewardsV2, append(elected, waiting...))

			require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, electionTestParams()))

			for _, name := range electionTestNames(elected) {
				assert.Equal(t, state.List_elected, electionTestList(t, v, name), name)
				assert.False(t, electionTestData(t, v, name).Waiting, name)
			}
			for _, name := range electionTestNames(waiting) {
				assert.Equal(t, state.List_eligible, electionTestList(t, v, name), name)
			}
		})
	}
}

func TestProcessEconomicsEndOfEpoch_LowRatedWaitingNotCountedAsReplacement(t *testing.T) {
	t.Parallel()

	for _, mode := range electionTestRewardsModes {
		t.Run(mode.name, func(t *testing.T) {
			elected := namedValidators("e", 5, electedBelowTotal)
			lowRated := namedValidators("l", 2, waitingQualified)
			for i := range lowRated {
				lowRated[i].tempRating = electionTestLowRating
			}
			validators := append(elected, lowRated...)
			v, infos := setupElectionTest(t, mode.epochRewardsV2, append(validators, waitingQualified("w0")))

			params := electionTestParams()
			require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, params))

			electedNames := electionTestNames(elected)
			expected := electionTestShuffledNames(electedNames, params.Randomness)[:1]
			assert.Equal(t, expected, electionTestNotElected(t, v, electedNames))
		})
	}
}

func TestProcessEconomicsEndOfEpoch_RepeatedValidatorInfoCountedOnce(t *testing.T) {
	t.Parallel()

	for _, mode := range electionTestRewardsModes {
		t.Run(mode.name, func(t *testing.T) {
			elected := namedValidators("e", 5, electedBelowTotal)
			v, infos := setupElectionTest(t, mode.epochRewardsV2, append(elected, waitingQualified("w0")))
			infos = append(infos, infos...)

			params := electionTestParams()
			require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, params))

			electedNames := electionTestNames(elected)
			expected := electionTestShuffledNames(electedNames, params.Randomness)[:1]
			assert.Equal(t, expected, electionTestNotElected(t, v, electedNames))
		})
	}
}

func TestProcessEconomicsEndOfEpoch_RevokedKeyEntryNotCounted(t *testing.T) {
	t.Parallel()

	for _, mode := range electionTestRewardsModes {
		for _, owner := range []string{"e0", "w0"} {
			t.Run(mode.name+" "+owner, func(t *testing.T) {
				elected := namedValidators("e", 5, electedBelowTotal)
				validators := append(elected, waitingQualified("w0"))
				params := electionTestParams()

				baseline, baselineInfos := setupElectionTest(t, mode.epochRewardsV2, validators)
				require.NoError(t, baseline.ProcessEconomicsEndOfEpoch(electionTestEpoch, baselineInfos, params))

				v, infos := setupElectionTest(t, mode.epochRewardsV2, validators)
				revokedName := owner + "-revoked"
				revokedAcc, err := v.accountsCacher.LoadPeer(electionTestKey(revokedName))
				require.NoError(t, err)
				revokedAcc.SetListAndIndex(state.List_elected, 0)
				revokedAcc.SetTempRating(electionTestGoodRating)
				infos = append(infos, &state.ValidatorInfo{
					PublicKey:       electionTestKey(revokedName),
					OwnerAddress:    electionTestOwner(owner),
					List:            state.List_elected.String(),
					TempRating:      electionTestGoodRating,
					IsPubKeyRevoked: true,
				})

				require.NoError(t, v.ProcessEconomicsEndOfEpoch(electionTestEpoch, infos, params))

				electedNames := electionTestNames(elected)
				expected := electionTestShuffledNames(electedNames, params.Randomness)[:1]
				require.Equal(t, expected, electionTestNotElected(t, baseline, electedNames))
				assert.Equal(t, expected, electionTestNotElected(t, v, electedNames))
				assert.Equal(t, state.List_eligible, electionTestList(t, v, "w0"))

				assert.Equal(t, state.List_elected, electionTestList(t, v, revokedName))
				revokedAfter, err := v.accountsCacher.GetExistingPeer(electionTestKey(revokedName))
				require.NoError(t, err)
				assert.Equal(t, electionTestGoodRating, revokedAfter.GetTempRating())
			})
		}
	}
}

func runElectionEpochBoundary(
	t *testing.T,
	epochRewardsV2 bool,
	validators []electionTestValidator,
	nodesToShuffle uint32,
	electionRuleActive bool,
) (int, *sharding.ResUpdateNodes, error) {
	v, infos := setupElectionTest(t, epochRewardsV2, validators)
	v.forkController.(*mock.ForkControllerStub).FixAuditChangesV7Value = electionRuleActive

	params := electionTestParams()
	params.NodesToShuffle = nodesToShuffle

	return processElectionEpochBoundary(t, v, electionTestEpoch, infos, params)
}

func processElectionEpochBoundary(
	t *testing.T,
	v *validatorsKApp,
	epoch uint32,
	infos []*state.ValidatorInfo,
	params kapp.ElectionParams,
) (int, *sharding.ResUpdateNodes, error) {
	require.NoError(t, v.ProcessEconomicsEndOfEpoch(epoch, infos, params))

	updated, err := v.ResetValidatorStatisticsAtNewEpoch(infos)
	require.NoError(t, err)

	elected := make([]sharding.Validator, 0)
	eligible := make([]sharding.Validator, 0)
	for _, info := range updated {
		val, err := sharding.NewValidator(info.OwnerAddress, info.PublicKey, sharding.DefaultSelectionChances, info.Index)
		require.NoError(t, err)

		switch info.List {
		case string(core.ElectedList):
			elected = append(elected, val)
		case string(core.EligibleList):
			eligible = append(eligible, val)
		}
	}

	shuffler, err := sharding.NewHashValidatorsShuffler(&sharding.NodesShufflerArgs{
		Nodes:                params.MinNodes,
		MaxNodesEnableConfig: []config.MaxNodesChangeConfig{{EpochEnable: 0, NodesToShuffle: params.NodesToShuffle}},
		ForkController:       v.forkController,
	})
	require.NoError(t, err)

	res, err := shuffler.UpdateNodeLists(sharding.ArgsUpdateNodes{
		Elected:  elected,
		Eligible: eligible,
		Rand:     params.Randomness,
		Epoch:    epoch,
	})

	return len(elected) + len(eligible), res, err
}

func TestEpochBoundaryKeepsElectedAndEligibleAtMinNodes(t *testing.T) {
	t.Parallel()

	lowRatedWaiting := func(name string) electionTestValidator {
		val := waitingQualified(name)
		val.tempRating = electionTestLowRating
		return val
	}
	jailedElected := func(name string) electionTestValidator {
		val := electedBelowTotal(name)
		val.jailed = true
		return val
	}
	concat := func(groups ...[]electionTestValidator) []electionTestValidator {
		result := make([]electionTestValidator, 0)
		for _, group := range groups {
			result = append(result, group...)
		}
		return result
	}

	scenarios := []struct {
		name           string
		validators     []electionTestValidator
		nodesToShuffle uint32
	}{
		{
			name:           "all elected below a minimum without replacements",
			validators:     namedValidators("e", 5, electedBelowTotal),
			nodesToShuffle: electionTestNodesToShuffle,
		},
		{
			name:           "all elected below a minimum with one replacement",
			validators:     concat(namedValidators("e", 5, electedBelowTotal), []electionTestValidator{waitingQualified("w0")}),
			nodesToShuffle: electionTestNodesToShuffle,
		},
		{
			name: "low rated waiting validators meeting the minimums",
			validators: concat(
				namedValidators("e", 5, electedBelowTotal),
				namedValidators("l", 2, lowRatedWaiting),
				[]electionTestValidator{waitingQualified("w0")},
			),
			nodesToShuffle: electionTestNodesToShuffle,
		},
		{
			name: "one jailed elected and several below a minimum",
			validators: concat(
				[]electionTestValidator{jailedElected("j0")},
				namedValidators("e", 4, electedBelowTotal),
				namedValidators("w", 4, waitingQualified),
			),
			nodesToShuffle: electionTestNodesToShuffle,
		},
		{
			name: "one jailed elected seat takes the only replacement",
			validators: concat(
				[]electionTestValidator{jailedElected("j0")},
				namedValidators("e", 4, electedBelowTotal),
				[]electionTestValidator{waitingQualified("w0")},
			),
			nodesToShuffle: electionTestNodesToShuffle,
		},
		{
			name: "mixed elected and waiting validators",
			validators: concat(
				[]electionTestValidator{electedBelowSelf("s0")},
				namedValidators("t", 2, electedBelowTotal),
				namedValidators("q", 2, electedQualified),
				[]electionTestValidator{
					waitingQualified("w0"),
					lowRatedWaiting("l0"),
					{name: "ws", list: state.List_waiting, selfStake: 50000, delegated: 600000, tempRating: electionTestGoodRating},
					{name: "et", list: state.List_eligible, selfStake: 200000, delegated: 300000, tempRating: electionTestGoodRating},
				},
			),
			nodesToShuffle: 3,
		},
	}

	for _, mode := range electionTestRewardsModes {
		for _, scenario := range scenarios {
			t.Run(mode.name+" "+scenario.name, func(t *testing.T) {
				previouslyElected := make([]string, 0)
				for _, val := range scenario.validators {
					if val.list == state.List_elected {
						previouslyElected = append(previouslyElected, string(electionTestKey(val.name)))
					}
				}

				listedWithRule, res, err := runElectionEpochBoundary(t, mode.epochRewardsV2, scenario.validators, scenario.nodesToShuffle, true)
				require.NoError(t, err)
				assert.GreaterOrEqual(t, listedWithRule, int(electionTestMinNodes))
				require.Len(t, res.Elected, int(electionTestMinNodes))

				newElected := make(map[string]struct{}, len(res.Elected))
				for _, val := range res.Elected {
					newElected[string(val.PubKey())] = struct{}{}
				}
				numGone := 0
				for _, key := range previouslyElected {
					if _, ok := newElected[key]; !ok {
						numGone++
					}
				}
				assert.LessOrEqual(t, numGone, int(scenario.nodesToShuffle))

				numListed, _, err := runElectionEpochBoundary(t, mode.epochRewardsV2, scenario.validators, scenario.nodesToShuffle, false)
				assert.ErrorIs(t, err, sharding.ErrSmallElectedListSize)
				assert.Less(t, numListed, int(electionTestMinNodes))
			})
		}
	}
}

func TestEpochBoundaryReplacesKeptElectedOnceAnOutsideValidatorQualifies(t *testing.T) {
	t.Parallel()

	keysOf := func(names []string) []string {
		keys := make([]string, len(names))
		for i, name := range names {
			keys[i] = string(electionTestKey(name))
		}
		return keys
	}
	electedKeys := func(res *sharding.ResUpdateNodes) []string {
		keys := make([]string, len(res.Elected))
		for i, val := range res.Elected {
			keys[i] = string(val.PubKey())
		}
		return keys
	}
	applyNodesConfig := func(t *testing.T, v *validatorsKApp, res *sharding.ResUpdateNodes) {
		for list, validators := range map[state.List][]sharding.Validator{state.List_elected: res.Elected, state.List_eligible: res.Eligible} {
			for _, val := range validators {
				peerAcc, err := v.loadPeerAccount(val.PubKey())
				require.NoError(t, err)
				peerAcc.SetList(list)
				require.NoError(t, v.accountsCacher.UpdatePeer(peerAcc))
			}
		}
	}
	currentInfos := func(t *testing.T, v *validatorsKApp, infos []*state.ValidatorInfo) []*state.ValidatorInfo {
		current := make([]*state.ValidatorInfo, len(infos))
		for i, info := range infos {
			peerAcc, err := v.loadPeerAccount(info.PublicKey)
			require.NoError(t, err)
			current[i] = &state.ValidatorInfo{
				PublicKey:    info.PublicKey,
				OwnerAddress: info.OwnerAddress,
				List:         peerAcc.GetList().String(),
				TempRating:   peerAcc.GetTempRating(),
			}
		}
		return current
	}

	for _, mode := range electionTestRewardsModes {
		t.Run(mode.name, func(t *testing.T) {
			elected := namedValidators("e", int(electionTestMinNodes), electedBelowSelf)
			outside := electionTestValidator{name: "o0", list: state.List_eligible, selfStake: 50000, delegated: 600000, tempRating: electionTestGoodRating}
			v, infos := setupElectionTest(t, mode.epochRewardsV2, append(elected, outside))
			v.forkController.(*mock.ForkControllerStub).FixAuditChangesV7Value = true
			params := electionTestParams()
			electedNames := electionTestNames(elected)

			_, res, err := processElectionEpochBoundary(t, v, electionTestEpoch, infos, params)
			require.NoError(t, err)
			assert.ElementsMatch(t, keysOf(electedNames), electedKeys(res))
			assert.Equal(t, state.List_inactive, electionTestList(t, v, outside.name))

			applyNodesConfig(t, v, res)
			app, err := v.getKApp()
			require.NoError(t, err)
			data, err := v.getValidator(app, electionTestOwner(outside.name))
			require.NoError(t, err)
			data.SelfStake = electionTestMinSelf
			require.NoError(t, v.setValidator(app, electionTestOwner(outside.name), data))

			_, res, err = processElectionEpochBoundary(t, v, electionTestEpoch+1, currentInfos(t, v, infos), params)
			require.NoError(t, err)
			replaced := electionTestShuffledNames(electedNames, params.Randomness)[0]
			stayed := make([]string, 0, len(electedNames))
			for _, name := range electedNames {
				if name != replaced {
					stayed = append(stayed, name)
				}
			}
			expectedElected := append(stayed, outside.name)
			assert.ElementsMatch(t, keysOf(expectedElected), electedKeys(res))
			assert.Equal(t, state.List_inactive, electionTestList(t, v, replaced))

			applyNodesConfig(t, v, res)
			_, res, err = processElectionEpochBoundary(t, v, electionTestEpoch+2, currentInfos(t, v, infos), params)
			require.NoError(t, err)
			assert.ElementsMatch(t, keysOf(expectedElected), electedKeys(res))
		})
	}
}
