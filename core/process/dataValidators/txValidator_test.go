package dataValidators_test

import (
	"bytes"
	"errors"
	"fmt"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/fork"
	"github.com/klever-io/klever-go/core/kapp"
	kappcontroller "github.com/klever-io/klever-go/core/kapp/kappController"
	"github.com/klever-io/klever-go/core/process"
	"github.com/klever-io/klever-go/core/process/dataValidators"
	"github.com/klever-io/klever-go/core/process/interceptors/processor"
	"github.com/klever-io/klever-go/crypto"
	cryptoMock "github.com/klever-io/klever-go/crypto/mock"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/retriever"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/memorydb"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/klever-io/klever-go/tools/check"
	"github.com/stretchr/testify/assert"
)

var storageTest = initStore().GetStorer(retriever.TransactionUnit)

func initStore() *retriever.ChainStorer {
	store := retriever.NewChainStorer()
	store.AddStorer(retriever.TransactionUnit, generateTestUnit())
	store.AddStorer(retriever.BlockUnit, generateTestUnit())
	return store
}

func getKAppController() kapp.KAppController {
	marshalizerMock := &mock.ProtoMarshalizerMock{}

	accMock := &mock.AccountsStub{
		CommitCalled: func() ([]byte, error) {
			return nil, nil
		},
	}

	accCacher, _ := state.NewAccountsCacher(
		state.ArgsAcccountCacher{
			Accounts: accMock,
			Kapps:    accMock,
			Peers:    accMock,
		},
	)
	epochNotifier := &mock.EpochNotifierStub{}
	forkController, _ := fork.NewForkController(config.EnableEpochs{
		ClaimKFI:              0,
		ProcessorFlowITOPrice: 0,
		FixStakingBuckets:     0,
		KdaFpr:                0,
	}, epochNotifier)

	argsKapp := kappcontroller.ArgsNewKApp{
		Hasher:         &mock.HasherStub{},
		Marshalizer:    marshalizerMock,
		PubkeyConv:     cryptoMock.NewPubkeyConverterMock(32),
		ForkController: forkController,
		AccountsCacher: accCacher,
		RatingsData:    &mock.RatingsInfoMock{},
	}

	kAppController, _ := kappcontroller.NewKappController(argsKapp)

	_ = kAppController.GetValidatorsKApp().SetAccountsCacher(accCacher)
	return kAppController
}

func generateTestUnit() storage.Storer {
	storer, _ := storageUnit.NewStorageUnit(
		generateTestCache(),
		memorydb.New(),
	)

	return storer
}

func generateTestCache() storage.Cacher {
	cache, _ := storageUnit.NewCache(storageUnit.CacheConfig{Type: storageUnit.LRUCache, Capacity: 1000, Shards: 1, SizeInBytes: 0})
	return cache
}

func getAccAdapter(balance int64) *mock.AccountsStub {
	accDB := &mock.AccountsStub{}
	accDB.GetExistingAccountCalled = func(address []byte) (handler state.AccountHandler, e error) {
		acc, _ := state.NewUserAccount(address)
		acc.Balance = balance

		return acc, nil
	}

	return accDB
}

func generateTxValidator() process.TxValidator {
	adb := getAccAdapter(0)

	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:         adb,
		TxStorer:         storageTest,
		DataPool:         getTxPoolsHolder(),
		WhiteListHandler: &mock.WhiteListHandlerStub{},
		PubkeyConverter:  mock.NewPubkeyConverterMock(32),
		SingleSigner: &cryptoMock.SingleSignerStub{
			VerifyCalled: func(public crypto.PublicKey, msg, sig []byte) error {
				if bytes.Equal(sig, []byte("invalidSignature")) {
					return common.ErrInvalidSignature
				}
				return nil
			},
		},
		KeyGen: &cryptoMock.KeyGenMock{
			PublicKeyFromByteArrayMock: func(b []byte) (crypto.PublicKey, error) {
				return &cryptoMock.PublicKeyMock{}, nil
			},
		},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	return txValidator
}

func getTxPoolsHolder() retriever.PoolsHolder {
	return &mock.PoolsHolderStub{
		TransactionsCalled: func() retriever.ShardedDataCacherNotifier {
			return mock.NewShardedDataStub()
		},
	}
}

