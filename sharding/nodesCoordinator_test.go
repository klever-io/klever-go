package sharding

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"sync"
	"testing"

	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/hashing/sha256"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/sharding/mock"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func createDummyNodesList(nbNodes uint32, suffix string) []Validator {
	list := make([]Validator, 0)
	hasher := sha256.Sha256{}

	for j := uint32(0); j < nbNodes; j++ {
		pk := hasher.Compute(fmt.Sprintf("pk%s_%d", suffix, j))
		list = append(list, mock.NewValidatorMock(pk, pk, 1, DefaultSelectionChances))
	}

	return list
}

func isStringSubgroup(a []string, b []string) bool {
	var found bool
	for _, va := range a {
		found = false
		for _, vb := range b {
			if va == vb {
				found = true
				break
			}
		}
		if !found {
			return found
		}
	}

	return found
}

func createArguments() ArgNodesCoordinator {
	electedList := createDummyNodesList(4, "elected")
	eligibleList := createDummyNodesList(1, "eligible")

	epochStartSubscriber := &mock.EpochStartNotifierStub{}
	bootStorer := mock.NewStorerMock()

	shufflerArgs := &NodesShufflerArgs{
		Nodes:                10,
		MaxNodesEnableConfig: nil,
		ForkController:       &forkControllerStub{},
	}
	nodeShuffler, _ := NewHashValidatorsShuffler(shufflerArgs)

	arguments := ArgNodesCoordinator{
		ConsensusGroupSize:  4,
		Marshalizer:         &mock.MarshalizerMock{},
		Hasher:              &mock.HasherMock{},
		Shuffler:            nodeShuffler,
		EpochStartNotifier:  epochStartSubscriber,
		BootStorer:          bootStorer,
		ElectedNodes:        electedList,
		EligibleNodes:       eligibleList,
		SelfPublicKey:       []byte("test"),
		ConsensusGroupCache: &mock.NodesCoordinatorCacheMock{},
	}

	return arguments
}

func validatorsPubKeys(validators []Validator) []string {
	pKeys := make([]string, len(validators))
	for _, v := range validators {
		pKeys = append(pKeys, string(v.PubKey()))
	}

	return pKeys
}

//------- NewNodesCoordinator

func TestNewNodesCoordinator_NilHasherShouldErr(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	arguments.Hasher = nil
	ihgs, err := NewNodesCoordinator(arguments)

	require.Equal(t, ErrNilHasher, err)
	require.Nil(t, ihgs)
}

func TestNewNodesCoordinator_NilSelfPublicKeyShouldErr(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	arguments.SelfPublicKey = nil
	ihgs, err := NewNodesCoordinator(arguments)

	require.Equal(t, ErrNilPubKey, err)
	require.Nil(t, ihgs)
}

func TestNewNodesCoordinator_NilShufflerShouldErr(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	arguments.Shuffler = nil
	ihgs, err := NewNodesCoordinator(arguments)

	require.Equal(t, ErrNilShuffler, err)
	require.Nil(t, ihgs)
}

func TestNewIndexHashedNodesCoordinator_NilBootStorerShouldErr(t *testing.T) {
	arguments := createArguments()
	arguments.BootStorer = nil
	ihgs, err := NewNodesCoordinator(arguments)

	require.Equal(t, ErrNilBootStorer, err)
	require.Nil(t, ihgs)
}

func TestNewNodesCoordinator_NilCacherShouldErr(t *testing.T) {
	arguments := createArguments()
	arguments.ConsensusGroupCache = nil
	ihgs, err := NewNodesCoordinator(arguments)

	require.Equal(t, ErrNilCacher, err)
	require.Nil(t, ihgs)
}

func TestNewNodesCoordinator_OkValsShouldWork(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, err := NewNodesCoordinator(arguments)

	require.Nil(t, err)
	require.NotNil(t, ihgs)
}

//------- createSelector

func TestNodesCoordinator_SetEmptyElectedMapShouldErr(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	arguments.ElectedNodes = make([]Validator, 0)
	ihgs, err := NewNodesCoordinator(arguments)

	require.Equal(t, ErrSmallElectedListSize, err)
	require.Nil(t, ihgs)
}

//------- ComputeValidatorsGroup

func TestNodesCoordinator_NewNodesCoordinatorGroup0SizeShouldErr(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	arguments.ConsensusGroupSize = 0
	ihgs, err := NewNodesCoordinator(arguments)

	require.Equal(t, ErrInvalidConsensusGroupSize, err)
	require.Nil(t, ihgs)
}

func TestNodesCoordinator_NewNodesCoordinatorTooFewNodesShouldErr(t *testing.T) {
	t.Parallel()

	electedList := createDummyNodesList(4, "elected")
	eligibleList := createDummyNodesList(1, "eligible")
	shufflerArgs := &NodesShufflerArgs{
		Nodes:                10,
		MaxNodesEnableConfig: nil,
		ForkController:       &forkControllerStub{},
	}
	nodeShuffler, err := NewHashValidatorsShuffler(shufflerArgs)
	require.Nil(t, err)

	epochStartSubscriber := &mock.EpochStartNotifierStub{}
	bootStorer := mock.NewStorerMock()

	arguments := ArgNodesCoordinator{
		ConsensusGroupSize:  10,
		Marshalizer:         &mock.MarshalizerMock{},
		Hasher:              &mock.HasherMock{},
		Shuffler:            nodeShuffler,
		EpochStartNotifier:  epochStartSubscriber,
		BootStorer:          bootStorer,
		ElectedNodes:        electedList,
		EligibleNodes:       eligibleList,
		SelfPublicKey:       []byte("test"),
		ConsensusGroupCache: &mock.NodesCoordinatorCacheMock{},
	}
	ihgs, err := NewNodesCoordinator(arguments)

	require.Equal(t, ErrSmallElectedListSize, err)
	require.Nil(t, ihgs)
}

func TestNodesCoordinator_ComputeValidatorsGroupNilRandomnessShouldErr(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, _ := NewNodesCoordinator(arguments)
	list2, err := ihgs.ComputeConsensusGroup(nil, 0, 0)

	require.Equal(t, ErrNilRandomness, err)
	require.Nil(t, list2)
}

//------- Functionality tests

func TestNodesCoordinator_ComputeValidatorsGroup1ValidatorShouldReturnSame(t *testing.T) {
	t.Parallel()

	electedList := createDummyNodesList(2, "elected")
	eligibleList := createDummyNodesList(0, "eligible")
	shufflerArgs := &NodesShufflerArgs{
		Nodes:                10,
		MaxNodesEnableConfig: nil,
		ForkController:       &forkControllerStub{},
	}
	nodeShuffler, err := NewHashValidatorsShuffler(shufflerArgs)
	require.Nil(t, err)

	epochStartSubscriber := &mock.EpochStartNotifierStub{}
	bootStorer := mock.NewStorerMock()

	arguments := ArgNodesCoordinator{
		ConsensusGroupSize:  1,
		Marshalizer:         &mock.MarshalizerMock{},
		Hasher:              &mock.HasherMock{},
		Shuffler:            nodeShuffler,
		EpochStartNotifier:  epochStartSubscriber,
		BootStorer:          bootStorer,
		ElectedNodes:        electedList,
		EligibleNodes:       eligibleList,
		SelfPublicKey:       []byte("test"),
		ConsensusGroupCache: &mock.NodesCoordinatorCacheMock{},
	}

	ihgs, _ := NewNodesCoordinator(arguments)
	finalList, err := ihgs.ComputeConsensusGroup([]byte("randomness"), 0, 0)

	require.Equal(t, electedList[1], finalList[0])
	require.Nil(t, err)
}

func TestNodesCoordinator_ComputeValidatorsGroup25of400(t *testing.T) {
	consensusGroupSize := 25
	nodes := uint32(400)
	electedList := createDummyNodesList(nodes, "elected")
	eligibleList := createDummyNodesList(0, "eligible")
	shufflerArgs := &NodesShufflerArgs{
		Nodes:                nodes,
		MaxNodesEnableConfig: nil,
		ForkController:       &forkControllerStub{},
	}
	nodeShuffler, err := NewHashValidatorsShuffler(shufflerArgs)
	require.Nil(t, err)

	epochStartSubscriber := &mock.EpochStartNotifierStub{}
	bootStorer := mock.NewStorerMock()

	arguments := ArgNodesCoordinator{
		ConsensusGroupSize:  consensusGroupSize,
		Marshalizer:         &mock.MarshalizerMock{},
		Hasher:              &mock.HasherMock{},
		Shuffler:            nodeShuffler,
		EpochStartNotifier:  epochStartSubscriber,
		BootStorer:          bootStorer,
		ElectedNodes:        electedList,
		EligibleNodes:       eligibleList,
		SelfPublicKey:       []byte("test"),
		ConsensusGroupCache: &mock.NodesCoordinatorCacheMock{},
	}

	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	finalList, _ := ihgs.ComputeConsensusGroup([]byte("randomness"), 0, 0)
	require.Equal(t, consensusGroupSize, len(finalList))
}

func TestNodesCoordinator_ComputeValidatorsGroupBiggerThanElected(t *testing.T) {
	consensusGroupSize := 25
	nodes := uint32(400)
	electedList := createDummyNodesList(nodes, "elected")
	eligibleList := createDummyNodesList(0, "eligible")
	shufflerArgs := &NodesShufflerArgs{
		Nodes:                nodes,
		MaxNodesEnableConfig: nil,
		ForkController:       &forkControllerStub{},
	}
	nodeShuffler, err := NewHashValidatorsShuffler(shufflerArgs)
	require.Nil(t, err)

	epochStartSubscriber := &mock.EpochStartNotifierStub{}
	bootStorer := mock.NewStorerMock()

	arguments := ArgNodesCoordinator{
		ConsensusGroupSize:  consensusGroupSize,
		Marshalizer:         &mock.MarshalizerMock{},
		Hasher:              &mock.HasherMock{},
		Shuffler:            nodeShuffler,
		EpochStartNotifier:  epochStartSubscriber,
		BootStorer:          bootStorer,
		ElectedNodes:        electedList,
		EligibleNodes:       eligibleList,
		SelfPublicKey:       []byte("test"),
		ConsensusGroupCache: &mock.NodesCoordinatorCacheMock{},
	}
	// create coordinator using valid configurations
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	// force unexpected scenario of empty elected list
	currentConfig := ihgs.nodesConfig[0]
	currentConfig.electedList = createDummyNodesList(uint32(0), "elected")
	ihgs.nodesConfig[0] = currentConfig

	// try to compute
	_, err = ihgs.ComputeConsensusGroup([]byte("randomness"), 0, 0)
	require.Equal(t, ErrSmallElectedListSize, err)
}

func TestNodesCoordinator_GetValidatorWithPublicKeyShouldReturnErrNilPubKey(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, _ := NewNodesCoordinator(arguments)

	_, err := ihgs.GetValidatorWithPublicKey(nil)
	require.Equal(t, ErrNilPubKey, err)
}

func TestNodesCoordinator_GetValidatorWithPublicKeyShouldReturnErrValidatorNotFound(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, _ := NewNodesCoordinator(arguments)

	_, err := ihgs.GetValidatorWithPublicKey([]byte("pk1"))
	require.Equal(t, ErrValidatorNotFound, err)
}

func TestIndexHashedNodesCoordinator_GetValidatorWithPublicKeyShouldWork(t *testing.T) {
	t.Parallel()

	listNode := []Validator{
		mock.NewValidatorMock([]byte("oa0_node"), []byte("pk0_node"), 1, DefaultSelectionChances),
		mock.NewValidatorMock([]byte("oa1_node"), []byte("pk1_node"), 1, DefaultSelectionChances),
		mock.NewValidatorMock([]byte("oa2_node"), []byte("pk2_node"), 1, DefaultSelectionChances),
	}

	electedList := listNode
	eligibleList := createDummyNodesList(0, "eligible")
	shufflerArgs := &NodesShufflerArgs{
		Nodes:                10,
		MaxNodesEnableConfig: nil,
		ForkController:       &forkControllerStub{},
	}
	nodeShuffler, err := NewHashValidatorsShuffler(shufflerArgs)
	require.Nil(t, err)

	epochStartSubscriber := &mock.EpochStartNotifierStub{}
	bootStorer := mock.NewStorerMock()

	arguments := ArgNodesCoordinator{
		ConsensusGroupSize:  1,
		Marshalizer:         &mock.MarshalizerMock{},
		Hasher:              &mock.HasherMock{},
		Shuffler:            nodeShuffler,
		EpochStartNotifier:  epochStartSubscriber,
		BootStorer:          bootStorer,
		ElectedNodes:        electedList,
		EligibleNodes:       eligibleList,
		SelfPublicKey:       []byte("test"),
		ConsensusGroupCache: &mock.NodesCoordinatorCacheMock{},
	}
	ihgs, _ := NewNodesCoordinator(arguments)

	v, err := ihgs.GetValidatorWithPublicKey([]byte("pk0_node"))
	require.Nil(t, err)
	require.Equal(t, []byte("pk0_node"), v.PubKey())

	v, err = ihgs.GetValidatorWithPublicKey([]byte("pk1_node"))
	require.Nil(t, err)
	require.Equal(t, []byte("pk1_node"), v.PubKey())

	v, err = ihgs.GetValidatorWithPublicKey([]byte("pk2_node"))
	require.Nil(t, err)
	require.Equal(t, []byte("pk2_node"), v.PubKey())
}

func TestNewNodesCoordinator_EpochStart(t *testing.T) {
	t.Parallel()

	arguments := createArguments()

	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)
	epoch := uint32(1)

	block := &block.Block{
		Header: &block.BlockHeader{
			Nonce:        10,
			IsEpochStart: true,
		},
	}

	ihgs.nodesConfig[epoch] = ihgs.nodesConfig[0]

	ihgs.EpochStartPrepare(block)
	ihgs.EpochStartAction(block)

	validators, err := ihgs.GetAllElectedValidatorsKeys(epoch, false)
	require.Nil(t, err)
	require.NotNil(t, validators)
}

// The epoch-start notifier goroutine reads validatorsInfo through EpochStartPrepare
// while block processing writes it through SetEpochValidatorsInfo. Run with -race.
func TestNodesCoordinator_SetEpochValidatorsInfoConcurrentWithEpochStartPrepare(t *testing.T) {
	t.Parallel()

	ihgs, err := NewNodesCoordinator(createArguments())
	require.Nil(t, err)

	validatorsInfo := make([]*state.ValidatorInfo, 0)
	for i := uint32(0); i < 4; i++ {
		pk := []byte(fmt.Sprintf("pk%d_elected", i))
		validatorsInfo = append(validatorsInfo, &state.ValidatorInfo{
			OwnerAddress: pk,
			PublicKey:    pk,
			List:         string(core.ElectedList),
			Index:        i,
		})
	}

	const numEpochs = uint32(200)
	errs := make([]error, numEpochs+1)

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for epoch := uint32(1); epoch <= numEpochs; epoch++ {
			errs[epoch] = ihgs.SetEpochValidatorsInfo(epoch, validatorsInfo)
		}
	}()
	go func() {
		defer wg.Done()
		for epoch := uint32(1); epoch <= numEpochs; epoch++ {
			ihgs.EpochStartPrepare(&block.Block{
				Header: &block.BlockHeader{
					PrevRandSeed: []byte("rand seed"),
					IsEpochStart: true,
					Epoch:        epoch,
				},
			})
		}
	}()
	wg.Wait()

	for _, err := range errs {
		require.Nil(t, err)
	}

	// only the last three epochs are kept
	ihgs.mutValidatorsInfo.RLock()
	defer ihgs.mutValidatorsInfo.RUnlock()
	require.Len(t, ihgs.validatorsInfo, 3)
	for epoch := numEpochs - 2; epoch <= numEpochs; epoch++ {
		require.Len(t, ihgs.validatorsInfo[epoch], len(validatorsInfo))
	}
}

func TestNodesCoordinator_EpochStart_ElectedSortedAscendingByIndex(t *testing.T) {
	t.Parallel()

	pk1 := []byte{1}
	pk2 := []byte{2}

	electedList := []Validator{
		mock.NewValidatorMock(pk1, pk1, 1, 1),
		mock.NewValidatorMock(pk2, pk2, 1, 1),
	}
	eligibleList := createDummyNodesList(0, "eligible")

	shufflerArgs := &NodesShufflerArgs{
		Nodes:                2,
		MaxNodesEnableConfig: nil,
		ForkController:       &forkControllerStub{},
	}
	nodeShuffler, err := NewHashValidatorsShuffler(shufflerArgs)
	require.Nil(t, err)

	epochStartSubscriber := &mock.EpochStartNotifierStub{}
	bootStorer := mock.NewStorerMock()

	arguments := ArgNodesCoordinator{
		ConsensusGroupSize:  1,
		Marshalizer:         &mock.MarshalizerMock{},
		Hasher:              &mock.HasherMock{},
		Shuffler:            nodeShuffler,
		EpochStartNotifier:  epochStartSubscriber,
		BootStorer:          bootStorer,
		ElectedNodes:        electedList,
		EligibleNodes:       eligibleList,
		SelfPublicKey:       []byte("test"),
		ConsensusGroupCache: &mock.NodesCoordinatorCacheMock{},
	}

	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)
	epoch := uint32(1)

	block := &block.Block{
		Header: &block.BlockHeader{
			PrevRandSeed: []byte("rand seed"),
			IsEpochStart: true,
			Epoch:        epoch,
		},
	}

	ihgs.nodesConfig[epoch] = ihgs.nodesConfig[0]

	ihgs.EpochStartPrepare(block)

	newNodesConfig := ihgs.nodesConfig[1]

	firstEligible := newNodesConfig.electedList[0].PubKey()
	secondEligible := newNodesConfig.electedList[1].PubKey()

	require.Equal(t, pk1, firstEligible)
	require.Equal(t, pk2, secondEligible)
}

func TestNodesCoordinator_GetConsensusValidatorsPublicKeysNotExistingEpoch(t *testing.T) {
	t.Parallel()

	args := createArguments()
	ihgs, err := NewNodesCoordinator(args)
	require.Nil(t, err)

	ihgs.nodesConfig = make(map[uint32]*epochNodesConfig)

	var pKeys []string
	randomness := []byte("randomness")
	pKeys, err = ihgs.GetConsensusValidatorsPublicKeys(randomness, 0, 0)
	require.True(t, errors.Is(err, ErrEpochNodesConfigDoesNotExist))
	require.Nil(t, pKeys)
}

func TestNodesCoordinator_GetConsensusValidatorsPublicKeysExistingEpoch(t *testing.T) {
	t.Parallel()

	args := createArguments()
	ihgs, err := NewNodesCoordinator(args)
	require.Nil(t, err)

	validatorsPubKeys := validatorsPubKeys(args.ElectedNodes)

	var pKeys []string
	randomness := []byte("randomness")
	pKeys, err = ihgs.GetConsensusValidatorsPublicKeys(randomness, 0, 0)
	require.Nil(t, err)
	require.True(t, len(pKeys) > 0)
	require.True(t, isStringSubgroup(pKeys, validatorsPubKeys))
}