func getTxValidatorHandler(
	sndAddr []byte,
	fee int64,
	nonce uint64,
) process.TxValidatorHandler {
	return &mock.TxValidatorHandlerStub{
		SenderAddressCalled: func() []byte {
			return sndAddr
		},
		FeeCalled: func() int64 {
			return fee
		},
		KDAFeeCalled: func() data.KDAFeeHandler {
			return nil
		},
		NonceCalled: func() uint64 {
			return nonce
		},
		SignatureCalled: func() [][]byte {
			return [][]byte{
				bytes.Repeat([]byte{0x00}, 32),
			}
		},
	}
}

func TestNewTxValidator_NilAccountsShouldErr(t *testing.T) {
	t.Parallel()

	txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             nil,
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	assert.Nil(t, txValidator)
	assert.Equal(t, common.ErrNilAccountsAdapter, err)
}

func TestTxValidator_NewValidatorNilWhiteListHandlerShouldErr(t *testing.T) {
	t.Parallel()

	adb := getAccAdapter(0)
	txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             adb,
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     nil,
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	assert.Nil(t, txValidator)
	assert.Equal(t, common.ErrNilWhiteListHandler, err)
}

func TestNewTxValidator_NilTxStorerShouldErr(t *testing.T) {
	t.Parallel()

	txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             getAccAdapter(0),
		TxStorer:             nil,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	assert.Nil(t, txValidator)
	assert.Equal(t, process.ErrNilStorage, err)
}

func TestNewTxValidator_NilDataPoolShouldErr(t *testing.T) {
	t.Parallel()

	txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             getAccAdapter(0),
		TxStorer:             storageTest,
		DataPool:             nil,
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	assert.Nil(t, txValidator)
	assert.Equal(t, common.ErrNilDataPoolHolder, err)
}

func TestNewTxValidator_NilPubkeyConverterShouldErr(t *testing.T) {
	t.Parallel()

	adb := getAccAdapter(0)
	txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             adb,
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      nil,
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	assert.Nil(t, txValidator)
	assert.True(t, errors.Is(err, common.ErrNilPubkeyConverter))
}

func TestNewTxValidator_NilSingleSignerShouldErr(t *testing.T) {
	t.Parallel()

	txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             getAccAdapter(0),
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         nil,
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	assert.Nil(t, txValidator)
	assert.Equal(t, common.ErrNilSingleSigner, err)
}

func TestNewTxValidator_NilKeyGenShouldErr(t *testing.T) {
	t.Parallel()

	txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             getAccAdapter(0),
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               nil,
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	assert.Nil(t, txValidator)
	assert.Equal(t, common.ErrNilKeyGen, err)
}

func TestNewTxValidator_NilKAppControllerShouldErr(t *testing.T) {
	t.Parallel()

	txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             getAccAdapter(0),
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       nil,
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	assert.Nil(t, txValidator)
	assert.Equal(t, common.ErrNilKAppController, err)
}

func TestNewTxValidator_ShouldWork(t *testing.T) {
	t.Parallel()

	adb := getAccAdapter(0)
	txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             adb,
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	assert.Nil(t, err)
	assert.NotNil(t, txValidator)

	result := txValidator.IsInterfaceNil()
	assert.Equal(t, false, result)
}

func TestTxValidator_CheckTxValidityAccountBalanceIsLessThanTxTotalValueShouldReturnFalse(t *testing.T) {
	t.Parallel()

	fee := int64(1000)
	accountBalance := int64(10)
	nonce := uint64(10)

	adb := getAccAdapter(accountBalance)
	txValidator, err := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             adb,
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})
	assert.Nil(t, err)

	addressMock := []byte("address")
	txValidatorHandler := getTxValidatorHandler(addressMock, fee, nonce)

	result := txValidator.CheckTxValidity(txValidatorHandler)
	assert.NotNil(t, result)
	assert.True(t, errors.Is(result, process.ErrInsufficientFunds))
}

func TestTxValidator_CheckTxValidityAccountNotExitsShouldReturnFalse(t *testing.T) {
	t.Parallel()

	accDB := &mock.AccountsStub{}
	accDB.GetExistingAccountCalled = func(address []byte) (handler state.AccountHandler, e error) {
		return nil, errors.New("cannot find account")
	}
	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             accDB,
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	addressMock := []byte("address")
	txValidatorHandler := getTxValidatorHandler(addressMock, 0, 0)

	result := txValidator.CheckTxValidity(txValidatorHandler)
	assert.True(t, errors.Is(result, process.ErrAccountNotFound))
}

func TestTxValidator_CheckTxValidityAccountNotExitsButWhiteListed(t *testing.T) {
	t.Parallel()

	newValidator := func(t *testing.T) process.TxValidator {
		accDB := &mock.AccountsStub{}
		accDB.GetExistingAccountCalled = func(address []byte) (handler state.AccountHandler, e error) {
			return nil, common.ErrAccNotFound
		}
		return generateWhiteListedTxValidator(t, accDB, getTxPoolsHolder(), []byte("mock hash"))
	}

	newInterceptedTx := func(sig []byte) process.TxValidatorHandler {
		txValidatorHandler := getTxValidatorHandler([]byte("address"), 0, 0)
		txValidatorHandler.(*mock.TxValidatorHandlerStub).SignatureCalled = func() [][]byte {
			return [][]byte{sig}
		}
		return struct {
			process.InterceptedData
			process.TxValidatorHandler
		}{
			InterceptedData:    &mock.InterceptedDataStub{},
			TxValidatorHandler: txValidatorHandler,
		}
	}

	t.Run("signed by the sender should work", func(t *testing.T) {
		t.Parallel()

		err := newValidator(t).CheckTxValidity(newInterceptedTx(bytes.Repeat([]byte{0x01}, 32)))
		assert.Nil(t, err)
	})
	t.Run("invalid signature should err", func(t *testing.T) {
		t.Parallel()

		err := newValidator(t).CheckTxValidity(newInterceptedTx([]byte("invalidSignature")))
		assert.Equal(t, common.ErrInvalidSignature, err)
	})
	t.Run("other account errors should err", func(t *testing.T) {
		t.Parallel()

		failingDB := &mock.AccountsStub{}
		failingDB.GetExistingAccountCalled = func(address []byte) (handler state.AccountHandler, e error) {
			return nil, errors.New("trie load failed")
		}
		validator := generateWhiteListedTxValidator(t, failingDB, getTxPoolsHolder(), []byte("mock hash"))

		err := validator.CheckTxValidity(newInterceptedTx(bytes.Repeat([]byte{0x01}, 32)))
		assert.ErrorIs(t, err, process.ErrAccountNotFound)
	})
}

func TestTxValidator_CheckTxValidityWrongAccountTypeShouldReturnFalse(t *testing.T) {
	t.Parallel()

	accDB := &mock.AccountsStub{}
	accDB.GetExistingAccountCalled = func(address []byte) (handler state.AccountHandler, e error) {
		return state.NewPeerAccount(address)
	}

	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             accDB,
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	addressMock := []byte("address")
	txValidatorHandler := getTxValidatorHandler(addressMock, 0, 0)

	result := txValidator.CheckTxValidity(txValidatorHandler)
	assert.True(t, errors.Is(result, process.ErrWrongTypeAssertion))
}

func TestTxValidator_CheckTxValidityTxIsOkShouldReturnTrue(t *testing.T) {
	t.Parallel()

	txValidator := generateTxValidator()

	addressMock := []byte("address")
	txValidatorHandler := getTxValidatorHandler(addressMock, 0, 0)

	interceptedTx := struct {
		process.InterceptedData
		process.TxValidatorHandler
	}{
		InterceptedData:    &mock.InterceptedDataStub{},
		TxValidatorHandler: txValidatorHandler,
	}

	result := txValidator.CheckTxValidity(interceptedTx)
	assert.Nil(t, result)
}

func TestTxValidator_CheckTxWhiteList_ShouldReturnNilForWhitelistedTx(t *testing.T) {
	t.Parallel()

	adb := getAccAdapter(0)
	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts: adb,
		TxStorer: storageTest,
		DataPool: getTxPoolsHolder(),
		WhiteListHandler: &mock.WhiteListHandlerStub{
			IsWhiteListedCalled: func(interceptedData process.InterceptedData) bool {
				return true
			},
		},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	whitelistedTx := &mock.InterceptedDataStub{}

	err := txValidator.CheckTxWhiteList(whitelistedTx)
	assert.Nil(t, err)
}

func TestTxValidator_CheckTxValidity_DisabledAccountShouldReturnNil(t *testing.T) {
	t.Parallel()

	adb := getAccAdapter(0)
	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts: adb,
		TxStorer: storageTest,
		DataPool: getTxPoolsHolder(),
		WhiteListHandler: &mock.WhiteListHandlerStub{
			IsWhiteListedCalled: func(interceptedData process.InterceptedData) bool {
				return true
			},
		},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	addressMock := []byte("address")
	txValidatorHandler := getTxValidatorHandler(addressMock, 0, 0)

	adb.GetExistingAccountCalled = func(address []byte) (handler state.AccountHandler, e error) {
		return nil, nil
	}

	result := txValidator.CheckTxValidity(txValidatorHandler)
	assert.Nil(t, result)
}