func TestNodesCoordinator_ConsensusGroupSize(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	consensusSizeMeta := ihgs.ConsensusGroupSize()

	require.Equal(t, arguments.ConsensusGroupSize, consensusSizeMeta)
}

func TestNodesCoordinator_GetOwnPublicKey(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	ownPubKey := ihgs.GetOwnPublicKey()
	require.Equal(t, arguments.SelfPublicKey, ownPubKey)
}

func TestNodesCoordinator_computeNodesConfigFromList_NoValidators(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	pk := []byte("pk")
	arguments.SelfPublicKey = pk
	ihgs, _ := NewNodesCoordinator(arguments)

	validatorInfos := make([]*block.EValidatorInfo, 0)
	newNodesConfig, err := ihgs.computeNodesConfigFromList(validatorInfos)

	assert.Nil(t, newNodesConfig)
	assert.True(t, errors.Is(err, ErrListSizeZero))

	newNodesConfig, err = ihgs.computeNodesConfigFromList(nil)

	assert.Nil(t, newNodesConfig)
	assert.True(t, errors.Is(err, ErrListSizeZero))
}

func TestNodesCoordinator_GetAllValidatorsKeys_EpochNodesConfigDoesNotExist(t *testing.T) {
	t.Parallel()

	ihgs, err := NewNodesCoordinator(createArguments())
	require.Nil(t, err)

	missingEpoch := uint32(1)
	getters := map[string]func(epoch uint32, ownerKey bool) ([][]byte, error){
		"elected":  ihgs.GetAllElectedValidatorsKeys,
		"eligible": ihgs.GetAllEligibleValidatorsKeys,
		"waiting":  ihgs.GetAllWaitingValidatorsKeys,
	}

	for name, getter := range getters {
		for _, ownerKey := range []bool{false, true} {
			keys, err := getter(missingEpoch, ownerKey)
			require.Nil(t, keys, name)
			require.True(t, errors.Is(err, ErrEpochNodesConfigDoesNotExist), name)
		}

		_, err := getter(0, false)
		require.Nil(t, err, name)
	}
}

func TestNodesCoordinator_computeNodesConfigFromList_NilPk(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	pk := []byte("pk")
	arguments.SelfPublicKey = pk
	ihgs, _ := NewNodesCoordinator(arguments)

	validatorInfos :=
		[]*block.EValidatorInfo{
			{
				OwnerAddress: pk,
				PublicKey:    pk,
				List:         "test1",
				Index:        0,
				TempRating:   0,
			},
			{
				OwnerAddress: nil,
				PublicKey:    nil,
				List:         "test",
				Index:        0,
				TempRating:   0,
			},
		}

	newNodesConfig, err := ihgs.computeNodesConfigFromList(validatorInfos)

	assert.Nil(t, newNodesConfig)
	assert.NotNil(t, err)
	assert.Equal(t, ErrNilPubKey, err)
}

func TestNodesCoordinator_computeNodesConfigFromList_ObserverLeavingAndUnknownAreInNoList(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	arguments.SelfPublicKey = []byte("pk")
	ihgs, _ := NewNodesCoordinator(arguments)

	newValidatorInfo := func(pk string, list string, index uint32) *block.EValidatorInfo {
		return &block.EValidatorInfo{
			OwnerAddress: []byte(pk),
			PublicKey:    []byte(pk),
			List:         list,
			Index:        index,
			TempRating:   2,
		}
	}

	excluded := []*block.EValidatorInfo{
		newValidatorInfo("pkObserver", string(core.ObserverList), 4),
		newValidatorInfo("pkLeaving", string(core.LeavingList), 5),
		newValidatorInfo("pkUnknown", "notAList", 6),
	}
	validatorInfos := append([]*block.EValidatorInfo{
		newValidatorInfo("pkElected", string(core.ElectedList), 1),
		newValidatorInfo("pkEligible", string(core.EligibleList), 2),
		newValidatorInfo("pkWaiting", string(core.WaitingList), 3),
	}, excluded...)

	newNodesConfig, err := ihgs.computeNodesConfigFromList(validatorInfos)
	require.Nil(t, err)

	require.Len(t, newNodesConfig.electedList, 1)
	require.Len(t, newNodesConfig.eligibleList, 1)
	require.Len(t, newNodesConfig.waitingList, 1)
	require.Empty(t, newNodesConfig.leavingList)

	lists := map[string][]Validator{
		"elected":  newNodesConfig.electedList,
		"eligible": newNodesConfig.eligibleList,
		"waiting":  newNodesConfig.waitingList,
		"leaving":  newNodesConfig.leavingList,
	}
	for name, list := range lists {
		for _, validator := range list {
			for _, validatorInfo := range excluded {
				require.NotEqual(t, validatorInfo.PublicKey, validator.PubKey(),
					"%s validator must not be in the %s list", validatorInfo.List, name)
			}
		}
	}
}

func TestNodesCoordinator_computeNodesConfigFromList_Validators(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	pk := []byte("pk")
	arguments.SelfPublicKey = pk
	ihgs, _ := NewNodesCoordinator(arguments)

	nodeElected0 := &block.EValidatorInfo{
		OwnerAddress: []byte("pk0"),
		PublicKey:    []byte("pk0"),
		List:         string(core.ElectedList),
		Index:        1,
		TempRating:   2,
	}
	nodeElected1 := &block.EValidatorInfo{
		OwnerAddress: []byte("pk1"),
		PublicKey:    []byte("pk1"),
		List:         string(core.ElectedList),
		Index:        2,
		TempRating:   2,
	}
	nodeEligible0 := &block.EValidatorInfo{
		OwnerAddress: []byte("pk2"),
		PublicKey:    []byte("pk2"),
		List:         string(core.EligibleList),
		Index:        1,
		TempRating:   2,
	}
	nodeEligible1 := &block.EValidatorInfo{
		OwnerAddress: []byte("pk3"),
		PublicKey:    []byte("pk3"),
		List:         string(core.EligibleList),
		Index:        2,
		TempRating:   2,
	}
	nodeWaiting0 := &block.EValidatorInfo{
		OwnerAddress: []byte("pk4"),
		PublicKey:    []byte("pk4"),
		List:         string(core.WaitingList),
		Index:        1,
		TempRating:   2,
	}
	nodeWaiting1 := &block.EValidatorInfo{
		OwnerAddress: []byte("pk5"),
		PublicKey:    []byte("pk5"),
		List:         string(core.WaitingList),
		Index:        2,
		TempRating:   2,
	}
	nodeLeaving0 := &block.EValidatorInfo{
		OwnerAddress: []byte("pk6"),
		PublicKey:    []byte("pk6"),
		List:         string(core.LeavingList),
		Index:        1,
		TempRating:   2,
	}

	validatorInfos :=
		[]*block.EValidatorInfo{
			nodeElected0,
			nodeElected1,
			nodeEligible0,
			nodeEligible1,
			nodeWaiting0,
			nodeWaiting1,
			nodeLeaving0,
		}

	newNodesConfig, err := ihgs.computeNodesConfigFromList(validatorInfos)
	assert.Nil(t, err)

	assert.Equal(t, 2, len(newNodesConfig.electedList))
	assert.Equal(t, nodeElected0.PublicKey, newNodesConfig.electedList[0].PubKey())

	assert.Equal(t, 2, len(newNodesConfig.eligibleList))
	assert.Equal(t, nodeEligible0.PublicKey, newNodesConfig.eligibleList[0].PubKey())

	assert.Equal(t, 2, len(newNodesConfig.electedList))
	assert.Equal(t, nodeWaiting0.PublicKey, newNodesConfig.waitingList[0].PubKey())

	assert.Equal(t, 0, len(newNodesConfig.leavingList))
}

func TestNodesCoordinator_computeNodesConfigFromList_JailedGoToLeavingList(t *testing.T) {
	t.Parallel()

	arguments := createArguments() // ConsensusGroupSize = 4
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	validatorInfos := []*block.EValidatorInfo{
		{OwnerAddress: []byte("pk0"), PublicKey: []byte("pk0"), List: string(core.ElectedList), Index: 1},
		{OwnerAddress: []byte("pk1"), PublicKey: []byte("pk1"), List: string(core.ElectedList), Index: 2},
		{OwnerAddress: []byte("pk2"), PublicKey: []byte("pk2"), List: string(core.EligibleList), Index: 3},
		{OwnerAddress: []byte("pk3"), PublicKey: []byte("pk3"), List: string(core.EligibleList), Index: 4},
		{OwnerAddress: []byte("jailed0"), PublicKey: []byte("jailed0"), List: string(core.JailedList), Index: 5},
		{OwnerAddress: []byte("jailed1"), PublicKey: []byte("jailed1"), List: string(core.JailedList), Index: 6},
	}

	newNodesConfig, err := ihgs.computeNodesConfigFromList(validatorInfos)
	require.Nil(t, err)

	// consensus size (4) is covered by elected+eligible, so nothing is promoted
	require.Equal(t, 2, len(newNodesConfig.leavingList))
	assert.True(t, containsValidatorWithPubKey(newNodesConfig.leavingList, []byte("jailed0")))
	assert.True(t, containsValidatorWithPubKey(newNodesConfig.leavingList, []byte("jailed1")))
	assert.Equal(t, 2, len(newNodesConfig.eligibleList))
	assert.False(t, containsValidatorWithPubKey(newNodesConfig.eligibleList, []byte("jailed0")))
}

func TestNodesCoordinator_computeNodesConfigFromList_JailedPromotedWhenConsensusShort(t *testing.T) {
	t.Parallel()

	arguments := createArguments() // ConsensusGroupSize = 4
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	validatorInfos := []*block.EValidatorInfo{
		{OwnerAddress: []byte("pk0"), PublicKey: []byte("pk0"), List: string(core.ElectedList), Index: 1},
		{OwnerAddress: []byte("pk1"), PublicKey: []byte("pk1"), List: string(core.ElectedList), Index: 2},
		{OwnerAddress: []byte("pk2"), PublicKey: []byte("pk2"), List: string(core.EligibleList), Index: 3},
		{OwnerAddress: []byte("jailed0"), PublicKey: []byte("jailed0"), List: string(core.JailedList), Index: 4},
		{OwnerAddress: []byte("jailed1"), PublicKey: []byte("jailed1"), List: string(core.JailedList), Index: 5},
	}

	newNodesConfig, err := ihgs.computeNodesConfigFromList(validatorInfos)
	require.Nil(t, err)

	// numToStay = 4 - 3 = 1: one jailed validator is promoted to eligible and
	// removed from the leaving list, the remainder stays leaving
	require.Equal(t, 2, len(newNodesConfig.eligibleList))
	assert.True(t, containsValidatorWithPubKey(newNodesConfig.eligibleList, []byte("jailed0")))
	require.Equal(t, 1, len(newNodesConfig.leavingList))
	assert.True(t, containsValidatorWithPubKey(newNodesConfig.leavingList, []byte("jailed1")))
}

func containsValidatorWithPubKey(list []Validator, pubKey []byte) bool {
	for _, v := range list {
		if bytes.Equal(v.PubKey(), pubKey) {
			return true
		}
	}
	return false
}

func containsByteSlice(haystack [][]byte, needle []byte) bool {
	for _, h := range haystack {
		if bytes.Equal(h, needle) {
			return true
		}
	}
	return false
}

const (
	testPk0      = "pk0"
	testPk1      = "pk1"
	testJailed0  = "jailed0"
	testJailed1  = "jailed1"
	testJailedAB = "jailed-ab"
	testJailedBA = "jailed-ba"
)

// testValidatorInfo builds a validator info whose owner address and public key are both key
func testValidatorInfo(key string, list core.PeerType) *block.EValidatorInfo {
	return &block.EValidatorInfo{OwnerAddress: []byte(key), PublicKey: []byte(key), List: string(list)}
}

func TestNodesCoordinator_EpochStartPrepare_PromotesTrieOrderedJailedIntoElected(t *testing.T) {
	t.Parallel()

	shufflerArgs := &NodesShufflerArgs{
		Nodes:                2,
		MaxNodesEnableConfig: nil,
		ForkController:       &forkControllerStub{},
	}
	nodeShuffler, err := NewHashValidatorsShuffler(shufflerArgs)
	require.Nil(t, err)

	arguments := ArgNodesCoordinator{
		ConsensusGroupSize:  2,
		Marshalizer:         &mock.MarshalizerMock{},
		Hasher:              &mock.HasherMock{},
		Shuffler:            nodeShuffler,
		EpochStartNotifier:  &mock.EpochStartNotifierStub{},
		BootStorer:          mock.NewStorerMock(),
		ElectedNodes:        createDummyNodesList(2, "elected"),
		EligibleNodes:       createDummyNodesList(0, "eligible"),
		SelfPublicKey:       []byte("test"),
		ConsensusGroupCache: &mock.NodesCoordinatorCacheMock{},
	}
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	epoch := uint32(1)
	// one elected validator and two jailed candidates: the deficit is 1, so exactly
	// one jailed validator gets promoted
	err = ihgs.SetEpochValidatorsInfo(epoch, []*state.ValidatorInfo{
		{OwnerAddress: []byte(testPk0), PublicKey: []byte(testPk0), List: string(core.ElectedList)},
		{OwnerAddress: []byte(testJailedAB), PublicKey: []byte(testJailedAB), List: string(core.JailedList)},
		{OwnerAddress: []byte(testJailedBA), PublicKey: []byte(testJailedBA), List: string(core.JailedList)},
	})
	require.Nil(t, err)

	ihgs.EpochStartPrepare(&block.Block{
		Header: &block.BlockHeader{
			PrevRandSeed: []byte("rand seed"),
			IsEpochStart: true,
			Epoch:        epoch,
		},
	})

	// jailed-ba comes first in trie leaf order (last byte 'a' < 'b'), although it is
	// second in both input and byte order
	electedKeys, err := ihgs.GetAllElectedValidatorsKeys(epoch, false)
	require.Nil(t, err)
	require.Equal(t, 2, len(electedKeys))
	assert.True(t, containsByteSlice(electedKeys, []byte(testPk0)))
	assert.True(t, containsByteSlice(electedKeys, []byte(testJailedBA)))
	assert.False(t, containsByteSlice(electedKeys, []byte(testJailedAB)))
}

func TestNodesCoordinator_computeNodesConfigFromList_NoPromotionWhenLeavingSmallerThanDeficit(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	validatorInfos := []*block.EValidatorInfo{
		{OwnerAddress: []byte(testPk0), PublicKey: []byte(testPk0), List: string(core.ElectedList), Index: 1},
		{OwnerAddress: []byte(testPk1), PublicKey: []byte(testPk1), List: string(core.ElectedList), Index: 2},
		{OwnerAddress: []byte(testJailed0), PublicKey: []byte(testJailed0), List: string(core.JailedList), Index: 3},
	}

	newNodesConfig, err := ihgs.computeNodesConfigFromList(validatorInfos)
	require.Nil(t, err)

	// deficit is 2 and only 1 jailed validator is available: promotion is
	// all-or-nothing, so nobody is promoted and the leaving list stays intact
	assert.Equal(t, 0, len(newNodesConfig.eligibleList))
	require.Equal(t, 1, len(newNodesConfig.leavingList))
	assert.True(t, containsValidatorWithPubKey(newNodesConfig.leavingList, []byte(testJailed0)))
}

func TestNodesCoordinator_computeNodesConfigFromList_PromotionAtExactDeficitPromotesAll(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	validatorInfos := []*block.EValidatorInfo{
		{OwnerAddress: []byte(testPk0), PublicKey: []byte(testPk0), List: string(core.ElectedList), Index: 1},
		{OwnerAddress: []byte(testPk1), PublicKey: []byte(testPk1), List: string(core.ElectedList), Index: 2},
		{OwnerAddress: []byte(testJailed0), PublicKey: []byte(testJailed0), List: string(core.JailedList), Index: 3},
		{OwnerAddress: []byte(testJailed1), PublicKey: []byte(testJailed1), List: string(core.JailedList), Index: 4},
	}

	newNodesConfig, err := ihgs.computeNodesConfigFromList(validatorInfos)
	require.Nil(t, err)

	// deficit is 2 and exactly 2 jailed validators are available: the >= guard
	// holds at equality, everyone is promoted and the leaving list empties
	require.Equal(t, 2, len(newNodesConfig.eligibleList))
	assert.True(t, containsValidatorWithPubKey(newNodesConfig.eligibleList, []byte(testJailed0)))
	assert.True(t, containsValidatorWithPubKey(newNodesConfig.eligibleList, []byte(testJailed1)))
	assert.Equal(t, 0, len(newNodesConfig.leavingList))
}

func TestNodesCoordinator_computeNodesConfigFromList_PromotionFollowsTrieLeafOrder(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	// consensusGroupSize is 4: 2 elected + 1 eligible leaves a deficit of 1; the
	// input lists jailed-ab first, which is also the byte-order head
	validatorInfos := []*block.EValidatorInfo{
		testValidatorInfo(testPk0, core.ElectedList),
		testValidatorInfo(testPk1, core.ElectedList),
		testValidatorInfo("pk2", core.EligibleList),
		testValidatorInfo(testJailedAB, core.JailedList),
		testValidatorInfo(testJailedBA, core.JailedList),
	}

	newNodesConfig, err := ihgs.computeNodesConfigFromList(validatorInfos)
	require.Nil(t, err)

	// trie leaf order compares the last byte first, so jailed-ba is the head
	require.Equal(t, 2, len(newNodesConfig.eligibleList))
	assert.True(t, containsValidatorWithPubKey(newNodesConfig.eligibleList, []byte(testJailedBA)))
	assert.False(t, containsValidatorWithPubKey(newNodesConfig.eligibleList, []byte(testJailedAB)))
	require.Equal(t, 1, len(newNodesConfig.leavingList))
	assert.True(t, containsValidatorWithPubKey(newNodesConfig.leavingList, []byte(testJailedAB)))
}

func TestNodesCoordinator_computeNodesConfigFromList_PromotionIndependentOfInputOrder(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	// 1 elected, deficit 3, 4 jailed candidates: a strict subset is promoted
	orderA := []*block.EValidatorInfo{
		testValidatorInfo(testPk0, core.ElectedList),
		testValidatorInfo("j5", core.JailedList),
		testValidatorInfo("j6", core.JailedList),
		testValidatorInfo("j7", core.JailedList),
		testValidatorInfo("j8", core.JailedList),
	}
	orderB := []*block.EValidatorInfo{orderA[0], orderA[4], orderA[3], orderA[2], orderA[1]}

	configA, err := ihgs.computeNodesConfigFromList(orderA)
	require.Nil(t, err)
	configB, err := ihgs.computeNodesConfigFromList(orderB)
	require.Nil(t, err)

	require.Equal(t, len(configA.eligibleList), len(configB.eligibleList))
	for i := range configA.eligibleList {
		assert.Equal(t, configA.eligibleList[i].PubKey(), configB.eligibleList[i].PubKey())
	}
	require.Equal(t, len(configA.leavingList), len(configB.leavingList))
	for i := range configA.leavingList {
		assert.Equal(t, configA.leavingList[i].PubKey(), configB.leavingList[i].PubKey())
	}

	// the first three in trie leaf order are promoted, the last one keeps leaving
	require.Equal(t, 1, len(configA.leavingList))
	assert.True(t, containsValidatorWithPubKey(configA.leavingList, []byte("j8")))
}