func TestTxValidator_CheckTxValidity_InvalidSignerShouldReturnError(t *testing.T) {
	t.Parallel()

	txValidator := generateTxValidator()

	addressMock := []byte("address")
	txValidatorHandler := getTxValidatorHandler(addressMock, 0, 0)

	interceptedTx := struct {
		process.InterceptedData
		process.TxValidatorHandler
	}{
		InterceptedData:    &mock.InterceptedDataStub{},
		TxValidatorHandler: txValidatorHandler,
	}

	txValidatorHandler.(*mock.TxValidatorHandlerStub).SignatureCalled = func() [][]byte {
		return [][]byte{[]byte("invalidSignature")}
	}

	result := txValidator.CheckTxValidity(interceptedTx)
	assert.NotNil(t, result)
	assert.Equal(t, common.ErrInvalidSignature, result)
}

func makeAddressMock(address string) []byte {
	result := make([]byte, 32)
	copy(result, []byte(address))
	return result
}

func TestTxValidator_CheckTxValidity_InvalidPubKeyShouldReturnError(t *testing.T) {
	t.Parallel()

	addressMock := makeAddressMock("address")
	// Mock permission to have high threshold
	adb := &mock.AccountsStub{}
	adb.GetExistingAccountCalled = func(address []byte) (handler state.AccountHandler, e error) {
		acc, _ := state.NewUserAccount(address)
		acc.Permissions = []*state.Permission{
			{
				Threshold: 10,
				Signers: []*state.Key{
					{Address: addressMock, Weight: 1},
				},
			},
		}

		return acc, nil
	}

	expectedErr := errors.New("invalid public key")
	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:         adb,
		TxStorer:         storageTest,
		DataPool:         getTxPoolsHolder(),
		WhiteListHandler: &mock.WhiteListHandlerStub{},
		PubkeyConverter:  mock.NewPubkeyConverterMock(32),
		SingleSigner:     &cryptoMock.SingleSignerStub{},
		KeyGen: &cryptoMock.KeyGenMock{
			PublicKeyFromByteArrayMock: func(b []byte) (crypto.PublicKey, error) {
				return nil, expectedErr
			},
		},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	txValidatorHandler := getTxValidatorHandler(addressMock, 0, 0)

	interceptedTx := struct {
		process.InterceptedData
		process.TxValidatorHandler
	}{
		InterceptedData:    &mock.InterceptedDataStub{},
		TxValidatorHandler: txValidatorHandler,
	}

	err := txValidator.CheckTxValidity(interceptedTx)
	assert.NotNil(t, err)
	assert.Equal(t, expectedErr, err)
}

func TestTxValidator_CheckTxValidity_ThresholdNotReachedShouldReturnError(t *testing.T) {
	t.Parallel()

	addressMock := makeAddressMock("address")
	// Mock permission to have high threshold
	adb := &mock.AccountsStub{}
	adb.GetExistingAccountCalled = func(address []byte) (handler state.AccountHandler, e error) {
		acc, _ := state.NewUserAccount(address)
		acc.Permissions = []*state.Permission{
			{
				Threshold: 10,
				Signers: []*state.Key{
					{Address: addressMock, Weight: 1},
				},
			},
		}

		return acc, nil
	}

	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:         adb,
		TxStorer:         storageTest,
		DataPool:         getTxPoolsHolder(),
		WhiteListHandler: &mock.WhiteListHandlerStub{},
		PubkeyConverter:  mock.NewPubkeyConverterMock(32),
		SingleSigner:     &cryptoMock.SingleSignerStub{},
		KeyGen: &cryptoMock.KeyGenMock{
			PublicKeyFromByteArrayMock: func(b []byte) (crypto.PublicKey, error) {
				return &cryptoMock.PublicKeyMock{}, nil
			},
		},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	txValidatorHandler := getTxValidatorHandler(addressMock, 0, 0)

	interceptedTx := struct {
		process.InterceptedData
		process.TxValidatorHandler
	}{
		InterceptedData:    &mock.InterceptedDataStub{},
		TxValidatorHandler: txValidatorHandler,
	}

	err := txValidator.CheckTxValidity(interceptedTx)
	assert.NotNil(t, err)
	assert.Contains(t, err.Error(), common.ErrSignatureThreshold.Error())
}