func TestCompareTrieLeafOrder(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		a, b []byte
		want int
	}{
		{name: "equal keys", a: []byte{0x12, 0x34}, b: []byte{0x12, 0x34}, want: 0},
		{name: "last byte decides first", a: []byte{0xff, 0x01}, b: []byte{0x00, 0x02}, want: -1},
		{name: "low nibble before high nibble", a: []byte{0xf1}, b: []byte{0x02}, want: -1},
		{name: "high nibble breaks a low nibble tie", a: []byte{0x21}, b: []byte{0x11}, want: 1},
		{name: "longer key sorts before its suffix", a: []byte{0x00, 0x34}, b: []byte{0x34}, want: -1},
		{name: "empty key sorts last", a: []byte{}, b: []byte{0x00}, want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tt.want, CompareTrieLeafOrder(tt.a, tt.b))
			assert.Equal(t, -tt.want, CompareTrieLeafOrder(tt.b, tt.a))
		})
	}
}

func TestNodesCoordinator_IsInterfaceNil(t *testing.T) {
	t.Parallel()

	var ihgs NodesCoordinator
	require.True(t, check.IfNil(ihgs))

	var ihgs2 *indexHashedNodesCoordinator
	require.True(t, check.IfNil(ihgs2))

	arguments := createArguments()
	ihgs3, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)
	require.False(t, check.IfNil(ihgs3))
}

func TestNodesCoordinator_computePublicKeyToValidatorMap(t *testing.T) {
	t.Parallel()

	makeValidator := func(pubKey string, index uint32) Validator {
		pk := []byte(pubKey)
		return mock.NewValidatorMock(pk, pk, DefaultSelectionChances, index)
	}

	ihgs := &indexHashedNodesCoordinator{}

	t.Run("empty config yields an empty map", func(t *testing.T) {
		t.Parallel()

		require.Len(t, ihgs.computePublicKeyToValidatorMap(map[uint32]*epochNodesConfig{}), 0)
	})

	t.Run("epoch without validators yields an empty map", func(t *testing.T) {
		t.Parallel()

		require.Len(t, ihgs.computePublicKeyToValidatorMap(map[uint32]*epochNodesConfig{7: {}}), 0)
	})

	t.Run("elected and eligible are both present", func(t *testing.T) {
		t.Parallel()

		nodesConfig := map[uint32]*epochNodesConfig{
			3: {
				electedList:  []Validator{makeValidator("elected_pk", 1)},
				eligibleList: []Validator{makeValidator("eligible_pk", 2)},
			},
		}

		publicKeyToValidatorMap := ihgs.computePublicKeyToValidatorMap(nodesConfig)

		require.Len(t, publicKeyToValidatorMap, 2)
		require.Contains(t, publicKeyToValidatorMap, "elected_pk")
		require.Contains(t, publicKeyToValidatorMap, "eligible_pk")
		require.Equal(t, uint32(1), publicKeyToValidatorMap["elected_pk"].Index())
		require.Equal(t, uint32(2), publicKeyToValidatorMap["eligible_pk"].Index())
	})

	t.Run("within one epoch eligible takes precedence over elected", func(t *testing.T) {
		t.Parallel()

		sharedPK := "pk_present_in_both_lists"
		nodesConfig := map[uint32]*epochNodesConfig{
			3: {
				electedList:  []Validator{makeValidator(sharedPK, 1)},
				eligibleList: []Validator{makeValidator(sharedPK, 2)},
			},
		}

		publicKeyToValidatorMap := ihgs.computePublicKeyToValidatorMap(nodesConfig)

		require.Len(t, publicKeyToValidatorMap, 1)
		require.Contains(t, publicKeyToValidatorMap, sharedPK)
		require.Equal(t, uint32(2), publicKeyToValidatorMap[sharedPK].Index())
	})

	t.Run("the highest epoch wins and earlier epochs still contribute", func(t *testing.T) {
		t.Parallel()

		sharedPK := "pk_present_in_every_epoch"
		earlyOnlyPK := "pk_present_only_in_the_earliest_epoch"
		// non-contiguous epochs, so ordering by insertion or lexicographically would pick another one
		nodesConfig := map[uint32]*epochNodesConfig{
			2:  {electedList: []Validator{makeValidator(sharedPK, 2), makeValidator(earlyOnlyPK, 200)}},
			9:  {electedList: []Validator{makeValidator(sharedPK, 9)}},
			11: {electedList: []Validator{makeValidator(sharedPK, 11)}},
			40: {electedList: []Validator{makeValidator(sharedPK, 40)}},
		}

		// the range start offset is randomised on every execution, so repeat to make an
		// order-dependent regression fail reliably instead of flaking
		for i := 0; i < 100; i++ {
			publicKeyToValidatorMap := ihgs.computePublicKeyToValidatorMap(nodesConfig)

			require.Len(t, publicKeyToValidatorMap, 2)
			require.Contains(t, publicKeyToValidatorMap, sharedPK)
			require.Equal(t, uint32(40), publicKeyToValidatorMap[sharedPK].Index(), "iteration %d", i)
			// a validator that only appears in an earlier epoch must survive the merge,
			// so an implementation that reads the highest epoch alone is rejected
			require.Contains(t, publicKeyToValidatorMap, earlyOnlyPK)
			require.Equal(t, uint32(200), publicKeyToValidatorMap[earlyOnlyPK].Index(), "iteration %d", i)
		}
	})

	t.Run("the epoch order outranks the list order", func(t *testing.T) {
		t.Parallel()

		sharedPK := "pk_eligible_early_then_elected_later"
		nodesConfig := map[uint32]*epochNodesConfig{
			5: {eligibleList: []Validator{makeValidator(sharedPK, 5)}},
			9: {electedList: []Validator{makeValidator(sharedPK, 9)}},
		}

		// an implementation that wrote every epoch's elected list first and every
		// epoch's eligible list second would return the stale epoch 5 record here,
		// while passing every other assertion in this test
		for i := 0; i < 100; i++ {
			publicKeyToValidatorMap := ihgs.computePublicKeyToValidatorMap(nodesConfig)

			require.Len(t, publicKeyToValidatorMap, 1)
			require.Contains(t, publicKeyToValidatorMap, sharedPK)
			require.Equal(t, uint32(9), publicKeyToValidatorMap[sharedPK].Index(), "iteration %d", i)
		}
	})
}

func TestNodesCoordinator_LoadStateRefillsPublicKeyToValidatorMap(t *testing.T) {
	t.Parallel()

	currentElected := createDummyNodesList(4, "currentElected")
	currentEligible := createDummyNodesList(1, "currentEligible")
	bootStorer := mock.NewStorerMock()

	argsBefore := createArguments()
	argsBefore.BootStorer = bootStorer
	argsBefore.ElectedNodes = currentElected
	argsBefore.EligibleNodes = currentEligible
	coordinatorBefore, err := NewNodesCoordinator(argsBefore)
	require.Nil(t, err)

	savedStateKey := []byte("rotated-saved-state-key")
	err = coordinatorBefore.saveState(savedStateKey)
	require.Nil(t, err)

	genesisElected := createDummyNodesList(4, "genesisElected")
	genesisEligible := createDummyNodesList(1, "genesisEligible")

	argsAfter := createArguments()
	argsAfter.BootStorer = bootStorer
	argsAfter.ElectedNodes = genesisElected
	argsAfter.EligibleNodes = genesisEligible
	coordinatorAfter, err := NewNodesCoordinator(argsAfter)
	require.Nil(t, err)

	_, err = coordinatorAfter.GetValidatorWithPublicKey(currentElected[0].PubKey())
	require.Equal(t, ErrValidatorNotFound, err)

	err = coordinatorAfter.LoadState(savedStateKey)
	require.Nil(t, err)

	validator, err := coordinatorAfter.GetValidatorWithPublicKey(currentElected[0].PubKey())
	require.Nil(t, err)
	require.Equal(t, currentElected[0].PubKey(), validator.PubKey())

	eligibleValidator, err := coordinatorAfter.GetValidatorWithPublicKey(currentEligible[0].PubKey())
	require.Nil(t, err)
	require.Equal(t, currentEligible[0].PubKey(), eligibleValidator.PubKey())

	_, err = coordinatorAfter.GetValidatorWithPublicKey(genesisElected[0].PubKey())
	require.Equal(t, ErrValidatorNotFound, err)
}