func TestTxValidator_CheckTxValidity_NoUserPermissionShouldReturnError(t *testing.T) {
	t.Parallel()

	addressMock := makeAddressMock("address")
	// Mock permission to have high threshold
	adb := &mock.AccountsStub{}
	adb.GetExistingAccountCalled = func(address []byte) (handler state.AccountHandler, e error) {
		acc, _ := state.NewUserAccount(address)
		acc.Permissions = []*state.Permission{
			{
				Type:      state.Permission_User,
				Threshold: 1,
				Signers: []*state.Key{
					{Address: addressMock, Weight: 1},
				},
				Operations: []byte{0x01},
			},
		}

		return acc, nil
	}

	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:         adb,
		TxStorer:         storageTest,
		DataPool:         getTxPoolsHolder(),
		WhiteListHandler: &mock.WhiteListHandlerStub{},
		PubkeyConverter:  mock.NewPubkeyConverterMock(32),
		SingleSigner:     &cryptoMock.SingleSignerStub{},
		KeyGen: &cryptoMock.KeyGenMock{
			PublicKeyFromByteArrayMock: func(b []byte) (crypto.PublicKey, error) {
				return &cryptoMock.PublicKeyMock{}, nil
			},
		},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	txValidatorHandler := getTxValidatorHandler(addressMock, 0, 0)
	txValidatorHandler.(*mock.TxValidatorHandlerStub).ValidatePermissionOperationCalled = func(permission []byte) error {
		if len(permission) > core.MaxOperationsSize {
			return common.ErrInvalidPermission
		}

		contractType := transaction.TXContract_ClaimContractType

		if !transaction.CheckPermissionGrantedForContract(permission, contractType) {
			return common.ErrNoPermission
		}

		return nil
	}

	interceptedTx := struct {
		process.InterceptedData
		process.TxValidatorHandler
	}{
		InterceptedData:    &mock.InterceptedDataStub{},
		TxValidatorHandler: txValidatorHandler,
	}

	err := txValidator.CheckTxValidity(interceptedTx)
	assert.Equal(t, common.ErrNoPermission, err)
}

func TestTxValidator_CheckTxValidity_UserPermissionShouldWork(t *testing.T) {
	t.Parallel()

	addressMock := makeAddressMock("address")
	// Mock permission to have high threshold
	adb := &mock.AccountsStub{}
	adb.GetExistingAccountCalled = func(address []byte) (handler state.AccountHandler, e error) {
		acc, _ := state.NewUserAccount(address)
		acc.Permissions = []*state.Permission{
			{
				Type:      state.Permission_User,
				Threshold: 1,
				Signers: []*state.Key{
					{Address: addressMock, Weight: 1},
				},
				Operations: []byte{0x01},
			},
		}

		return acc, nil
	}

	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:         adb,
		TxStorer:         storageTest,
		DataPool:         getTxPoolsHolder(),
		WhiteListHandler: &mock.WhiteListHandlerStub{},
		PubkeyConverter:  mock.NewPubkeyConverterMock(32),
		SingleSigner:     &cryptoMock.SingleSignerStub{},
		KeyGen: &cryptoMock.KeyGenMock{
			PublicKeyFromByteArrayMock: func(b []byte) (crypto.PublicKey, error) {
				return &cryptoMock.PublicKeyMock{}, nil
			},
		},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	txValidatorHandler := getTxValidatorHandler(addressMock, 0, 0)
	txValidatorHandler.(*mock.TxValidatorHandlerStub).ValidatePermissionOperationCalled = func(permission []byte) error {
		if len(permission) > core.MaxOperationsSize {
			return common.ErrInvalidPermission
		}

		contractType := transaction.TXContract_TransferContractType

		if !transaction.CheckPermissionGrantedForContract(permission, contractType) {
			return common.ErrNoPermission
		}

		return nil
	}

	interceptedTx := struct {
		process.InterceptedData
		process.TxValidatorHandler
	}{
		InterceptedData:    &mock.InterceptedDataStub{},
		TxValidatorHandler: txValidatorHandler,
	}

	err := txValidator.CheckTxValidity(interceptedTx)
	assert.Nil(t, err)
}

func TestTxValidator_IsInterfaceNil(t *testing.T) {
	t.Parallel()

	adb := getAccAdapter(0)
	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts:             adb,
		TxStorer:             storageTest,
		DataPool:             getTxPoolsHolder(),
		WhiteListHandler:     &mock.WhiteListHandlerStub{},
		PubkeyConverter:      mock.NewPubkeyConverterMock(32),
		SingleSigner:         &cryptoMock.SingleSignerStub{},
		KeyGen:               &cryptoMock.KeyGenMock{},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})
	_ = txValidator
	txValidator = nil

	assert.True(t, check.IfNil(txValidator))
}

func TestTxValidator_CheckDup(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		txHash        []byte
		inPool        bool
		inStorage     bool
		expectedError error
	}{
		{
			name:          "transaction not found anywhere",
			txHash:        []byte("tx1"),
			inPool:        false,
			inStorage:     false,
			expectedError: nil,
		},
		{
			name:          "transaction found in pool",
			txHash:        []byte("tx2"),
			inPool:        true,
			inStorage:     false,
			expectedError: common.ErrDupTransaction,
		},
		{
			name:          "transaction found in storage",
			txHash:        []byte("tx3"),
			inPool:        false,
			inStorage:     true,
			expectedError: fmt.Errorf("%w: storer", common.ErrDupTransaction),
		},
	}

	for _, tt := range tests {
		tc := tt // capture range variable
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			// Arrange
			poolsHolder := &mock.PoolsHolderStub{
				TransactionsCalled: func() retriever.ShardedDataCacherNotifier {
					return &mock.ShardedDataStub{
						SearchFirstDataCalled: func(key []byte) (value interface{}, ok bool) {
							return "tx", tc.inPool
						},
					}
				},
			}

			storerMock := &mock.StorerStub{
				HasCalled: func(key []byte) error {
					if tc.inStorage {
						return nil // nil means key exists
					}
					return errors.New("not found")
				},
			}

			txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
				Accounts:             getAccAdapter(0),
				TxStorer:             storerMock,
				DataPool:             poolsHolder,
				WhiteListHandler:     &mock.WhiteListHandlerStub{},
				PubkeyConverter:      mock.NewPubkeyConverterMock(32),
				SingleSigner:         &cryptoMock.SingleSignerStub{},
				KeyGen:               &cryptoMock.KeyGenMock{},
				KAppController:       getKAppController(),
				FeeHandler:           &mock.FeeHandlerStub{},
				MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
			})

			// Act
			err := txValidator.CheckDup(tc.txHash)

			// Assert
			assert.Equal(t, err, tc.expectedError)
		})
	}
}

func generateWhiteListedTxValidator(t *testing.T, adb state.AccountsAdapter, pools retriever.PoolsHolder, expectedHash []byte) process.TxValidator {
	txValidator, _ := dataValidators.NewTxValidator(dataValidators.ArgsTxValidator{
		Accounts: adb,
		TxStorer: storageTest,
		DataPool: pools,
		WhiteListHandler: &mock.WhiteListHandlerStub{
			IsWhiteListedCalled: func(interceptedData process.InterceptedData) bool {
				return true
			},
		},
		PubkeyConverter: mock.NewPubkeyConverterMock(32),
		SingleSigner: &cryptoMock.SingleSignerStub{
			VerifyCalled: func(public crypto.PublicKey, msg, sig []byte) error {
				assert.Equal(t, expectedHash, msg)
				if bytes.Equal(sig, []byte("invalidSignature")) {
					return common.ErrInvalidSignature
				}
				return nil
			},
		},
		KeyGen: &cryptoMock.KeyGenMock{
			PublicKeyFromByteArrayMock: func(b []byte) (crypto.PublicKey, error) {
				return &cryptoMock.PublicKeyMock{}, nil
			},
		},
		KAppController:       getKAppController(),
		FeeHandler:           &mock.FeeHandlerStub{},
		MaxNonceDeltaAllowed: core.MaxTxNonceDeltaAllowed,
	})

	return txValidator
}

func TestTxValidator_CheckTxValidity_WhiteListedInvalidSignatureShouldErr(t *testing.T) {
	t.Parallel()

	txValidator := generateWhiteListedTxValidator(t, getAccAdapter(0), getTxPoolsHolder(), []byte("mock hash"))

	txValidatorHandler := getTxValidatorHandler([]byte("address"), 0, 0)
	txValidatorHandler.(*mock.TxValidatorHandlerStub).SignatureCalled = func() [][]byte {
		return [][]byte{[]byte("invalidSignature")}
	}
	interceptedTx := struct {
		process.InterceptedData
		process.TxValidatorHandler
	}{
		InterceptedData:    &mock.InterceptedDataStub{},
		TxValidatorHandler: txValidatorHandler,
	}

	err := txValidator.CheckTxValidity(interceptedTx)
	assert.Equal(t, common.ErrInvalidSignature, err)
}