func TestNodesCoordinator_LoadStateMultiEpochPrecedence(t *testing.T) {
	t.Parallel()

	sharedPK := []byte("shared-pk-appears-in-all-epochs")
	bootStorer := mock.NewStorerMock()

	baseEpoch := uint32(4)
	numEpochs := uint32(5)
	highestEpoch := baseEpoch + numEpochs - 1

	makeElected := func(epoch, index uint32) []Validator {
		return []Validator{
			mock.NewValidatorMock(sharedPK, sharedPK, DefaultSelectionChances, index),
			mock.NewValidatorMock([]byte(fmt.Sprintf("pk%d_1", epoch)), []byte(fmt.Sprintf("pk%d_1", epoch)), DefaultSelectionChances, 1),
			mock.NewValidatorMock([]byte(fmt.Sprintf("pk%d_2", epoch)), []byte(fmt.Sprintf("pk%d_2", epoch)), DefaultSelectionChances, 2),
			mock.NewValidatorMock([]byte(fmt.Sprintf("pk%d_3", epoch)), []byte(fmt.Sprintf("pk%d_3", epoch)), DefaultSelectionChances, 3),
		}
	}

	args := createArguments()
	args.BootStorer = bootStorer
	args.ElectedNodes = makeElected(baseEpoch, baseEpoch*10)
	args.EligibleNodes = createDummyNodesList(0, "eligible")
	args.Epoch = baseEpoch
	args.StartEpoch = baseEpoch
	coordinator, err := NewNodesCoordinator(args)
	require.Nil(t, err)

	for ep := baseEpoch + 1; ep <= highestEpoch; ep++ {
		err = coordinator.SetNodes(makeElected(ep, ep*10), []Validator{}, []Validator{}, []Validator{}, ep)
		require.Nil(t, err)
	}

	savedKey := []byte("multi-epoch-key")
	err = coordinator.saveState(savedKey)
	require.Nil(t, err)

	for attempt := 0; attempt < 20; attempt++ {
		argsLoad := createArguments()
		argsLoad.BootStorer = bootStorer
		argsLoad.ElectedNodes = createDummyNodesList(4, "genesis")
		argsLoad.EligibleNodes = createDummyNodesList(0, "eligible")
		coordinatorLoad, err := NewNodesCoordinator(argsLoad)
		require.Nil(t, err)

		err = coordinatorLoad.LoadState(savedKey)
		require.Nil(t, err)

		v, err := coordinatorLoad.GetValidatorWithPublicKey(sharedPK)
		require.Nil(t, err)
		require.Equal(t, highestEpoch*10, v.Index(), "attempt %d", attempt)
	}
}

func TestNodesCoordinator_ConstructorDoesNotOverwriteSavedStateOnRestart(t *testing.T) {
	t.Parallel()

	realElected := createDummyNodesList(4, "realElected")
	realEligible := createDummyNodesList(1, "realEligible")
	bootStorer := mock.NewStorerMock()

	firstArgs := createArguments()
	firstArgs.BootStorer = bootStorer
	firstArgs.ElectedNodes = realElected
	firstArgs.EligibleNodes = realEligible
	firstArgs.Epoch = 5
	firstArgs.StartEpoch = 5
	firstCoordinator, err := NewNodesCoordinator(firstArgs)
	require.Nil(t, err)

	err = firstCoordinator.saveState(firstCoordinator.savedStateKey)
	require.Nil(t, err)

	genesisElected := createDummyNodesList(4, "genesisElected")
	genesisEligible := createDummyNodesList(1, "genesisEligible")

	secondArgs := createArguments()
	secondArgs.BootStorer = bootStorer
	secondArgs.SelfPublicKey = firstArgs.SelfPublicKey
	secondArgs.Hasher = firstArgs.Hasher
	secondArgs.ElectedNodes = genesisElected
	secondArgs.EligibleNodes = genesisEligible
	secondArgs.Epoch = 5
	secondArgs.StartEpoch = 5
	_, err = NewNodesCoordinator(secondArgs)
	require.Nil(t, err)

	thirdArgs := createArguments()
	thirdArgs.BootStorer = bootStorer
	thirdArgs.SelfPublicKey = firstArgs.SelfPublicKey
	thirdArgs.Hasher = firstArgs.Hasher
	thirdArgs.ElectedNodes = genesisElected
	thirdArgs.EligibleNodes = genesisEligible
	thirdArgs.Epoch = 5
	thirdArgs.StartEpoch = 5
	thirdCoordinator, err := NewNodesCoordinator(thirdArgs)
	require.Nil(t, err)

	err = thirdCoordinator.LoadState(firstCoordinator.savedStateKey)
	require.Nil(t, err)

	validator, err := thirdCoordinator.GetValidatorWithPublicKey(realElected[0].PubKey())
	require.Nil(t, err)
	require.Equal(t, realElected[0].PubKey(), validator.PubKey())

	_, err = thirdCoordinator.GetValidatorWithPublicKey(genesisElected[0].PubKey())
	require.Equal(t, ErrValidatorNotFound, err)
}

func TestNodesCoordinator_ConstructorSavesStateOnGenesisStart(t *testing.T) {
	t.Parallel()

	elected := createDummyNodesList(4, "genesisElected")
	eligible := createDummyNodesList(1, "genesisEligible")
	bootStorer := mock.NewStorerMock()

	args := createArguments()
	args.BootStorer = bootStorer
	args.ElectedNodes = elected
	args.EligibleNodes = eligible
	args.Epoch = 0
	args.StartEpoch = 0
	coordinator, err := NewNodesCoordinator(args)
	require.Nil(t, err)

	args2 := createArguments()
	args2.BootStorer = bootStorer
	args2.SelfPublicKey = args.SelfPublicKey
	args2.Hasher = args.Hasher
	args2.ElectedNodes = createDummyNodesList(4, "otherElected")
	args2.EligibleNodes = createDummyNodesList(1, "otherEligible")
	args2.StartEpoch = 1
	coordinator2, err := NewNodesCoordinator(args2)
	require.Nil(t, err)

	err = coordinator2.LoadState(coordinator.savedStateKey)
	require.Nil(t, err)

	validator, err := coordinator2.GetValidatorWithPublicKey(elected[0].PubKey())
	require.Nil(t, err)
	require.Equal(t, elected[0].PubKey(), validator.PubKey())
}

type fixedIndexesSelector struct {
	indexes []uint32
}

func (s *fixedIndexesSelector) Select(_ []byte, _ uint32) ([]uint32, error) {
	return s.indexes, nil
}

func (s *fixedIndexesSelector) IsInterfaceNil() bool {
	return s == nil
}

func TestSelectValidators_SelectedIndexEqualToElectedListLenShouldErr(t *testing.T) {
	t.Parallel()

	electedList := createDummyNodesList(3, "elected")
	// an index equal to len(electedList) is out of range and must be rejected instead of indexed
	selector := &fixedIndexesSelector{indexes: []uint32{0, 1, uint32(len(electedList))}}

	selected, err := selectValidators(selector, []byte("randomness"), 3, electedList, 0)

	require.Equal(t, ErrSmallElectedListSize, err)
	require.Nil(t, selected)
}

func TestNodesCoordinator_SetNodesStoresLeavingListAndGetterReturnsIt(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	// build the leaving validators with owner addresses distinct from the
	// pubkeys (the validator mock drops its owner argument), so the ownerKey
	// leg below asserts real owner correspondence instead of comparing nils
	leaving0, err := NewValidator([]byte("owner-leaving-0"), []byte("pk-leaving-0"), DefaultSelectionChances, 0)
	require.Nil(t, err)
	leaving1, err := NewValidator([]byte("owner-leaving-1"), []byte("pk-leaving-1"), DefaultSelectionChances, 1)
	require.Nil(t, err)
	leaving := []Validator{leaving0, leaving1}
	epoch := uint32(7)
	err = ihgs.SetNodes(createDummyNodesList(4, "elected"), createDummyNodesList(1, "eligible"), []Validator{}, leaving, epoch)
	require.Nil(t, err)

	keys, err := ihgs.GetAllLeavingValidatorsKeys(epoch, false)
	require.Nil(t, err)
	require.Equal(t, 2, len(keys))
	for _, v := range leaving {
		assert.True(t, containsByteSlice(keys, v.PubKey()))
	}

	ownerKeys, err := ihgs.GetAllLeavingValidatorsKeys(epoch, true)
	require.Nil(t, err)
	require.Equal(t, 2, len(ownerKeys))
	for _, v := range leaving {
		assert.True(t, containsByteSlice(ownerKeys, v.OwnerAddress()))
	}

	_, err = ihgs.GetAllLeavingValidatorsKeys(999, false)
	require.True(t, errors.Is(err, ErrEpochNodesConfigDoesNotExist))
}

func TestNodesCoordinator_SaveLoadStateRoundTripsLeavingList(t *testing.T) {
	t.Parallel()

	bootStorer := mock.NewStorerMock()
	args := createArguments()
	args.BootStorer = bootStorer
	coordinator, err := NewNodesCoordinator(args)
	require.Nil(t, err)

	leaving := createDummyNodesList(2, "leavingRT")
	err = coordinator.SetNodes(createDummyNodesList(4, "electedRT"), createDummyNodesList(1, "eligibleRT"), []Validator{}, leaving, 0)
	require.Nil(t, err)

	savedKey := []byte("leaving-roundtrip-key")
	require.Nil(t, coordinator.saveState(savedKey))

	argsLoad := createArguments()
	argsLoad.BootStorer = bootStorer
	coordinatorLoad, err := NewNodesCoordinator(argsLoad)
	require.Nil(t, err)

	require.Nil(t, coordinatorLoad.LoadState(savedKey))

	keys, err := coordinatorLoad.GetAllLeavingValidatorsKeys(0, false)
	require.Nil(t, err)
	require.Equal(t, 2, len(keys))
	for _, v := range leaving {
		assert.True(t, containsByteSlice(keys, v.PubKey()))
	}
}

func TestNodesCoordinator_LoadStateWithoutLeavingFieldIsNilSafe(t *testing.T) {
	t.Parallel()

	// registry JSON written by binaries that predate leaving-list persistence
	// has no leavingValidators field at all
	type legacyEpochValidators struct {
		ElectedValidators  []*SerializableValidator `json:"electedValidators"`
		EligibleValidators []*SerializableValidator `json:"eligibleValidators"`
		WaitingValidators  []*SerializableValidator `json:"waitingValidators"`
	}
	type legacyRegistry struct {
		EpochsConfig map[string]*legacyEpochValidators `json:"epochConfigs"`
		CurrentEpoch uint32                            `json:"currentEpoch"`
	}

	elected := createDummyNodesList(4, "legacyElected")
	legacy := &legacyRegistry{
		CurrentEpoch: 3,
		EpochsConfig: map[string]*legacyEpochValidators{
			"3": {
				ElectedValidators:  ValidatorArrayToSerializableValidatorArray(elected),
				EligibleValidators: ValidatorArrayToSerializableValidatorArray(createDummyNodesList(1, "legacyEligible")),
				WaitingValidators:  ValidatorArrayToSerializableValidatorArray([]Validator{}),
			},
		},
	}
	raw, err := json.Marshal(legacy)
	require.Nil(t, err)

	bootStorer := mock.NewStorerMock()
	savedKey := []byte("legacy-registry-key")
	ncInternalKey := append([]byte(core.NodesCoordinatorRegistryKeyPrefix), savedKey...)
	require.Nil(t, bootStorer.Put(ncInternalKey, raw))

	args := createArguments()
	args.BootStorer = bootStorer
	coordinator, err := NewNodesCoordinator(args)
	require.Nil(t, err)

	require.Nil(t, coordinator.LoadState(savedKey))

	keys, err := coordinator.GetAllLeavingValidatorsKeys(3, false)
	require.Nil(t, err)
	require.Empty(t, keys)

	electedKeys, err := coordinator.GetAllElectedValidatorsKeys(3, false)
	require.Nil(t, err)
	require.Equal(t, 4, len(electedKeys))
}

func TestNodesCoordinator_LoadStateWithMalformedLeavingValidatorFails(t *testing.T) {
	t.Parallel()

	// a leaving validator with a nil pubkey must fail the restore instead of
	// being silently dropped
	registry := &NodesCoordinatorRegistry{
		CurrentEpoch: 2,
		EpochsConfig: map[string]*EpochValidators{
			"2": {
				ElectedValidators:  ValidatorArrayToSerializableValidatorArray(createDummyNodesList(4, "malformedElected")),
				EligibleValidators: ValidatorArrayToSerializableValidatorArray(createDummyNodesList(1, "malformedEligible")),
				WaitingValidators:  ValidatorArrayToSerializableValidatorArray([]Validator{}),
				LeavingValidators: []*SerializableValidator{
					{OwnerAddress: []byte("owner"), PubKey: nil, Index: 1},
				},
			},
		},
	}
	raw, err := json.Marshal(registry)
	require.Nil(t, err)

	bootStorer := mock.NewStorerMock()
	savedKey := []byte("malformed-leaving-key")
	ncInternalKey := append([]byte(core.NodesCoordinatorRegistryKeyPrefix), savedKey...)
	require.Nil(t, bootStorer.Put(ncInternalKey, raw))

	args := createArguments()
	args.BootStorer = bootStorer
	coordinator, err := NewNodesCoordinator(args)
	require.Nil(t, err)

	err = coordinator.LoadState(savedKey)
	require.ErrorIs(t, err, ErrNilPubKey)
}

func TestNodesCoordinator_LoadStateWithNullEpochEntryFails(t *testing.T) {
	t.Parallel()

	// EpochsConfig is a map of pointers, so a stored `"5": null` unmarshals
	// to a nil *EpochValidators beside an otherwise valid epoch.
	registry := &NodesCoordinatorRegistry{
		CurrentEpoch: 2,
		EpochsConfig: map[string]*EpochValidators{
			"2": {
				ElectedValidators:  ValidatorArrayToSerializableValidatorArray(createDummyNodesList(4, "nullEpochElected")),
				EligibleValidators: ValidatorArrayToSerializableValidatorArray(createDummyNodesList(1, "nullEpochEligible")),
				WaitingValidators:  ValidatorArrayToSerializableValidatorArray([]Validator{}),
			},
			"5": nil,
		},
	}
	raw, err := json.Marshal(registry)
	require.Nil(t, err)
	require.Contains(t, string(raw), `"5":null`)

	bootStorer := mock.NewStorerMock()
	savedKey := []byte("null-epoch-entry-key")
	ncInternalKey := append([]byte(core.NodesCoordinatorRegistryKeyPrefix), savedKey...)
	require.Nil(t, bootStorer.Put(ncInternalKey, raw))

	args := createArguments()
	args.BootStorer = bootStorer
	coordinator, err := NewNodesCoordinator(args)
	require.Nil(t, err)

	err = coordinator.LoadState(savedKey)
	require.EqualError(t, err, "nil registry epoch validators")

	_, err = coordinator.GetAllElectedValidatorsKeys(2, false)
	require.ErrorIs(t, err, ErrEpochNodesConfigDoesNotExist)
}

func TestNodesCoordinator_EligibleAndWaitingGettersReturnTheirOwnLists(t *testing.T) {
	t.Parallel()

	ihgs, err := NewNodesCoordinator(createArguments())
	require.Nil(t, err)

	eligible := createDummyNodesList(2, "eligibleOwn")
	waiting := createDummyNodesList(3, "waitingOwn")
	epoch := uint32(4)
	err = ihgs.SetNodes(createDummyNodesList(4, "electedOwn"), eligible, waiting, []Validator{}, epoch)
	require.Nil(t, err)

	eligibleKeys, err := ihgs.GetAllEligibleValidatorsKeys(epoch, false)
	require.Nil(t, err)
	require.Equal(t, len(eligible), len(eligibleKeys))
	for _, v := range eligible {
		assert.True(t, containsByteSlice(eligibleKeys, v.PubKey()))
	}
	for _, v := range waiting {
		assert.False(t, containsByteSlice(eligibleKeys, v.PubKey()))
	}

	waitingKeys, err := ihgs.GetAllWaitingValidatorsKeys(epoch, false)
	require.Nil(t, err)
	require.Equal(t, len(waiting), len(waitingKeys))
	for _, v := range waiting {
		assert.True(t, containsByteSlice(waitingKeys, v.PubKey()))
	}
	for _, v := range eligible {
		assert.False(t, containsByteSlice(waitingKeys, v.PubKey()))
	}
}

func TestNodesCoordinator_ElectionLimitsDelegatesToShuffler(t *testing.T) {
	t.Parallel()

	arguments := createArguments()
	nodeShuffler, err := NewHashValidatorsShuffler(&NodesShufflerArgs{
		Nodes: 21,
		MaxNodesEnableConfig: []config.MaxNodesChangeConfig{
			{EpochEnable: 0, NodesToShuffle: 4},
			{EpochEnable: 256, NodesToShuffle: 6},
		},
		ForkController: &forkControllerStub{},
	})
	require.Nil(t, err)
	arguments.Shuffler = nodeShuffler
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	for epoch, expectedNodesToShuffle := range map[uint32]uint32{0: 4, 255: 4, 256: 6, 6000: 6} {
		minNodes, nodesToShuffle := ihgs.ElectionLimits(epoch)
		assert.Equal(t, uint32(21), minNodes, "epoch %d", epoch)
		assert.Equal(t, expectedNodesToShuffle, nodesToShuffle, "epoch %d", epoch)
	}
}

func TestNodesCoordinator_EpochStartPrepareStoresLeavingList(t *testing.T) {
	t.Parallel()

	arguments := createArguments() // ConsensusGroupSize = 4
	// the shuffler requires elected+eligible >= Nodes; match it to the
	// validator set below (4 elected + 2 eligible)
	nodeShuffler, err := NewHashValidatorsShuffler(&NodesShufflerArgs{
		Nodes:                6,
		MaxNodesEnableConfig: nil,
		ForkController:       &forkControllerStub{},
	})
	require.Nil(t, err)
	arguments.Shuffler = nodeShuffler
	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	epoch := uint32(1)
	validatorsInfo := []*state.ValidatorInfo{
		{OwnerAddress: []byte("pk0"), PublicKey: []byte("pk0"), List: string(core.ElectedList), Index: 1},
		{OwnerAddress: []byte("pk1"), PublicKey: []byte("pk1"), List: string(core.ElectedList), Index: 2},
		{OwnerAddress: []byte("pk2"), PublicKey: []byte("pk2"), List: string(core.ElectedList), Index: 3},
		{OwnerAddress: []byte("pk3"), PublicKey: []byte("pk3"), List: string(core.ElectedList), Index: 4},
		{OwnerAddress: []byte("pk4"), PublicKey: []byte("pk4"), List: string(core.EligibleList), Index: 5},
		{OwnerAddress: []byte("pk5"), PublicKey: []byte("pk5"), List: string(core.EligibleList), Index: 6},
		{OwnerAddress: []byte("jailed0"), PublicKey: []byte("jailed0"), List: string(core.JailedList), Index: 7},
	}
	require.Nil(t, ihgs.SetEpochValidatorsInfo(epoch, validatorsInfo))

	epochStartBlock := &block.Block{
		Header: &block.BlockHeader{
			Nonce:        10,
			PrevRandSeed: []byte("rand seed"),
			IsEpochStart: true,
			Epoch:        epoch,
		},
	}

	ihgs.EpochStartPrepare(epochStartBlock)

	// the computed leaving list must be stored on the epoch config, not discarded
	keys, err := ihgs.GetAllLeavingValidatorsKeys(epoch, false)
	require.Nil(t, err)
	require.Equal(t, 1, len(keys))
	assert.Equal(t, []byte("jailed0"), keys[0])
}

func createEpochStartNodesCoordinator(t *testing.T) *indexHashedNodesCoordinatorWithRater {
	arguments := createArguments()
	arguments.ConsensusGroupSize = 21
	arguments.Shuffler = createShufflerWithNodesToShuffle(t, 21, 4)
	arguments.ElectedNodes = createDummyNodesList(21, "elected")
	arguments.EligibleNodes = createDummyNodesList(0, "eligible")

	ihgs, err := NewNodesCoordinator(arguments)
	require.Nil(t, err)

	return ihgs
}