func TestTxValidator_CheckTxValidity_WhiteListedSkipsNonceAndBalance(t *testing.T) {
	t.Parallel()

	txValidator := generateWhiteListedTxValidator(t, getAccAdapter(0), getTxPoolsHolder(), []byte("mock hash"))

	// nonce beyond the allowed delta and a fee the empty account cannot pay
	txValidatorHandler := getTxValidatorHandler([]byte("address"), 100, core.MaxTxNonceDeltaAllowed+10)
	interceptedTx := struct {
		process.InterceptedData
		process.TxValidatorHandler
	}{
		InterceptedData:    &mock.InterceptedDataStub{},
		TxValidatorHandler: txValidatorHandler,
	}

	err := txValidator.CheckTxValidity(interceptedTx)
	assert.Nil(t, err)
}

func TestTxValidator_CheckTxValidity_SameSignerTwiceShouldErr(t *testing.T) {
	t.Parallel()

	txValidator := generateTxValidator()

	// two distinct valid signatures from the single owner key must count once
	txValidatorHandler := getTxValidatorHandler([]byte("address"), 0, 0)
	txValidatorHandler.(*mock.TxValidatorHandlerStub).SignatureCalled = func() [][]byte {
		return [][]byte{bytes.Repeat([]byte{0x01}, 32), bytes.Repeat([]byte{0x02}, 32)}
	}

	err := txValidator.CheckTxValidity(txValidatorHandler)
	assert.Equal(t, common.ErrInvalidSignature, err)
}

type requestedTxStub struct {
	*mock.InterceptedDataStub
	*mock.TxValidatorHandlerStub
	tx *transaction.Transaction
}

func (r *requestedTxStub) Hash() []byte                         { return r.InterceptedDataStub.Hash() }
func (r *requestedTxStub) Transaction() data.TransactionHandler { return r.tx }
func (r *requestedTxStub) IsInterfaceNil() bool                 { return r == nil }

func newRequestedTx(hash []byte, sig []byte) *requestedTxStub {
	txValidatorHandler := getTxValidatorHandler([]byte("address"), 0, 0).(*mock.TxValidatorHandlerStub)
	txValidatorHandler.SignatureCalled = func() [][]byte {
		return [][]byte{sig}
	}

	return &requestedTxStub{
		InterceptedDataStub: &mock.InterceptedDataStub{
			HashCalled: func() []byte { return hash },
		},
		TxValidatorHandlerStub: txValidatorHandler,
		tx: &transaction.Transaction{
			RawData:   &transaction.Transaction_Raw{Nonce: 1},
			Signature: [][]byte{sig},
		},
	}
}

// kept here as a cross-package test: it runs the real txValidator behind TxInterceptorProcessor
func TestTxInterceptorProcessor_RequestedTxWithInvalidSignatureKeepsTheHashWhitelisted(t *testing.T) {
	t.Parallel()

	// KLR-74: a same-hash variant with a corrupted signature answers the
	// request first; it must not reach the pool, so the valid copy still can
	pool := make(map[string]*transaction.Transaction)
	poolStub := mock.NewShardedDataStub()
	poolStub.AddDataCalled = func(key []byte, value interface{}, _ int, _ string) {
		if _, exists := pool[string(key)]; !exists {
			pool[string(key)] = value.(*transaction.Transaction)
		}
	}
	poolStub.SearchFirstDataCalled = func(key []byte) (interface{}, bool) {
		tx, exists := pool[string(key)]
		return tx, exists
	}
	pools := &mock.PoolsHolderStub{
		TransactionsCalled: func() retriever.ShardedDataCacherNotifier {
			return poolStub
		},
	}

	hash := []byte("requested tx hash")
	txip, _ := processor.NewTxInterceptorProcessor(&processor.ArgTxInterceptorProcessor{
		TxDataCache: poolStub,
		TxValidator: generateWhiteListedTxValidator(t, getAccAdapter(0), pools, hash),
	})

	receive := func(requestedTx *requestedTxStub) error {
		err := txip.Validate(requestedTx, "peer")
		if err != nil {
			return err
		}
		return txip.Save(requestedTx, "peer", "")
	}

	poisoned := newRequestedTx(hash, []byte("invalidSignature"))
	assert.Equal(t, common.ErrInvalidSignature, receive(poisoned))
	assert.Empty(t, pool)

	valid := newRequestedTx(hash, bytes.Repeat([]byte{0x01}, 32))
	assert.Nil(t, receive(valid))
	assert.Same(t, valid.tx, pool[string(hash)])
}

func TestTxInterceptorProcessor_RequestedTxCheckedAgainstOlderPermissionFreesTheRequest(t *testing.T) {
	t.Parallel()

	// during sync a requested tx is checked against the state before its block: here the
	// owner permission still needs two signatures, while the tx was signed after it dropped to one
	hash := []byte("requested tx hash")
	accDB := &mock.AccountsStub{}
	accDB.GetExistingAccountCalled = func(address []byte) (state.AccountHandler, error) {
		acc, _ := state.NewUserAccount(address)
		acc.SetPermissions([]*state.Permission{{
			ID:        0,
			Type:      state.Permission_Owner,
			Threshold: 2,
			Signers:   []*state.Key{{Address: address, Weight: 1}},
		}})
		return acc, nil
	}

	removed := make([]string, 0)
	txip, _ := processor.NewTxInterceptorProcessor(&processor.ArgTxInterceptorProcessor{
		TxDataCache: mock.NewShardedDataStub(),
		TxValidator: generateWhiteListedTxValidator(t, accDB, getTxPoolsHolder(), hash),
		RequestedItemsHandler: &mock.RequestedItemsHandlerStub{
			HasCalled: func(key string) bool {
				return key == string(hash)
			},
			RemoveCalled: func(key string) {
				removed = append(removed, key)
			},
		},
	})

	err := txip.Validate(newRequestedTx(hash, bytes.Repeat([]byte{0x01}, 32)), "peer")
	assert.ErrorIs(t, err, common.ErrSignatureThreshold)
	assert.Equal(t, []string{string(hash)}, removed)
}

func TestTxInterceptorProcessor_AnotherAnswerToAPooledRequestSkipsTheAccountRead(t *testing.T) {
	t.Parallel()

	// a request goes to several peers; once one answer is in the pool the others
	// must not repeat the account read, which takes the accounts lock (KLC-2874)
	hash := []byte("requested tx hash")
	pool := make(map[string]*transaction.Transaction)
	poolStub := mock.NewShardedDataStub()
	poolStub.AddDataCalled = func(key []byte, value interface{}, _ int, _ string) {
		if _, exists := pool[string(key)]; !exists {
			pool[string(key)] = value.(*transaction.Transaction)
		}
	}
	poolStub.SearchFirstDataCalled = func(key []byte) (interface{}, bool) {
		tx, exists := pool[string(key)]
		return tx, exists
	}
	pools := &mock.PoolsHolderStub{
		TransactionsCalled: func() retriever.ShardedDataCacherNotifier {
			return poolStub
		},
	}

	accDB := getAccAdapter(0)
	numAccountReads := 0
	getAccount := accDB.GetExistingAccountCalled
	accDB.GetExistingAccountCalled = func(address []byte) (state.AccountHandler, error) {
		numAccountReads++
		return getAccount(address)
	}

	txip, _ := processor.NewTxInterceptorProcessor(&processor.ArgTxInterceptorProcessor{
		TxDataCache: poolStub,
		TxValidator: generateWhiteListedTxValidator(t, accDB, pools, hash),
		RequestedItemsHandler: &mock.RequestedItemsHandlerStub{
			HasCalled: func(key string) bool {
				return key == string(hash)
			},
		},
	})

	receive := func(requestedTx *requestedTxStub) error {
		err := txip.Validate(requestedTx, "peer")
		if err != nil {
			return err
		}
		return txip.Save(requestedTx, "peer", "")
	}

	first := newRequestedTx(hash, bytes.Repeat([]byte{0x01}, 32))
	assert.Nil(t, receive(first))
	assert.Equal(t, 1, numAccountReads)

	second := newRequestedTx(hash, bytes.Repeat([]byte{0x01}, 32))
	assert.Equal(t, common.ErrDupTransaction, receive(second))
	assert.Equal(t, 1, numAccountReads)
	assert.Same(t, first.tx, pool[string(hash)])
}