func appendEpochValidatorsInfo(validatorsInfo []*state.ValidatorInfo, list core.PeerType, count int) []*state.ValidatorInfo {
	hasher := sha256.Sha256{}
	for i := 0; i < count; i++ {
		validatorsInfo = append(validatorsInfo, &state.ValidatorInfo{
			OwnerAddress: hasher.Compute(fmt.Sprintf("owner%s_%d", list, i)),
			PublicKey:    hasher.Compute(fmt.Sprintf("pk%s_%d", list, i)),
			List:         string(list),
			Index:        1,
		})
	}

	return validatorsInfo
}

func epochValidatorsInfoPubKeys(validatorsInfo []*state.ValidatorInfo, list core.PeerType) []string {
	pubKeys := make([]string, 0)
	for _, vi := range validatorsInfo {
		if vi.List == string(list) {
			pubKeys = append(pubKeys, string(vi.PublicKey))
		}
	}

	return pubKeys
}

func prepareEpochStart(ihgs *indexHashedNodesCoordinatorWithRater, epoch uint32) {
	ihgs.EpochStartPrepare(&block.Block{
		Header: &block.BlockHeader{
			PrevRandSeed: []byte("rand"),
			IsEpochStart: true,
			Epoch:        epoch,
		},
	})
}

func requireEpochNodesConfigWithConsensus(t *testing.T, ihgs *indexHashedNodesCoordinatorWithRater, epoch uint32) *epochNodesConfig {
	ihgs.mutNodesConfig.RLock()
	nodesConfig, ok := ihgs.nodesConfig[epoch]
	ihgs.mutNodesConfig.RUnlock()
	require.True(t, ok)
	require.Equal(t, 21, len(nodesConfig.electedList))

	consensusGroup, err := ihgs.ComputeConsensusGroup([]byte("rand"), 1, epoch)
	require.Nil(t, err)
	require.Equal(t, ihgs.ConsensusGroupSize(), len(consensusGroup))

	return nodesConfig
}

func requireNoEpochNodesConfig(t *testing.T, ihgs *indexHashedNodesCoordinatorWithRater, epoch uint32) {
	ihgs.mutNodesConfig.RLock()
	_, ok := ihgs.nodesConfig[epoch]
	ihgs.mutNodesConfig.RUnlock()
	require.False(t, ok)

	consensusGroup, err := ihgs.ComputeConsensusGroup([]byte("rand"), 1, epoch)
	require.Nil(t, consensusGroup)
	require.True(t, errors.Is(err, ErrEpochNodesConfigDoesNotExist))
}

func TestNodesCoordinator_EpochStart_FewElectedWithManyEligible(t *testing.T) {
	t.Parallel()

	for _, numElected := range []int{0, 1, 2, 3} {
		ihgs := createEpochStartNodesCoordinator(t)

		validatorsInfo := make([]*state.ValidatorInfo, 0)
		validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.ElectedList, numElected)
		validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.EligibleList, 30)
		require.Nil(t, ihgs.SetEpochValidatorsInfo(1, validatorsInfo))

		require.NotPanics(t, func() {
			prepareEpochStart(ihgs, 1)
		})

		nodesConfig := requireEpochNodesConfigWithConsensus(t, ihgs, 1)
		assert.Equal(t, numElected+30, len(nodesConfig.electedList)+len(nodesConfig.eligibleList))

		electedKeys := countPubKeys(nodesConfig.electedList)
		for _, pk := range epochValidatorsInfoPubKeys(validatorsInfo, core.ElectedList) {
			assert.Equal(t, 1, electedKeys[pk])
		}
	}
}

func TestNodesCoordinator_EpochStart_InactiveValidatorsNeverFillElected(t *testing.T) {
	t.Parallel()

	ihgs := createEpochStartNodesCoordinator(t)

	validatorsInfo := make([]*state.ValidatorInfo, 0)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.ElectedList, 20)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.InactiveList, 5)
	require.Nil(t, ihgs.SetEpochValidatorsInfo(1, validatorsInfo))

	prepareEpochStart(ihgs, 1)

	requireNoEpochNodesConfig(t, ihgs, 1)
}

func TestNodesCoordinator_EpochStart_NoElectedOrEligibleFilledFromJailed(t *testing.T) {
	t.Parallel()

	ihgs := createEpochStartNodesCoordinator(t)

	validatorsInfo := make([]*state.ValidatorInfo, 0)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.JailedList, 25)
	require.Nil(t, ihgs.SetEpochValidatorsInfo(1, validatorsInfo))

	prepareEpochStart(ihgs, 1)

	nodesConfig := requireEpochNodesConfigWithConsensus(t, ihgs, 1)
	require.Equal(t, 4, len(nodesConfig.leavingList))

	leavingKeys, err := ihgs.GetAllLeavingValidatorsKeys(1, false)
	require.Nil(t, err)
	require.Equal(t, 4, len(leavingKeys))

	resultKeys := countPubKeys(nodesConfig.electedList, nodesConfig.eligibleList)
	for _, pk := range leavingKeys {
		assert.Equal(t, 0, resultKeys[string(pk)])
	}

	allKeys := countPubKeys(nodesConfig.electedList, nodesConfig.eligibleList, nodesConfig.leavingList)
	for _, pk := range epochValidatorsInfoPubKeys(validatorsInfo, core.JailedList) {
		assert.Equal(t, 1, allKeys[pk])
	}
}

func TestNodesCoordinator_EpochStart_NoElectedOrEligibleAndTooFewJailedLeavesNoConfig(t *testing.T) {
	t.Parallel()

	ihgs := createEpochStartNodesCoordinator(t)

	validatorsInfo := make([]*state.ValidatorInfo, 0)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.JailedList, 20)
	require.Nil(t, ihgs.SetEpochValidatorsInfo(1, validatorsInfo))

	prepareEpochStart(ihgs, 1)

	requireNoEpochNodesConfig(t, ihgs, 1)
}

func TestNodesCoordinator_EpochStart_WaitingValidatorsNeverFillElected(t *testing.T) {
	t.Parallel()

	ihgs := createEpochStartNodesCoordinator(t)

	validatorsInfo := make([]*state.ValidatorInfo, 0)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.ElectedList, 20)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.WaitingList, 2)
	require.Nil(t, ihgs.SetEpochValidatorsInfo(1, validatorsInfo))

	prepareEpochStart(ihgs, 1)

	requireNoEpochNodesConfig(t, ihgs, 1)
}

func TestNodesCoordinator_EpochStart_ElectedBelowNodesFilledFromJailed(t *testing.T) {
	t.Parallel()

	ihgs := createEpochStartNodesCoordinator(t)

	validatorsInfo := make([]*state.ValidatorInfo, 0)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.ElectedList, 20)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.JailedList, 1)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.WaitingList, 2)
	require.Nil(t, ihgs.SetEpochValidatorsInfo(1, validatorsInfo))

	prepareEpochStart(ihgs, 1)

	nodesConfig := requireEpochNodesConfigWithConsensus(t, ihgs, 1)

	electedKeys := countPubKeys(nodesConfig.electedList)
	for _, pk := range epochValidatorsInfoPubKeys(validatorsInfo, core.JailedList) {
		assert.Equal(t, 1, electedKeys[pk])
	}

	resultKeys := countPubKeys(nodesConfig.electedList, nodesConfig.eligibleList)
	waitingKeys := countPubKeys(nodesConfig.waitingList)
	for _, pk := range epochValidatorsInfoPubKeys(validatorsInfo, core.WaitingList) {
		assert.Equal(t, 0, resultKeys[pk])
		assert.Equal(t, 1, waitingKeys[pk])
	}
}

func TestNodesCoordinator_EpochStart_EnoughValidatorsKeepsWaitingAndJailedOut(t *testing.T) {
	t.Parallel()

	ihgs := createEpochStartNodesCoordinator(t)

	validatorsInfo := make([]*state.ValidatorInfo, 0)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.ElectedList, 21)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.EligibleList, 5)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.WaitingList, 3)
	validatorsInfo = appendEpochValidatorsInfo(validatorsInfo, core.JailedList, 2)
	require.Nil(t, ihgs.SetEpochValidatorsInfo(1, validatorsInfo))

	prepareEpochStart(ihgs, 1)

	nodesConfig := requireEpochNodesConfigWithConsensus(t, ihgs, 1)
	require.Equal(t, 5, len(nodesConfig.eligibleList))

	expectedWaiting := epochValidatorsInfoPubKeys(validatorsInfo, core.WaitingList)
	sort.Strings(expectedWaiting)
	actualWaiting := make([]string, 0, len(nodesConfig.waitingList))
	for _, v := range nodesConfig.waitingList {
		actualWaiting = append(actualWaiting, string(v.PubKey()))
	}
	assert.Equal(t, expectedWaiting, actualWaiting)

	resultKeys := countPubKeys(nodesConfig.electedList, nodesConfig.eligibleList)
	for _, pk := range epochValidatorsInfoPubKeys(validatorsInfo, core.JailedList) {
		assert.Equal(t, 0, resultKeys[pk])
	}

	previouslyElectedNowEligible := 0
	eligibleKeys := countPubKeys(nodesConfig.eligibleList)
	for _, pk := range epochValidatorsInfoPubKeys(validatorsInfo, core.ElectedList) {
		assert.Equal(t, 1, resultKeys[pk])
		previouslyElectedNowEligible += eligibleKeys[pk]
	}
	assert.Equal(t, 4, previouslyElectedNowEligible)
}
