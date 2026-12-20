package market

import (
	"encoding/hex"
	"errors"
	"math"
	"testing"

	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/keyValStorage"
	"github.com/klever-io/klever-go/core/process/kda/kdautils"
	"github.com/klever-io/klever-go/crypto/hashing/sha256"
	"github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/block"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/state/factory"
	"github.com/klever-io/klever-go/data/transaction"
	"github.com/klever-io/klever-go/data/trie"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/kvm/mock/stub"
	"github.com/klever-io/klever-go/storage"
	"github.com/klever-io/klever-go/storage/memorydb"
	"github.com/klever-io/klever-go/storage/storageUnit"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/stretchr/testify/require"
)

var (
	sender       = "sender"
	otherSender  = "otherSender"
	defaultAddr  = makeAddress(sender)
	defaultOther = makeAddress(otherSender)
)

func makeAddress(prefix string) []byte {
	addr := make([]byte, 32)
	copy(addr, []byte(prefix))
	return addr
}

func createMemUnit() storage.Storer {
	capacity := uint32(10)
	shards := uint32(1)
	sizeInBytes := uint64(0)
	cache, _ := storageUnit.NewCache(storageUnit.CacheConfig{
		Type:        storageUnit.LRUCache,
		Capacity:    capacity,
		Shards:      shards,
		SizeInBytes: sizeInBytes,
	})
	persist, _ := memorydb.NewlruDB(100000)
	unit, _ := storageUnit.NewStorageUnit(cache, persist)
	return unit
}

func createAccountsDB(marshalizer marshal.Marshalizer, accountFactory state.AccountFactory) *state.AccountsDB {
	hasher := &sha256.Sha256{}
	trieStorageManager, _ := trie.NewTrieStorageManagerWithoutPruning(createMemUnit())
	tr, _ := trie.NewTrie(trieStorageManager, marshalizer, hasher, 5)
	adb, _ := state.NewAccountsDB(tr, hasher, marshalizer, accountFactory, core.Normal)
	return adb
}

func createTestMarketKApp(t *testing.T) (*marketKapp, state.AccountsCacher, *mock.ForkControllerStub) {
	marshalizer := marshal.NewProtoMarshalizer()
	hasher := &sha256.Sha256{}
	forkController := mock.NewForkControllerStub()
	pubkeyConv := mock.NewPubkeyConverterMock(32)

	// Create accounts databases
	userAccountsDB := createAccountsDB(marshalizer, factory.NewAccountCreator())
	kappAccountsDB := createAccountsDB(marshalizer, factory.NewKAppAccountCreator())
	peerAccountsDB := createAccountsDB(marshalizer, factory.NewPeerAccountCreator())

	// Create accounts cacher
	accCacher, err := state.NewAccountsCacher(state.ArgsAcccountCacher{
		Accounts: userAccountsDB,
		Kapps:    kappAccountsDB,
		Peers:    peerAccountsDB,
	})
	require.NoError(t, err)
	accCacher.ResetAll(true)

	// Create market KApp
	args := &ArgsNewMarketKApp{
		Hasher:         hasher,
		Marshalizer:    marshalizer,
		PubkeyConv:     pubkeyConv,
		ForkController: forkController,
	}

	marketKApp, err := NewMarketKApp(args)
	require.NoError(t, err)
	require.NotNil(t, marketKApp)

	err = marketKApp.SetAccountsCacher(accCacher)
	require.NoError(t, err)

	return marketKApp, accCacher, forkController
}

func TestNewMarketKApp(t *testing.T) {
	t.Parallel()

	t.Run("NilHasher", func(t *testing.T) {
		args := &ArgsNewMarketKApp{
			Hasher:         nil,
			Marshalizer:    marshal.NewProtoMarshalizer(),
			PubkeyConv:     mock.NewPubkeyConverterMock(32),
			ForkController: mock.NewForkControllerStub(),
		}

		marketKApp, err := NewMarketKApp(args)
		require.Error(t, err)
		require.Nil(t, marketKApp)
	})

	t.Run("NilMarshalizer", func(t *testing.T) {
		args := &ArgsNewMarketKApp{
			Hasher:         &sha256.Sha256{},
			Marshalizer:    nil,
			PubkeyConv:     mock.NewPubkeyConverterMock(32),
			ForkController: mock.NewForkControllerStub(),
		}

		marketKApp, err := NewMarketKApp(args)
		require.Error(t, err)
		require.Nil(t, marketKApp)
	})

	t.Run("NilPubkeyConverter", func(t *testing.T) {
		args := &ArgsNewMarketKApp{
			Hasher:         &sha256.Sha256{},
			Marshalizer:    marshal.NewProtoMarshalizer(),
			PubkeyConv:     nil,
			ForkController: mock.NewForkControllerStub(),
		}

		marketKApp, err := NewMarketKApp(args)
		require.Error(t, err)
		require.Nil(t, marketKApp)
	})

	t.Run("Success", func(t *testing.T) {
		args := &ArgsNewMarketKApp{
			Hasher:         &sha256.Sha256{},
			Marshalizer:    marshal.NewProtoMarshalizer(),
			PubkeyConv:     mock.NewPubkeyConverterMock(32),
			ForkController: mock.NewForkControllerStub(),
		}

		marketKApp, err := NewMarketKApp(args)
		require.NoError(t, err)
		require.NotNil(t, marketKApp)
		require.False(t, marketKApp.IsInterfaceNil())
	})
}

func TestMarketKApp_SetAccountsCacher(t *testing.T) {
	t.Parallel()

	t.Run("NilCacher", func(t *testing.T) {
		marketKApp, _, _ := createTestMarketKApp(t)

		err := marketKApp.SetAccountsCacher(nil)
		require.Error(t, err)
	})

	t.Run("Success", func(t *testing.T) {
		marketKApp, accCacher, _ := createTestMarketKApp(t)

		err := marketKApp.SetAccountsCacher(accCacher)
		require.NoError(t, err)

		retrievedCacher := marketKApp.GetAccountsCacher()
		require.Equal(t, accCacher, retrievedCacher)
	})
}

func TestMarketKApp_SetKAppController(t *testing.T) {
	t.Parallel()

	marketKApp, _, _ := createTestMarketKApp(t)

	err := marketKApp.SetKAppController(nil)
	require.NoError(t, err)
}

func TestMarketKApp_GetMarketplace(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, _ := createTestMarketKApp(t)

	// Load market kapp account
	marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)

	// Save market kapp account
	err = accCacher.UpdateKapp(marketKappAcc)
	require.NoError(t, err)

	t.Run("NilMarketplaceID", func(t *testing.T) {
		kappAcc, marketplace, err := marketKApp.GetMarketplace(nil)
		require.NoError(t, err)
		require.NotNil(t, kappAcc)
		require.NotNil(t, marketplace)
	})

	t.Run("NonExistentMarketplace", func(t *testing.T) {
		marketplaceID := []byte("nonexistent")
		kappAcc, marketplace, err := marketKApp.GetMarketplace(marketplaceID)
		require.Error(t, err)
		require.NotNil(t, kappAcc)     // Returns kapp account even if not found
		require.NotNil(t, marketplace) // Returns empty struct when not found
		require.Nil(t, marketplace.ID)
	})
}

func TestMarketKApp_SetAndGetMarketplace(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, _ := createTestMarketKApp(t)

	// Load market kapp account
	marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)

	marketplace := &kapps.Marketplace{
		ID:                 []byte("marketplace-1"),
		OwnerAddress:       defaultAddr,
		Name:               []byte("Test Marketplace"),
		ReferralAddress:    defaultOther,
		ReferralPercentage: 500, // 5%
	}

	// Set marketplace
	err = marketKApp.SetMarketplace(marketKappAcc, marketplace)
	require.NoError(t, err)

	// Save market kapp account
	err = accCacher.UpdateKapp(marketKappAcc)
	require.NoError(t, err)

	// Get marketplace back
	retrievedKappAcc, retrievedMarketplace, err := marketKApp.GetMarketplace(marketplace.ID)
	require.NoError(t, err)
	require.NotNil(t, retrievedKappAcc)
	require.NotNil(t, retrievedMarketplace)
	require.Equal(t, marketplace.ID, retrievedMarketplace.ID)
	require.Equal(t, marketplace.Name, retrievedMarketplace.Name)
	require.Equal(t, marketplace.ReferralPercentage, retrievedMarketplace.ReferralPercentage)
}

func TestMarketKApp_GetMarketOrder(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, _ := createTestMarketKApp(t)

	// Load market kapp account
	marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)

	// Save market kapp account
	err = accCacher.UpdateKapp(marketKappAcc)
	require.NoError(t, err)

	t.Run("NilOrderID", func(t *testing.T) {
		kappAcc, order, err := marketKApp.GetMarketOrder(nil)
		require.NoError(t, err)
		require.NotNil(t, kappAcc)
		require.NotNil(t, order)
	})

	t.Run("NonExistentOrder", func(t *testing.T) {
		orderID := []byte("nonexistent")
		kappAcc, order, err := marketKApp.GetMarketOrder(orderID)
		require.Error(t, err)
		require.NotNil(t, kappAcc) // Returns kapp account even if not found
		require.NotNil(t, order)   // Returns empty struct when not found
		require.Nil(t, order.ID)
	})
}

func TestMarketKApp_SetAndGetMarketOrder(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, _ := createTestMarketKApp(t)

	// Load market kapp account
	marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)

	order := &kapps.MarketOrderData{
		ID:            []byte("order-1"),
		MarketplaceID: []byte("marketplace-1"),
		MarketType:    kapps.MarketOrderData_BuyItNow,
		OwnerAddress:  defaultAddr,
		CollectionID:  []byte("KLV-ABC"),
		AssetID:       []byte("001"),
		CurrencyID:    []byte("KLV"),
		Price:         1000000,
		ReservePrice:  0,
		StartTime:     1000,
		EndTime:       2000,
		IsClaimed:     false,
	}

	// Set market order
	err = marketKApp.SetMarketOrder(marketKappAcc, order)
	require.NoError(t, err)

	// Save market kapp account
	err = accCacher.UpdateKapp(marketKappAcc)
	require.NoError(t, err)

	// Get order back
	retrievedKappAcc, retrievedOrder, err := marketKApp.GetMarketOrder(order.ID)
	require.NoError(t, err)
	require.NotNil(t, retrievedKappAcc)
	require.NotNil(t, retrievedOrder)
	require.Equal(t, order.ID, retrievedOrder.ID)
	require.Equal(t, order.Price, retrievedOrder.Price)
	require.Equal(t, order.MarketType, retrievedOrder.MarketType)
}

func TestMarketKApp_computeReferralAmount(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, _ := createTestMarketKApp(t)

	// Setup marketplace with referral
	marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)

	marketplace := &kapps.Marketplace{
		ID:                 []byte("marketplace-1"),
		OwnerAddress:       defaultAddr,
		Name:               []byte("Test Marketplace"),
		ReferralAddress:    defaultOther,
		ReferralPercentage: 500, // 5%
	}
	err = marketKApp.SetMarketplace(marketKappAcc, marketplace)
	require.NoError(t, err)
	err = accCacher.UpdateKapp(marketKappAcc)
	require.NoError(t, err)

	// Create referral account with initial balance
	userReferralAcc, err := accCacher.LoadUser(defaultOther)
	require.NoError(t, err)
	err = accCacher.UpdateUser(userReferralAcc)
	require.NoError(t, err)

	// Create KApp context with receipts mock
	receiptsStub := mock.NewReceiptsContextStub()
	ctx := &mock.KAppContextStub{
		ContractIDCalled: func() int {
			return 1
		},
		ReceiptsCalled: func() kapp.ReceiptsContext {
			return receiptsStub
		},
	}

	marketOrder := &kapps.MarketOrderData{
		ID:            []byte("order-1"),
		MarketplaceID: marketplace.ID,
		Price:         1000000,
	}

	t.Run("ZeroReferralAmount", func(t *testing.T) {
		// The address is irrelevant below the threshold: the early return fires first.
		status, err := marketKApp.computeReferralAmount(ctx, marketOrder, nil, 0, []byte("KLV"))
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
	})

	t.Run("NegativeReferralAmount", func(t *testing.T) {
		status, err := marketKApp.computeReferralAmount(ctx, marketOrder, nil, -100, []byte("KLV"))
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
	})

	t.Run("ValidReferralAmount", func(t *testing.T) {
		referralAmount := int64(50000) // 5% of 1000000
		initialBalance := userReferralAcc.GetBalance([]byte("KLV"), false)

		referralAddress, err := marketKApp.referralBeneficiary(marketOrder)
		require.NoError(t, err)
		require.Equal(t, defaultOther, referralAddress)

		status, err := marketKApp.computeReferralAmount(ctx, marketOrder, referralAddress, referralAmount, []byte("KLV"))
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		// Verify balance increased
		updatedUserAcc, err := accCacher.LoadUser(defaultOther)
		require.NoError(t, err)
		finalBalance := updatedUserAcc.GetBalance([]byte("KLV"), false)
		require.Equal(t, initialBalance+referralAmount, finalBalance)
	})

	// Resolving the beneficiary is what touches the marketplace, so a missing record now
	// fails there rather than inside computeReferralAmount. executeBuyMarket maps the error
	// to the same Transaction_ParameterInvalid it returned before.
	t.Run("InvalidMarketplace", func(t *testing.T) {
		invalidOrder := &kapps.MarketOrderData{
			ID:            []byte("order-invalid"),
			MarketplaceID: []byte("nonexistent-marketplace"),
			Price:         1000000,
		}
		_, err := marketKApp.referralBeneficiary(invalidOrder)
		require.Error(t, err)
	})

	// A snapshotted order answers from its own bytes, so no marketplace read happens at all.
	t.Run("SnapshottedOrderSkipsTheMarketplaceRead", func(t *testing.T) {
		snapshotted := &kapps.MarketOrderData{
			ID:                  []byte("order-snapshotted"),
			MarketplaceID:       []byte("nonexistent-marketplace"),
			Price:               1000000,
			ReferralAddress:     defaultOther,
			ReferralSnapshotted: true,
		}
		referralAddress, err := marketKApp.referralBeneficiary(snapshotted)
		require.NoError(t, err, "a snapshotted order must not depend on the marketplace record")
		require.Equal(t, defaultOther, referralAddress)
	})
}

func TestMarketKApp_computeRoyaltiesFixedDeposit(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, _ := createTestMarketKApp(t)

	// Create KApp context with receipts mock
	receiptsStub := mock.NewReceiptsContextStub()
	ctx := &mock.KAppContextStub{
		ContractIDCalled: func() int {
			return 1
		},
		ReceiptsCalled: func() kapp.ReceiptsContext {
			return receiptsStub
		},
	}

	// Create asset owner account
	userOwnerAcc, err := accCacher.LoadUser(defaultAddr)
	require.NoError(t, err)
	err = accCacher.UpdateUser(userOwnerAcc)
	require.NoError(t, err)

	marketOrder := &kapps.MarketOrderData{
		ID:                    []byte("order-1"),
		MarketplaceID:         []byte("marketplace-1"),
		RoyaltiesFixedDeposit: 100000,
	}

	asset := &kapps.KDAData{
		Royalties: &kapps.RoyaltiesData{
			Address:        defaultAddr,
			SplitRoyalties: make(map[string]*kapps.RoyaltySplitData),
		},
	}

	t.Run("ZeroRoyaltiesFixedDeposit", func(t *testing.T) {
		orderZero := &kapps.MarketOrderData{
			ID:                    []byte("order-zero"),
			MarketplaceID:         []byte("marketplace-1"),
			RoyaltiesFixedDeposit: 0,
		}
		status, err := marketKApp.computeRoyaltiesFixedDeposit(ctx, orderZero, asset)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
	})

	t.Run("NegativeRoyaltiesFixedDeposit", func(t *testing.T) {
		orderNeg := &kapps.MarketOrderData{
			ID:                    []byte("order-neg"),
			MarketplaceID:         []byte("marketplace-1"),
			RoyaltiesFixedDeposit: -100,
		}
		status, err := marketKApp.computeRoyaltiesFixedDeposit(ctx, orderNeg, asset)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
	})

	t.Run("ValidRoyaltiesFixedDeposit", func(t *testing.T) {
		initialBalance := userOwnerAcc.GetBalance([]byte("KLV"), false)

		status, err := marketKApp.computeRoyaltiesFixedDeposit(ctx, marketOrder, asset)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		// Verify balance increased
		updatedUserAcc, err := accCacher.LoadUser(defaultAddr)
		require.NoError(t, err)
		finalBalance := updatedUserAcc.GetBalance([]byte("KLV"), false)
		require.Equal(t, initialBalance+marketOrder.RoyaltiesFixedDeposit, finalBalance)
	})
}

func TestMarketKApp_computeRoyaltiesAmount(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, forkController := createTestMarketKApp(t)

	// Enable KDA FPR feature
	forkController.KdaFprValue = true

	// Create KApp context with receipts mock
	receiptsStub := mock.NewReceiptsContextStub()
	ctx := &mock.KAppContextStub{
		ContractIDCalled: func() int {
			return 1
		},
		ReceiptsCalled: func() kapp.ReceiptsContext {
			return receiptsStub
		},
	}

	// Create asset owner account
	userOwnerAcc, err := accCacher.LoadUser(defaultAddr)
	require.NoError(t, err)
	err = accCacher.UpdateUser(userOwnerAcc)
	require.NoError(t, err)

	marketOrder := &kapps.MarketOrderData{
		ID:            []byte("order-1"),
		MarketplaceID: []byte("marketplace-1"),
		Price:         1000000,
	}

	asset := &kapps.KDAData{
		OwnerAddress: defaultAddr,
		Royalties: &kapps.RoyaltiesData{
			Address:          defaultAddr,
			MarketPercentage: 1000, // 10%
			SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
		},
	}

	t.Run("ZeroRoyaltiesAmount", func(t *testing.T) {
		status, err := marketKApp.computeRoyaltiesAmount(ctx, marketOrder, asset, []byte("KLV"), 0)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
	})

	t.Run("NegativeRoyaltiesAmount", func(t *testing.T) {
		status, err := marketKApp.computeRoyaltiesAmount(ctx, marketOrder, asset, []byte("KLV"), -100)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
	})

	t.Run("ValidRoyaltiesAmount", func(t *testing.T) {
		royaltiesAmount := int64(100000) // 10% of 1000000
		initialBalance := userOwnerAcc.GetBalance([]byte("KLV"), false)

		status, err := marketKApp.computeRoyaltiesAmount(ctx, marketOrder, asset, []byte("KLV"), royaltiesAmount)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		// Verify balance increased
		updatedUserAcc, err := accCacher.LoadUser(defaultAddr)
		require.NoError(t, err)
		finalBalance := updatedUserAcc.GetBalance([]byte("KLV"), false)
		require.Equal(t, initialBalance+royaltiesAmount, finalBalance)
	})
}

func TestMarketKApp_computeSplitRoyalties(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, _ := createTestMarketKApp(t)

	// Create split royalty recipient account
	splitRecipientAddr := makeAddress("splitRecipient")
	splitRecipientAcc, err := accCacher.LoadUser(splitRecipientAddr)
	require.NoError(t, err)
	err = accCacher.UpdateUser(splitRecipientAcc)
	require.NoError(t, err)

	marketOrder := &kapps.MarketOrderData{
		ID:            []byte("order-1"),
		MarketplaceID: []byte("marketplace-1"),
		Price:         1000000,
	}

	// Address needs to be hex encoded for computeSplitRoyalties
	hexAddress := hex.EncodeToString(splitRecipientAddr)

	t.Run("ValidSplitRoyalties", func(t *testing.T) {
		// Create fresh receipts stub for this test
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int {
				return 1
			},
			ReceiptsCalled: func() kapp.ReceiptsContext {
				return receiptsStub
			},
		}

		initialBalance := splitRecipientAcc.GetBalance([]byte("KLV"), false)
		royaltiesToPay := int64(100000) // Total royalties
		percentage := int64(5000)       // 50%

		// Verify no receipts before
		require.Len(t, receiptsStub.Get(), 0)

		status, err := marketKApp.ComputeSplitRoyalties(ctx, hexAddress, marketOrder, []byte("KLV"), 100000, percentage, &royaltiesToPay)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		// Expected split amount: 100000 * 5000 / 10000 = 50000
		expectedSplit := int64(50000)

		// Verify royaltiesToPay was reduced
		require.Equal(t, int64(50000), royaltiesToPay)

		// Verify balance increased
		updatedAcc, err := accCacher.LoadUser(splitRecipientAddr)
		require.NoError(t, err)
		finalBalance := updatedAcc.GetBalance([]byte("KLV"), false)
		require.Equal(t, initialBalance+expectedSplit, finalBalance)

		// Verify Transfer receipt was added
		require.Len(t, receiptsStub.Get(), 1, "Expected 1 Transfer receipt")
	})

	t.Run("InvalidHexAddress", func(t *testing.T) {
		royaltiesToPay := int64(100000)

		status, err := marketKApp.ComputeSplitRoyalties(nil, "invalid-hex", marketOrder, []byte("KLV"), 100000, 5000, &royaltiesToPay)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_LoadAccountError, status)
	})

	t.Run("ZeroPercentage", func(t *testing.T) {
		// Create fresh receipts stub for this test
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int {
				return 1
			},
			ReceiptsCalled: func() kapp.ReceiptsContext {
				return receiptsStub
			},
		}

		royaltiesToPay := int64(100000)
		initialRoyalties := royaltiesToPay

		status, err := marketKApp.ComputeSplitRoyalties(ctx, hexAddress, marketOrder, []byte("KLV"), 100000, 0, &royaltiesToPay)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		// With 0% percentage, royaltiesToPay should remain unchanged
		require.Equal(t, initialRoyalties, royaltiesToPay)

		// Still adds a Transfer receipt even with 0 amount
		require.Len(t, receiptsStub.Get(), 1, "Expected 1 Transfer receipt even with 0 amount")
	})
}

func TestMarketKApp_computeMarketOwnerAmount(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, _ := createTestMarketKApp(t)

	// Create market order owner account
	ownerAddr := makeAddress("orderOwner")
	ownerAcc, err := accCacher.LoadUser(ownerAddr)
	require.NoError(t, err)
	err = accCacher.UpdateUser(ownerAcc)
	require.NoError(t, err)

	marketOrder := &kapps.MarketOrderData{
		ID:            []byte("order-1"),
		MarketplaceID: []byte("marketplace-1"),
		OwnerAddress:  ownerAddr,
		Price:         1000000,
	}

	t.Run("ZeroMarketOwnerAmount", func(t *testing.T) {
		status, err := marketKApp.ComputeMarketOwnerAmount(nil, marketOrder, []byte("KLV"), 0)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
	})

	t.Run("NegativeMarketOwnerAmount", func(t *testing.T) {
		status, err := marketKApp.ComputeMarketOwnerAmount(nil, marketOrder, []byte("KLV"), -100)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
	})

	t.Run("ValidMarketOwnerAmount", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int {
				return 1
			},
			ReceiptsCalled: func() kapp.ReceiptsContext {
				return receiptsStub
			},
		}

		initialBalance := ownerAcc.GetBalance([]byte("KLV"), false)
		marketOwnerAmount := int64(850000) // Amount after referral and royalties

		status, err := marketKApp.ComputeMarketOwnerAmount(ctx, marketOrder, []byte("KLV"), marketOwnerAmount)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		// Verify balance increased
		updatedAcc, err := accCacher.LoadUser(ownerAddr)
		require.NoError(t, err)
		finalBalance := updatedAcc.GetBalance([]byte("KLV"), false)
		require.Equal(t, initialBalance+marketOwnerAmount, finalBalance)

		// Verify Transfer receipt was added
		require.Len(t, receiptsStub.Get(), 1, "Expected 1 Transfer receipt")
	})
}

func TestMarketKApp_CreateMarketplace(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, _ := createTestMarketKApp(t)

	// Load market kapp account to initialize it
	marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)
	err = accCacher.UpdateKapp(marketKappAcc)
	require.NoError(t, err)

	t.Run("NilName", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.CreateMarketplaceContract{
			Name: nil,
		}

		status, err := marketKApp.CreateMarketplace(defaultAddr, tc)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
	})

	t.Run("InvalidUTF8Name", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.CreateMarketplaceContract{
			Name: []byte{0xff, 0xfe}, // Invalid UTF-8
		}

		status, err := marketKApp.CreateMarketplace(defaultAddr, tc)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
	})

	t.Run("InvalidReferralAddress", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.CreateMarketplaceContract{
			Name:            []byte("Test Marketplace"),
			ReferralAddress: []byte("short"), // Invalid length
		}

		status, err := marketKApp.CreateMarketplace(defaultAddr, tc)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
	})

	t.Run("InvalidReferralPercentage", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.CreateMarketplaceContract{
			Name:               []byte("Test Marketplace"),
			ReferralPercentage: 10001, // > 100%
		}

		status, err := marketKApp.CreateMarketplace(defaultAddr, tc)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
	})

	t.Run("Success", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		returnData := make([][]byte, 0)
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			TxNonceCalled:    func() uint64 { return 1 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
			BlockCalled: func() *block.Block {
				return &block.Block{Header: &block.BlockHeader{RandSeed: []byte("randseed")}}
			},
			SetReturnDataCalled: func(data [][]byte) {
				returnData = data
			},
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.CreateMarketplaceContract{
			Name:               []byte("Test Marketplace"),
			ReferralPercentage: 500, // 5%
		}

		status, err := marketKApp.CreateMarketplace(defaultAddr, tc)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		// Verify marketplace ID was returned
		require.Len(t, returnData, 1)
		require.NotEmpty(t, returnData[0])

		// Verify receipt was added
		require.Len(t, receiptsStub.Get(), 1)
	})
}

func TestMarketKApp_ConfigMarketplace(t *testing.T) {
	t.Parallel()

	marketKApp, accCacher, _ := createTestMarketKApp(t)

	// Load and setup market kapp account
	marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)

	// Create an existing marketplace
	existingMarketplace := &kapps.Marketplace{
		ID:                 []byte("existing-marketplace"),
		OwnerAddress:       defaultAddr,
		Name:               []byte("Existing Marketplace"),
		ReferralAddress:    defaultAddr,
		ReferralPercentage: 500,
	}
	err = marketKApp.SetMarketplace(marketKappAcc, existingMarketplace)
	require.NoError(t, err)
	err = accCacher.UpdateKapp(marketKappAcc)
	require.NoError(t, err)

	t.Run("InvalidReferralAddress", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.ConfigMarketplaceContract{
			MarketplaceID:   existingMarketplace.ID,
			ReferralAddress: []byte("short"), // Invalid length
		}

		status, err := marketKApp.ConfigMarketplace(defaultAddr, tc)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
	})

	t.Run("InvalidReferralPercentage", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.ConfigMarketplaceContract{
			MarketplaceID:      existingMarketplace.ID,
			ReferralPercentage: 10001, // > 100%
		}

		status, err := marketKApp.ConfigMarketplace(defaultAddr, tc)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
	})

	t.Run("MarketplaceNotFound", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.ConfigMarketplaceContract{
			MarketplaceID: []byte("nonexistent"),
		}

		status, err := marketKApp.ConfigMarketplace(defaultAddr, tc)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
	})

	t.Run("NotOwner", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.ConfigMarketplaceContract{
			MarketplaceID: existingMarketplace.ID,
		}

		// Use different sender (not owner)
		status, err := marketKApp.ConfigMarketplace(defaultOther, tc)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
	})

	t.Run("InvalidName", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.ConfigMarketplaceContract{
			MarketplaceID: existingMarketplace.ID,
			Name:          []byte{0xff, 0xfe}, // Invalid UTF-8
		}

		status, err := marketKApp.ConfigMarketplace(defaultAddr, tc)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
	})

	t.Run("Success", func(t *testing.T) {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		}
		_ = marketKApp.SetKAppController(controllerStub)

		tc := &transaction.ConfigMarketplaceContract{
			MarketplaceID:      existingMarketplace.ID,
			Name:               []byte("Updated Marketplace"),
			ReferralPercentage: 1000, // 10%
		}

		status, err := marketKApp.ConfigMarketplace(defaultAddr, tc)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		// Verify receipt was added
		require.Len(t, receiptsStub.Get(), 1)

		// Verify marketplace was updated
		_, updatedMarketplace, err := marketKApp.GetMarketplace(existingMarketplace.ID)
		require.NoError(t, err)
		require.Equal(t, []byte("Updated Marketplace"), updatedMarketplace.Name)
		require.Equal(t, uint32(1000), updatedMarketplace.ReferralPercentage)
	})
}

// ConfigMarketplace must never leave a positive referral percentage without a referral
// address, which strands the escrow of every open order (KLR-47).
func TestMarketKApp_ConfigMarketplace_ReferralAddress(t *testing.T) {
	t.Parallel()

	newCtx := func(marketKApp *marketKapp) *mock.ReceiptsContextStub {
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		_ = marketKApp.SetKAppController(&stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		})

		return receiptsStub
	}

	storeMarketplace := func(t *testing.T, marketKApp *marketKapp, accCacher state.AccountsCacher, referralAddress []byte, referralPercentage uint32) *kapps.Marketplace {
		t.Helper()

		marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
		require.NoError(t, err)

		marketplace := &kapps.Marketplace{
			ID:                 []byte("marketplace-referral"),
			OwnerAddress:       defaultAddr,
			Name:               []byte("Referral Marketplace"),
			ReferralAddress:    referralAddress,
			ReferralPercentage: referralPercentage,
		}
		require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, marketplace))
		require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

		return marketplace
	}

	t.Run("PostForkOmittedAddressIsPreserved", func(t *testing.T) {
		t.Parallel()

		marketKApp, accCacher, _ := createTestMarketKApp(t)
		marketplace := storeMarketplace(t, marketKApp, accCacher, defaultOther, 500)
		newCtx(marketKApp)

		status, err := marketKApp.ConfigMarketplace(defaultAddr, &transaction.ConfigMarketplaceContract{
			MarketplaceID:      marketplace.ID,
			ReferralPercentage: 1000,
		})
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		_, updated, err := marketKApp.GetMarketplace(marketplace.ID)
		require.NoError(t, err)
		require.Equal(t, defaultOther, updated.ReferralAddress, "omitted referral address must keep the stored one")
		require.Equal(t, uint32(1000), updated.ReferralPercentage)
	})

	t.Run("PostForkSuppliedAddressReplaces", func(t *testing.T) {
		t.Parallel()

		marketKApp, accCacher, _ := createTestMarketKApp(t)
		marketplace := storeMarketplace(t, marketKApp, accCacher, defaultOther, 500)
		newCtx(marketKApp)

		status, err := marketKApp.ConfigMarketplace(defaultAddr, &transaction.ConfigMarketplaceContract{
			MarketplaceID:      marketplace.ID,
			ReferralAddress:    defaultAddr,
			ReferralPercentage: 700,
		})
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		_, updated, err := marketKApp.GetMarketplace(marketplace.ID)
		require.NoError(t, err)
		require.Equal(t, defaultAddr, updated.ReferralAddress)
		require.Equal(t, uint32(700), updated.ReferralPercentage)
	})

	t.Run("PostForkPositivePercentageWithoutAddressIsRejected", func(t *testing.T) {
		t.Parallel()

		// Address already cleared pre-fork: raising the percentage must be refused. The stored
		// percentage and the name are both non-default so the assertions below can tell a
		// rollback apart from state that already matched.
		marketKApp, accCacher, _ := createTestMarketKApp(t)
		marketplace := storeMarketplace(t, marketKApp, accCacher, nil, 500)
		newCtx(marketKApp)

		status, err := marketKApp.ConfigMarketplace(defaultAddr, &transaction.ConfigMarketplaceContract{
			MarketplaceID:      marketplace.ID,
			Name:               []byte("Renamed"),
			ReferralPercentage: 1000,
		})
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)

		_, updated, err := marketKApp.GetMarketplace(marketplace.ID)
		require.NoError(t, err)
		require.Empty(t, updated.ReferralAddress)
		require.Equal(t, uint32(500), updated.ReferralPercentage, "the rejected update must not be persisted")
		require.Equal(t, []byte("Referral Marketplace"), updated.Name, "no part of the rejected update may survive")
	})

	t.Run("PostForkZeroPercentageWithoutAddressIsAllowed", func(t *testing.T) {
		t.Parallel()

		// Nothing to settle, so no address is required.
		marketKApp, accCacher, _ := createTestMarketKApp(t)
		marketplace := storeMarketplace(t, marketKApp, accCacher, nil, 0)
		newCtx(marketKApp)

		status, err := marketKApp.ConfigMarketplace(defaultAddr, &transaction.ConfigMarketplaceContract{
			MarketplaceID: marketplace.ID,
			Name:          []byte("Renamed"),
		})
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		_, updated, err := marketKApp.GetMarketplace(marketplace.ID)
		require.NoError(t, err)
		require.Equal(t, []byte("Renamed"), updated.Name)
	})

	t.Run("PreForkOmittedAddressStillClears", func(t *testing.T) {
		t.Parallel()

		marketKApp, accCacher, forkController := createTestMarketKApp(t)
		forkController.SetFork("FixAuditChangesV4", false)
		marketplace := storeMarketplace(t, marketKApp, accCacher, defaultOther, 500)
		newCtx(marketKApp)

		status, err := marketKApp.ConfigMarketplace(defaultAddr, &transaction.ConfigMarketplaceContract{
			MarketplaceID:      marketplace.ID,
			ReferralPercentage: 1000,
		})
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		_, updated, err := marketKApp.GetMarketplace(marketplace.ID)
		require.NoError(t, err)
		require.Empty(t, updated.ReferralAddress, "pre-fork behaviour must be unchanged")
		require.Equal(t, uint32(1000), updated.ReferralPercentage)
	})

	t.Run("SettlementSurvivesAnOmittedAddressUpdate", func(t *testing.T) {
		t.Parallel()

		// Pre-fork this update cleared the address and the next settlement reverted.
		marketKApp, accCacher, _ := createTestMarketKApp(t)
		marketplace := storeMarketplace(t, marketKApp, accCacher, defaultOther, 500)
		receiptsStub := newCtx(marketKApp)

		status, err := marketKApp.ConfigMarketplace(defaultAddr, &transaction.ConfigMarketplaceContract{
			MarketplaceID:      marketplace.ID,
			ReferralPercentage: 500,
		})
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		ctx := marketKApp.KAppController.GetCurrentKAppContext()
		order := &kapps.MarketOrderData{
			ID:                 []byte("order-referral"),
			MarketplaceID:      marketplace.ID,
			ReferralPercentage: 500,
			CurrentBid:         1000000,
		}

		referralAmount := int64(50000)
		before := receiptsStub.Get()

		referralAddress, err := marketKApp.referralBeneficiary(order)
		require.NoError(t, err)

		status, err = marketKApp.computeReferralAmount(ctx, order, referralAddress, referralAmount, []byte("KLV"))
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
		require.Len(t, receiptsStub.Get(), len(before)+1)

		referralAcc, err := accCacher.LoadUser(defaultOther)
		require.NoError(t, err)
		require.Equal(t, referralAmount, referralAcc.GetBalance([]byte("KLV"), false))
	})

}

// The ConfigMarketplace gate above only stops new bad configs. Marketplaces cleared before
// the fork epoch, which is the state KLR-47 describes as already reachable, still carry
// orders that snapshotted a positive referral percentage, and settlement pays the live
// address. Without a fallback those orders are permanently unsettleable: LoadAccount rejects
// the empty address, CancelOrder refuses expired orders, and Claim only recovers when the
// reserve was not met, so the escrowed asset and the winning bid have no exit.
func TestMarketKApp_ExecuteBuyMarket_ClearedReferralAddress(t *testing.T) {
	t.Parallel()

	const (
		bid         = int64(1000000)
		referralPct = uint32(500) // 5%
	)
	collectionID := []byte("STRAND-COLL")
	assetID := []byte("1")
	marketplaceID := []byte("mp-strand")

	// run settles a buy against a marketplace holding no referral address, on an order that
	// snapshotted referralPct, and returns the settlement result plus the balances of the
	// order owner (who receives marketOwnerAmount) and of the marketplace owner. The two are
	// deliberately different addresses so the assertions show where the dropped share lands.
	run := func(t *testing.T, fixActive bool) (transaction.Transaction_TXResultCode, error, int64, int64) {
		t.Helper()

		marketKApp, accCacher, fc := createTestMarketKApp(t)
		fc.FixMarketBuyOverflowValue = true
		fc.SetFork("FixAuditChangesV4", fixActive)

		seller := defaultAddr
		bidder := defaultOther
		marketplaceOwner := makeAddress("mp-owner")
		for _, addr := range [][]byte{seller, bidder, marketplaceOwner} {
			acc, err := accCacher.LoadUser(addr)
			require.NoError(t, err)
			require.NoError(t, accCacher.UpdateUser(acc))
		}

		marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
		require.NoError(t, err)
		// Address cleared while the pre-fork ConfigMarketplace still allowed it.
		require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
			ID: marketplaceID, OwnerAddress: marketplaceOwner, Name: []byte("strand"),
			ReferralAddress: nil, ReferralPercentage: referralPct,
		}))
		require.NoError(t, marketKappAcc.AddInternalKDA(collectionID, assetID, mock.NFTHolderRecord(1)))
		require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

		asset := &kapps.KDAData{
			OwnerAddress: seller,
			Royalties: &kapps.RoyaltiesData{
				Address:          seller,
				MarketPercentage: 0,
				SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
			},
		}

		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
			GetKDAKAppCalled: func() kapp.KDAKapp {
				return &stub.KDAKappStub{
					GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
						return nil, asset, nil
					},
				}
			},
		}))

		order := &kapps.MarketOrderData{
			ID: []byte("order-strand"), MarketplaceID: marketplaceID,
			MarketType: kapps.MarketOrderData_BuyItNow, OwnerAddress: seller,
			CollectionID: collectionID, AssetID: assetID, CurrencyID: kdautils.KLVIdentifier,
			Price: bid, ReferralPercentage: referralPct, CurrentBid: bid, CurrentBidder: bidder,
		}
		bidderAcc, err := accCacher.LoadUser(bidder)
		require.NoError(t, err)

		status, execErr := marketKApp.ExecuteBuyMarket(bidderAcc, marketKappAcc, order, kdautils.KLVIdentifier)

		sellerAcc, err := accCacher.LoadUser(seller)
		require.NoError(t, err)
		marketplaceOwnerAcc, err := accCacher.LoadUser(marketplaceOwner)
		require.NoError(t, err)

		return status, execErr,
			sellerAcc.GetBalance(kdautils.KLVIdentifier, false),
			marketplaceOwnerAcc.GetBalance(kdautils.KLVIdentifier, false)
	}

	t.Run("PreForkTheOrderIsStranded", func(t *testing.T) {
		t.Parallel()

		status, err, sellerBalance, marketplaceOwnerBalance := run(t, false)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_LoadAccountError, status)
		require.Zero(t, sellerBalance, "nothing settles, the bid stays escrowed in the KApp")
		require.Zero(t, marketplaceOwnerBalance)
	})

	t.Run("PostForkTheReferralShareFoldsIntoTheOrderOwner", func(t *testing.T) {
		t.Parallel()

		status, err, sellerBalance, marketplaceOwnerBalance := run(t, true)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
		// referralAmount is zeroed before marketOwnerAmount is derived, so the whole bid
		// reaches the order owner instead of 5% being stranded inside the KApp.
		require.Equal(t, bid, sellerBalance, "the dropped referral share must not stay in the KApp")
		require.Zero(t, marketplaceOwnerBalance, "the marketplace owner is not the payee here")
	})
}

func TestMarketKApp_ExecuteBuyMarket_RoyaltyReferralInflation(t *testing.T) {
	t.Parallel()

	const bid = int64(25600000000000)

	collectionID := []byte("NFLATION-ESGO")
	assetID := []byte("1")
	marketplaceID := []byte("41dc8c7826c6840e")

	buildScenario := func(t *testing.T, fixEnabled bool) (*marketKapp, state.AccountsCacher, state.KAppAccountHandler, state.UserAccountHandler, *kapps.MarketOrderData) {
		marketKApp, accCacher, forkController := createTestMarketKApp(t)
		forkController.FixMarketBuyOverflowValue = fixEnabled

		attacker := defaultAddr
		bidder := defaultOther

		attackerAcc, err := accCacher.LoadUser(attacker)
		require.NoError(t, err)
		require.NoError(t, accCacher.UpdateUser(attackerAcc))

		bidderAcc, err := accCacher.LoadUser(bidder)
		require.NoError(t, err)
		require.NoError(t, accCacher.UpdateUser(bidderAcc))

		marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
		require.NoError(t, err)

		marketplace := &kapps.Marketplace{
			ID:                 marketplaceID,
			OwnerAddress:       attacker,
			Name:               []byte("Inflation Market"),
			ReferralAddress:    attacker,
			ReferralPercentage: core.HundredPercent,
		}
		require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, marketplace))
		require.NoError(t, marketKappAcc.AddInternalKDA(collectionID, assetID, mock.NFTHolderRecord(1)))
		require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

		asset := &kapps.KDAData{
			OwnerAddress: attacker,
			Royalties: &kapps.RoyaltiesData{
				Address:          attacker,
				MarketPercentage: core.HundredPercent,
				SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
			},
		}

		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		controllerStub := &stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
			GetKDAKAppCalled: func() kapp.KDAKapp {
				return &stub.KDAKappStub{
					GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
						return nil, asset, nil
					},
				}
			},
		}
		require.NoError(t, marketKApp.SetKAppController(controllerStub))

		order := &kapps.MarketOrderData{
			ID:                 []byte("f0a545db033c07b2"),
			MarketplaceID:      marketplaceID,
			MarketType:         kapps.MarketOrderData_BuyItNow,
			OwnerAddress:       attacker,
			CollectionID:       collectionID,
			AssetID:            assetID,
			CurrencyID:         kdautils.KLVIdentifier,
			Price:              bid,
			ReferralPercentage: core.HundredPercent,
			CurrentBid:         bid,
			CurrentBidder:      bidder,
		}

		return marketKApp, accCacher, marketKappAcc, bidderAcc, order
	}

	t.Run("FixDisabled_MintsKLVFromThinAir", func(t *testing.T) {
		marketKApp, accCacher, marketKappAcc, bidderAcc, order := buildScenario(t, false)

		status, err := marketKApp.ExecuteBuyMarket(bidderAcc, marketKappAcc, order, kdautils.KLVIdentifier)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		attackerAcc, err := accCacher.LoadUser(defaultAddr)
		require.NoError(t, err)
		// Buyer paid `bid` once, but the attacker collected the bid twice
		// (referral 100% + royalties 100%): 2*bid credited with nothing debited.
		require.Equal(t, int64(2*bid), attackerAcc.GetBalance(kdautils.KLVIdentifier, false))
	})

	t.Run("FixEnabled_RejectsInflation", func(t *testing.T) {
		marketKApp, accCacher, marketKappAcc, bidderAcc, order := buildScenario(t, true)

		status, err := marketKApp.ExecuteBuyMarket(bidderAcc, marketKappAcc, order, kdautils.KLVIdentifier)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_AmountInvalid, status)

		attackerAcc, err := accCacher.LoadUser(defaultAddr)
		require.NoError(t, err)
		require.Equal(t, int64(0), attackerAcc.GetBalance(kdautils.KLVIdentifier, false))
	})
}

// TestMarketKApp_ExecuteBuyMarket_UsesSnapshotRoyalty verifies KLC-2457 item 1:
// the buy settlement honours the royalty snapshotted into the order at Sell time,
// immune to a later UpdateRoyalties on the asset (TOCTOU). Orders listed before the
// fork carry no snapshot and must keep using the live royalty.
func TestMarketKApp_ExecuteBuyMarket_UsesSnapshotRoyalty(t *testing.T) {
	t.Parallel()

	const bid = int64(1000000)
	collectionID := []byte("SNAP-COLL")
	assetID := []byte("1")
	marketplaceID := []byte("mp-snap")

	// run settles a buy with the given order royalty snapshot against an asset whose
	// *current* (live) royalty is livePct, and returns the KLV credited to the royalty
	// recipient (asset owner == royalties address here, so it is paid regardless of KdaFpr).
	run := func(t *testing.T, snapshotted bool, snapshotPct, livePct uint32) int64 {
		marketKApp, accCacher, fc := createTestMarketKApp(t)
		fc.FixMarketBuyOverflowValue = true

		seller := defaultAddr
		bidder := defaultOther
		creator := makeAddress("creator")
		for _, addr := range [][]byte{seller, bidder, creator} {
			acc, err := accCacher.LoadUser(addr)
			require.NoError(t, err)
			require.NoError(t, accCacher.UpdateUser(acc))
		}

		marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
		require.NoError(t, err)
		require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
			ID: marketplaceID, OwnerAddress: seller, Name: []byte("snap"),
			ReferralAddress: seller, ReferralPercentage: 0,
		}))
		require.NoError(t, marketKappAcc.AddInternalKDA(collectionID, assetID, mock.NFTHolderRecord(1)))
		require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

		asset := &kapps.KDAData{
			OwnerAddress: creator,
			Royalties: &kapps.RoyaltiesData{
				Address:          creator,
				MarketPercentage: livePct,
				SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
			},
		}

		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
			GetKDAKAppCalled: func() kapp.KDAKapp {
				return &stub.KDAKappStub{
					GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
						return nil, asset, nil
					},
				}
			},
		}))

		order := &kapps.MarketOrderData{
			ID: []byte("order-snap"), MarketplaceID: marketplaceID,
			MarketType: kapps.MarketOrderData_BuyItNow, OwnerAddress: seller,
			CollectionID: collectionID, AssetID: assetID, CurrencyID: kdautils.KLVIdentifier,
			Price: bid, ReferralPercentage: 0, CurrentBid: bid, CurrentBidder: bidder,
			RoyaltyPercentage: snapshotPct, RoyaltySnapshotted: snapshotted,
		}
		bidderAcc, err := accCacher.LoadUser(bidder)
		require.NoError(t, err)

		status, err := marketKApp.ExecuteBuyMarket(bidderAcc, marketKappAcc, order, kdautils.KLVIdentifier)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		creatorAcc, err := accCacher.LoadUser(creator)
		require.NoError(t, err)
		return creatorAcc.GetBalance(kdautils.KLVIdentifier, false)
	}

	t.Run("SnapshotRoyaltyUsedOverRaisedLiveRoyalty", func(t *testing.T) {
		// Listed at 10%; the asset royalty is later raised to 50% via UpdateRoyalties.
		// The buy must honour the 10% snapshot, paying 100000, not the live 50% (500000).
		got := run(t, true, 1000, 5000)
		require.Equal(t, int64(100000), got, "snapshot royalty (10%% of bid) must be paid, not live 50%%")
	})

	t.Run("LegacyOrderWithoutSnapshotFallsBackToLive", func(t *testing.T) {
		// Pre-fork order carries no snapshot: royalty must come from the live asset value.
		got := run(t, false, 0, 1000)
		require.Equal(t, int64(100000), got, "legacy order must use live royalty (10%% of bid)")
	})
}

// TestMarketKApp_Sell_SnapshotsRoyalty verifies KLC-2457 item 1 at list time: once the
// fork is active, Sell captures the asset's live royalty into the order and marks it
// snapshotted; before the fork no snapshot is written, so the stored bytes stay
// deterministic across the rollout and legacy settlement keeps using the live royalty.
func TestMarketKApp_Sell_SnapshotsRoyalty(t *testing.T) {
	t.Parallel()

	const (
		nonce      = uint64(7)
		royaltyPct = uint32(1000) // 10%
	)
	seed := []byte("rand-seed-snap")
	collection := []byte("SNAPSELL")
	nftNonce := []byte("1")
	marketplaceID := []byte("mp-sellsnap")

	run := func(t *testing.T, fixActive bool) *kapps.MarketOrderData {
		marketKApp, accCacher, fc := createTestMarketKApp(t)
		fc.FixAuditChangesV3Value = fixActive

		seller := defaultAddr

		sellerAcc, err := accCacher.LoadUser(seller)
		require.NoError(t, err)
		require.NoError(t, sellerAcc.AddInternalKDA(collection, nftNonce, mock.NFTHolderRecord(1)))
		require.NoError(t, accCacher.UpdateUser(sellerAcc))

		marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
		require.NoError(t, err)
		require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
			ID: marketplaceID, OwnerAddress: seller, Name: []byte("sellsnap"),
			ReferralAddress: seller, ReferralPercentage: 0,
		}))
		require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

		asset := &kapps.KDAData{
			AssetType:    kapps.KDAData_NonFungible,
			OwnerAddress: seller,
			Royalties: &kapps.RoyaltiesData{
				Address:          seller,
				MarketPercentage: royaltyPct,
				SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
			},
		}

		now := int64(1000000)
		blk := &block.Block{Header: &block.BlockHeader{Timestamp: now, RandSeed: seed}}
		receiptsStub := mock.NewReceiptsContextStub()
		var orderID []byte
		ctx := &mock.KAppContextStub{
			ContractIDCalled:    func() int { return 0 },
			ReceiptsCalled:      func() kapp.ReceiptsContext { return receiptsStub },
			BlockCalled:         func() *block.Block { return blk },
			TxNonceCalled:       func() uint64 { return nonce },
			SetReturnDataCalled: func(data [][]byte) { orderID = data[0] },
		}
		require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
			GetKDAKAppCalled: func() kapp.KDAKapp {
				return &stub.KDAKappStub{
					GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
						return nil, asset, nil
					},
				}
			},
		}))

		assetID := []byte(string(collection) + kapps.Sp + string(nftNonce))
		status, err := marketKApp.Sell(seller, &transaction.SellContract{
			MarketType:    transaction.SellContract_BuyItNowMarket,
			MarketplaceID: marketplaceID,
			AssetID:       assetID,
			Price:         int64(1000000),
			EndTime:       now + 3600,
		})
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		_, order, err := marketKApp.GetMarketOrder(orderID)
		require.NoError(t, err)
		return order
	}

	t.Run("ForkActive_SnapshotsLiveRoyaltyAtList", func(t *testing.T) {
		order := run(t, true)
		require.True(t, order.RoyaltySnapshotted, "order must be marked royalty-snapshotted post-fork")
		require.Equal(t, royaltyPct, order.RoyaltyPercentage, "snapshot must capture the live royalty at Sell")
	})

	t.Run("ForkInactive_NoSnapshot", func(t *testing.T) {
		order := run(t, false)
		require.False(t, order.RoyaltySnapshotted, "pre-fork orders must not be snapshotted")
		require.Equal(t, uint32(0), order.RoyaltyPercentage)
	})
}

// A marketplace can already be sitting at empty ReferralAddress with a positive percentage:
// PreForkOmittedAddressStillClears shows that state is reachable today, and an owner can
// arm it deliberately before the fork activates. Sell copies the percentage into every new
// order without ever consulting the address (the only referral validation is the
// MarketPercentage + ReferralPercentage bound), so the marketplace keeps minting orders
// carrying a payout with no payee long after the fork.
//
// The executeBuyMarket fallback is what covers them. It keys on the live address at
// settlement rather than on when the order was listed, so orders created before and after
// the fork are both settleable and no Sell-side gate is needed to unbrick them.
func TestMarketKApp_Sell_IntoClearedReferralMarketplaceStillSettles(t *testing.T) {
	t.Parallel()

	const (
		nonce       = uint64(7)
		price       = int64(1000000)
		referralPct = uint32(1000) // 10%
	)
	seed := []byte("rand-seed-cleared")
	collection := []byte("CLEARSELL")
	nftNonce := []byte("1")
	marketplaceID := []byte("mp-clearsell")

	marketKApp, accCacher, fc := createTestMarketKApp(t)
	fc.FixMarketBuyOverflowValue = true
	fc.SetFork("FixAuditChangesV4", true)

	seller := defaultAddr
	bidder := defaultOther

	sellerAcc, err := accCacher.LoadUser(seller)
	require.NoError(t, err)
	require.NoError(t, sellerAcc.AddInternalKDA(collection, nftNonce, mock.NFTHolderRecord(1)))
	require.NoError(t, accCacher.UpdateUser(sellerAcc))

	bidderAcc, err := accCacher.LoadUser(bidder)
	require.NoError(t, err)
	require.NoError(t, accCacher.UpdateUser(bidderAcc))

	marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)
	// The armed trap: a payout percentage with nobody to pay it to.
	require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
		ID: marketplaceID, OwnerAddress: seller, Name: []byte("clearsell"),
		ReferralAddress: nil, ReferralPercentage: referralPct,
	}))
	require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

	asset := &kapps.KDAData{
		AssetType:    kapps.KDAData_NonFungible,
		OwnerAddress: seller,
		Royalties: &kapps.RoyaltiesData{
			Address:          seller,
			MarketPercentage: 0,
			SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
		},
	}

	now := int64(1000000)
	blk := &block.Block{Header: &block.BlockHeader{Timestamp: now, RandSeed: seed}}
	receiptsStub := mock.NewReceiptsContextStub()
	var orderID []byte
	ctx := &mock.KAppContextStub{
		ContractIDCalled:    func() int { return 0 },
		ReceiptsCalled:      func() kapp.ReceiptsContext { return receiptsStub },
		BlockCalled:         func() *block.Block { return blk },
		TxNonceCalled:       func() uint64 { return nonce },
		SetReturnDataCalled: func(data [][]byte) { orderID = data[0] },
	}
	require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
		GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		GetKDAKAppCalled: func() kapp.KDAKapp {
			return &stub.KDAKappStub{
				GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
					return nil, asset, nil
				},
			}
		},
	}))

	status, err := marketKApp.Sell(seller, &transaction.SellContract{
		MarketType:    transaction.SellContract_BuyItNowMarket,
		MarketplaceID: marketplaceID,
		AssetID:       []byte(string(collection) + kapps.Sp + string(nftNonce)),
		Price:         price,
		EndTime:       now + 3600,
	})
	require.NoError(t, err)
	require.Equal(t, transaction.Transaction_Ok, status)

	_, order, err := marketKApp.GetMarketOrder(orderID)
	require.NoError(t, err)
	require.Equal(t, referralPct, order.ReferralPercentage,
		"Sell snapshots the percentage with no address check, so the new order is armed too")

	order.CurrentBid = price
	order.CurrentBidder = bidder

	marketKappAcc, err = accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)
	bidderAcc, err = accCacher.LoadUser(bidder)
	require.NoError(t, err)

	status, err = marketKApp.ExecuteBuyMarket(bidderAcc, marketKappAcc, order, kdautils.KLVIdentifier)
	require.NoError(t, err, "a freshly listed order must not inherit the unsettleable state")
	require.Equal(t, transaction.Transaction_Ok, status)

	settledSeller, err := accCacher.LoadUser(seller)
	require.NoError(t, err)
	require.Equal(t, price, settledSeller.GetBalance(kdautils.KLVIdentifier, false),
		"the referral share with no payee folds into the order owner's proceeds")
}

// TestMarketKApp_Claim_MarketClaimRoyaltyReferralInflation verifies KLC-2457 item 2:
// executeBuyMarket is reached not only from Buy() but also from Claim() auction
// settlement, and the FixMarketBuyOverflow guard must reject an inflated payout on that
// path too. The order carries no royalty snapshot (legacy auction), so settlement uses
// the live 100% royalty + 100% referral — referral + royalties exceed the bid.
func TestMarketKApp_Claim_MarketClaimRoyaltyReferralInflation(t *testing.T) {
	t.Parallel()

	const bid = int64(25600000000000)
	const blockTime = int64(1000000)

	collectionID := []byte("NFLATION-ESGO")
	assetID := []byte("1")
	marketplaceID := []byte("41dc8c7826c6840e")
	orderID := []byte("claim-order-1")

	// settleViaClaim stores an expired auction whose winning bid clears the reserve, then
	// settles it through Claim() (the MarketClaim path) and returns the result plus the
	// attacker's KLV balance (attacker is marketplace owner, referral and royalty target).
	settleViaClaim := func(t *testing.T, fixEnabled bool) (transaction.Transaction_TXResultCode, error, int64) {
		marketKApp, accCacher, forkController := createTestMarketKApp(t)
		forkController.FixMarketBuyOverflowValue = fixEnabled

		attacker := defaultAddr
		bidder := defaultOther
		for _, addr := range [][]byte{attacker, bidder} {
			acc, err := accCacher.LoadUser(addr)
			require.NoError(t, err)
			require.NoError(t, accCacher.UpdateUser(acc))
		}

		marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
		require.NoError(t, err)
		require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
			ID:                 marketplaceID,
			OwnerAddress:       attacker,
			Name:               []byte("Inflation Market"),
			ReferralAddress:    attacker,
			ReferralPercentage: core.HundredPercent,
		}))
		require.NoError(t, marketKappAcc.AddInternalKDA(collectionID, assetID, mock.NFTHolderRecord(1)))

		order := &kapps.MarketOrderData{
			ID:                 orderID,
			MarketplaceID:      marketplaceID,
			MarketType:         kapps.MarketOrderData_Auction,
			OwnerAddress:       attacker,
			CollectionID:       collectionID,
			AssetID:            assetID,
			CurrencyID:         kdautils.KLVIdentifier,
			Price:              bid,
			ReservePrice:       bid,
			ReferralPercentage: core.HundredPercent,
			CurrentBid:         bid,
			CurrentBidder:      bidder,
			EndTime:            blockTime - 1, // expired auction → settles on claim
		}
		require.NoError(t, marketKApp.SetMarketOrder(marketKappAcc, order))
		require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

		asset := &kapps.KDAData{
			OwnerAddress: attacker,
			Royalties: &kapps.RoyaltiesData{
				Address:          attacker,
				MarketPercentage: core.HundredPercent,
				SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
			},
		}

		blk := &block.Block{Header: &block.BlockHeader{Timestamp: blockTime}}
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
			BlockCalled:      func() *block.Block { return blk },
		}
		require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
			GetKDAKAppCalled: func() kapp.KDAKapp {
				return &stub.KDAKappStub{
					GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
						return nil, asset, nil
					},
				}
			},
		}))

		status, err := marketKApp.Claim(bidder, &transaction.ClaimContract{
			ClaimType: transaction.ClaimContract_MarketClaim,
			ID:        orderID,
		})

		attackerAcc, e := accCacher.LoadUser(attacker)
		require.NoError(t, e)
		return status, err, attackerAcc.GetBalance(kdautils.KLVIdentifier, false)
	}

	t.Run("FixDisabled_MintsKLVFromThinAir", func(t *testing.T) {
		status, err, attackerBal := settleViaClaim(t, false)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
		// referral 100% + royalties 100%: attacker collects the bid twice, nothing debited.
		require.Equal(t, int64(2*bid), attackerBal, "MarketClaim path mints without the guard")
	})

	t.Run("FixEnabled_RejectsInflation", func(t *testing.T) {
		status, err, attackerBal := settleViaClaim(t, true)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_AmountInvalid, status)
		require.Equal(t, int64(0), attackerBal, "guard must reject the inflated MarketClaim payout")
	})
}

func TestMarketKApp_ComputeSplitRoyalties_OverflowGuard(t *testing.T) {
	const pool = int64(1000000)
	const overflowPct = int64(0x80000000)

	run := func(t *testing.T, fixActive bool) (transaction.Transaction_TXResultCode, error, int64, int64) {
		marketKApp, accCacher, fc := createTestMarketKApp(t)
		fc.FixMarketBuyOverflowValue = fixActive

		recipient := makeAddress("splitRcpt")
		acc, err := accCacher.LoadUser(recipient)
		require.NoError(t, err)
		require.NoError(t, accCacher.UpdateUser(acc))

		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 1 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		order := &kapps.MarketOrderData{ID: []byte("order-1"), MarketplaceID: []byte("mp-1")}

		royaltiesToPay := pool
		status, err := marketKApp.ComputeSplitRoyalties(ctx, hex.EncodeToString(recipient), order,
			kdautils.KLVIdentifier, pool, overflowPct, &royaltiesToPay)

		bal := int64(0)
		if a, e := accCacher.LoadUser(recipient); e == nil {
			bal = a.GetBalance(kdautils.KLVIdentifier, false)
		}
		return status, err, bal, royaltiesToPay
	}

	t.Run("PreFork_StillMints", func(t *testing.T) {
		status, err, bal, rtp := run(t, false)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
		require.Greater(t, bal, pool, "pre-fork: split recipient over-paid (mint)")
		require.Less(t, rtp, int64(0))
	})

	t.Run("PostFork_Rejected", func(t *testing.T) {
		status, err, bal, rtp := run(t, true)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
		require.Equal(t, int64(0), bal, "post-fork: nothing credited")
		require.Equal(t, pool, rtp)
	})
}

func TestMarketKApp_ExecuteBuyMarket_SplitOverflowGuard(t *testing.T) {
	const bid = int64(1000000)
	collectionID := []byte("OVF-COLL")
	assetID := []byte("1")
	marketplaceID := []byte("mp-ovf")

	run := func(t *testing.T, fixActive bool) (transaction.Transaction_TXResultCode, error, int64) {
		marketKApp, accCacher, fc := createTestMarketKApp(t)
		fc.FixMarketBuyOverflowValue = fixActive

		seller := defaultAddr
		bidder := defaultOther
		splitRecipient := makeAddress("attackerSplit")
		for _, addr := range [][]byte{seller, bidder, splitRecipient} {
			acc, err := accCacher.LoadUser(addr)
			require.NoError(t, err)
			require.NoError(t, accCacher.UpdateUser(acc))
		}

		marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
		require.NoError(t, err)
		require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
			ID: marketplaceID, OwnerAddress: seller, Name: []byte("ovf"),
			ReferralAddress: seller, ReferralPercentage: 0,
		}))
		require.NoError(t, marketKappAcc.AddInternalKDA(collectionID, assetID, mock.NFTHolderRecord(1)))
		require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

		asset := &kapps.KDAData{
			OwnerAddress: seller,
			Royalties: &kapps.RoyaltiesData{
				Address:          seller,
				MarketPercentage: 1000,
				SplitRoyalties: map[string]*kapps.RoyaltySplitData{
					hex.EncodeToString(splitRecipient): {PercentMarketPercentage: 0x80000000},
				},
			},
		}

		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
			GetKDAKAppCalled: func() kapp.KDAKapp {
				return &stub.KDAKappStub{
					GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
						return nil, asset, nil
					},
				}
			},
		}))

		order := &kapps.MarketOrderData{
			ID: []byte("order-ovf"), MarketplaceID: marketplaceID,
			MarketType: kapps.MarketOrderData_BuyItNow, OwnerAddress: seller,
			CollectionID: collectionID, AssetID: assetID, CurrencyID: kdautils.KLVIdentifier,
			Price: bid, ReferralPercentage: 0, CurrentBid: bid, CurrentBidder: bidder,
		}
		bidderAcc, err := accCacher.LoadUser(bidder)
		require.NoError(t, err)

		status, err := marketKApp.ExecuteBuyMarket(bidderAcc, marketKappAcc, order, kdautils.KLVIdentifier)
		splitBal := int64(0)
		if a, e := accCacher.LoadUser(splitRecipient); e == nil {
			splitBal = a.GetBalance(kdautils.KLVIdentifier, false)
		}
		return status, err, splitBal
	}

	t.Run("PreFork_MintsDespiteOldGuard", func(t *testing.T) {
		status, err, splitBal := run(t, false)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)
		require.Greater(t, splitBal, bid, "pre-fork: split overflow mints > bid even though marketOwnerAmount >= 0")
	})

	t.Run("PostFork_Rejected", func(t *testing.T) {
		status, err, splitBal := run(t, true)
		require.Error(t, err)
		require.Equal(t, transaction.Transaction_ParameterInvalid, status)
		require.Equal(t, int64(0), splitBal, "post-fork: no mint, buy rejected")
	})
}

func TestMarketKApp_ExecuteBuyMarket_MultiRecipientGuardMidLoop(t *testing.T) {
	const bid = int64(1000000)
	collectionID := []byte("MR-COLL")
	assetID := []byte("1")
	marketplaceID := []byte("mp-mr")

	marketKApp, accCacher, fc := createTestMarketKApp(t)
	fc.FixMarketBuyOverflowValue = true
	// The guard fires inside the settlement loop only before FixAuditChangesV6; after it,
	// checkSettlementControls refuses the same overflow before any credit (see
	// TestMarketAssetControls_SplitOverflowRefusedBeforeAnyCredit).
	fc.FixAuditChangesV6Value = false

	seller := defaultAddr
	bidder := defaultOther
	r1 := makeAddress("split-r1")
	r2 := makeAddress("split-r2")
	for _, addr := range [][]byte{seller, bidder, r1, r2} {
		acc, err := accCacher.LoadUser(addr)
		require.NoError(t, err)
		require.NoError(t, accCacher.UpdateUser(acc))
	}

	marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)
	require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
		ID: marketplaceID, OwnerAddress: seller, Name: []byte("mr"),
		ReferralAddress: seller, ReferralPercentage: 0,
	}))
	require.NoError(t, marketKappAcc.AddInternalKDA(collectionID, assetID, mock.NFTHolderRecord(1)))
	require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

	asset := &kapps.KDAData{
		OwnerAddress: seller,
		Royalties: &kapps.RoyaltiesData{
			Address:          seller,
			MarketPercentage: 1000,
			SplitRoyalties: map[string]*kapps.RoyaltySplitData{
				hex.EncodeToString(r1): {PercentMarketPercentage: 6000},
				hex.EncodeToString(r2): {PercentMarketPercentage: 6000},
			},
		},
	}

	receiptsStub := mock.NewReceiptsContextStub()
	ctx := &mock.KAppContextStub{
		ContractIDCalled: func() int { return 0 },
		ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
	}
	require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
		GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		GetKDAKAppCalled: func() kapp.KDAKapp {
			return &stub.KDAKappStub{
				GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
					return nil, asset, nil
				},
			}
		},
	}))

	order := &kapps.MarketOrderData{
		ID: []byte("order-mr"), MarketplaceID: marketplaceID,
		MarketType: kapps.MarketOrderData_BuyItNow, OwnerAddress: seller,
		CollectionID: collectionID, AssetID: assetID, CurrencyID: kdautils.KLVIdentifier,
		Price: bid, ReferralPercentage: 0, CurrentBid: bid, CurrentBidder: bidder,
	}
	bidderAcc, err := accCacher.LoadUser(bidder)
	require.NoError(t, err)

	status, err := marketKApp.ExecuteBuyMarket(bidderAcc, marketKappAcc, order, kdautils.KLVIdentifier)
	require.Error(t, err)
	require.Equal(t, transaction.Transaction_ParameterInvalid, status)

	royaltyPool := bid * 1000 / int64(core.HundredPercent)
	expectedOne := royaltyPool * 6000 / int64(core.HundredPercent)
	r1acc, err := accCacher.LoadUser(r1)
	require.NoError(t, err)
	r2acc, err := accCacher.LoadUser(r2)
	require.NoError(t, err)
	credited := r1acc.GetBalance(kdautils.KLVIdentifier, false) + r2acc.GetBalance(kdautils.KLVIdentifier, false)
	require.Equal(t, expectedOne, credited)
}

func TestMarketKApp_GetMarketEscrowTotal(t *testing.T) {
	t.Parallel()

	marshalizer := marshal.NewProtoMarshalizer()
	mk, err := NewMarketKApp(&ArgsNewMarketKApp{
		Hasher:         &sha256.Sha256{},
		Marshalizer:    marshalizer,
		PubkeyConv:     mock.NewPubkeyConverterMock(32),
		ForkController: mock.NewForkControllerStub(),
	})
	require.NoError(t, err)

	orders := []*kapps.MarketOrderData{
		{ID: []byte("o1"), CurrencyID: []byte("KLV"), CurrentBid: 500, RoyaltiesFixedDeposit: 100},                  // 600
		{ID: []byte("o2"), CurrencyID: []byte("KLV"), CurrentBid: 1500, RoyaltiesFixedDeposit: 0},                   // 1500
		{ID: []byte("o3"), CurrencyID: []byte("ABC"), CurrentBid: 9999, RoyaltiesFixedDeposit: 50},                  // 50: deposit only, bid not KLV
		{ID: []byte("o4"), CurrencyID: []byte("KLV"), CurrentBid: 777, RoyaltiesFixedDeposit: 200, IsClaimed: true}, // 0: claimed
	}

	orderStore := make(map[string][]byte)
	leaves := make([]data.KeyValueHolder, 0, len(orders)+1)
	for _, o := range orders {
		key := kdautils.ToMarketOrderKey(o.ID)
		val, errMarshal := marshalizer.Marshal(o)
		require.NoError(t, errMarshal)
		orderStore[string(key)] = val
		leaves = append(leaves, keyValStorage.NewKeyValStorage(key, nil))
	}
	// a non-order leaf must be ignored by the MKT prefix filter
	leaves = append(leaves, keyValStorage.NewKeyValStorage([]byte("OTHER/x"), []byte("ignored")))

	trieStub := &mock.TrieStub{
		GetAllLeavesOnChannelCalled: func(_ []byte) (*data.TrieIteratorChannels, error) {
			return data.NewCompletedTrieIteratorChannels(leaves...), nil
		},
	}
	app := &mock.KAppAccountHandlerStub{
		DataTrieCalled:    func() data.Trie { return trieStub },
		GetRootHashCalled: func() []byte { return []byte("root") },
		GetStorageCalled:  func(key []byte) []byte { return orderStore[string(key)] },
	}
	require.NoError(t, mk.SetAccountsCacher(&mock.AccountsCacherStub{
		LoadKAppUncachedCalled: func(_ []byte) (state.KAppAccountHandler, error) { return app, nil },
	}))

	total, err := mk.GetMarketEscrowTotal()
	require.NoError(t, err)
	require.Equal(t, int64(2150), total)
}

func TestMarketKApp_GetMarketEscrowTotal_ErrorPaths(t *testing.T) {
	t.Parallel()

	newEscrowKApp := func(t *testing.T) kapp.MarketKapp {
		mk, err := NewMarketKApp(&ArgsNewMarketKApp{
			Hasher:         &sha256.Sha256{},
			Marshalizer:    marshal.NewProtoMarshalizer(),
			PubkeyConv:     mock.NewPubkeyConverterMock(32),
			ForkController: mock.NewForkControllerStub(),
		})
		require.NoError(t, err)
		return mk
	}

	appWithOrders := func(orders map[string][]byte) *mock.KAppAccountHandlerStub {
		leaves := make([]data.KeyValueHolder, 0, len(orders))
		for key := range orders {
			leaves = append(leaves, keyValStorage.NewKeyValStorage([]byte(key), nil))
		}
		return &mock.KAppAccountHandlerStub{
			DataTrieCalled: func() data.Trie {
				return &mock.TrieStub{GetAllLeavesOnChannelCalled: func(_ []byte) (*data.TrieIteratorChannels, error) {
					return data.NewCompletedTrieIteratorChannels(leaves...), nil
				}}
			},
			GetRootHashCalled: func() []byte { return []byte("root") },
			GetStorageCalled:  func(key []byte) []byte { return orders[string(key)] },
		}
	}

	setApp := func(t *testing.T, mk kapp.MarketKapp, app state.KAppAccountHandler) {
		require.NoError(t, mk.SetAccountsCacher(&mock.AccountsCacherStub{
			LoadKAppUncachedCalled: func(_ []byte) (state.KAppAccountHandler, error) { return app, nil },
		}))
	}

	orderKey := func(id string) string { return string(kdautils.ToMarketOrderKey([]byte(id))) }

	t.Run("LoadKAppUncached error propagates", func(t *testing.T) {
		t.Parallel()
		mk := newEscrowKApp(t)
		expectedErr := errors.New("load failed")
		require.NoError(t, mk.SetAccountsCacher(&mock.AccountsCacherStub{
			LoadKAppUncachedCalled: func(_ []byte) (state.KAppAccountHandler, error) { return nil, expectedErr },
		}))
		total, err := mk.GetMarketEscrowTotal()
		require.ErrorIs(t, err, expectedErr)
		require.Zero(t, total)
	})

	t.Run("nil data trie returns zero", func(t *testing.T) {
		t.Parallel()
		mk := newEscrowKApp(t)
		setApp(t, mk, &mock.KAppAccountHandlerStub{DataTrieCalled: func() data.Trie { return nil }})
		total, err := mk.GetMarketEscrowTotal()
		require.NoError(t, err)
		require.Zero(t, total)
	})

	t.Run("failed order read is not reported as a total", func(t *testing.T) {
		t.Parallel()
		mk := newEscrowKApp(t)
		expectedErr := errors.New("trie node missing from the DB")
		app := appWithOrders(map[string][]byte{orderKey("o1"): nil})
		app.GetStorageWithErrorCalled = func(_ []byte) ([]byte, error) { return nil, expectedErr }
		setApp(t, mk, app)
		total, err := mk.GetMarketEscrowTotal()
		require.ErrorIs(t, err, expectedErr)
		require.Zero(t, total)
	})

	t.Run("GetAllLeavesOnChannel error propagates", func(t *testing.T) {
		t.Parallel()
		mk := newEscrowKApp(t)
		expectedErr := errors.New("trie error")
		setApp(t, mk, &mock.KAppAccountHandlerStub{
			DataTrieCalled: func() data.Trie {
				return &mock.TrieStub{GetAllLeavesOnChannelCalled: func(_ []byte) (*data.TrieIteratorChannels, error) {
					return nil, expectedErr
				}}
			},
			GetRootHashCalled: func() []byte { return []byte("root") },
		})
		total, err := mk.GetMarketEscrowTotal()
		require.ErrorIs(t, err, expectedErr)
		require.Zero(t, total)
	})

	t.Run("truncated leaves walk is not reported as a total", func(t *testing.T) {
		t.Parallel()
		mk := newEscrowKApp(t)
		marshalizer := marshal.NewProtoMarshalizer()
		raw, err := marshalizer.Marshal(&kapps.MarketOrderData{ID: []byte("o1"), CurrencyID: []byte("KLV"), CurrentBid: 500})
		require.NoError(t, err)

		orders := map[string][]byte{orderKey("o1"): raw}
		expectedErr := errors.New("trie iteration failed")
		setApp(t, mk, &mock.KAppAccountHandlerStub{
			DataTrieCalled: func() data.Trie {
				return &mock.TrieStub{GetAllLeavesOnChannelCalled: func(_ []byte) (*data.TrieIteratorChannels, error) {
					return data.NewFailedTrieIteratorChannels(
						expectedErr,
						keyValStorage.NewKeyValStorage(kdautils.ToMarketOrderKey([]byte("o1")), nil),
					), nil
				}}
			},
			GetRootHashCalled: func() []byte { return []byte("root") },
			GetStorageCalled:  func(key []byte) []byte { return orders[string(key)] },
		})

		total, err := mk.GetMarketEscrowTotal()
		require.ErrorIs(t, err, expectedErr)
		require.Zero(t, total)
	})

	t.Run("undecodable order errors out", func(t *testing.T) {
		t.Parallel()
		mk := newEscrowKApp(t)
		setApp(t, mk, appWithOrders(map[string][]byte{orderKey("bad"): {0xff, 0xfe, 0xfd}}))
		total, err := mk.GetMarketEscrowTotal()
		require.Error(t, err)
		require.Zero(t, total)
	})

	t.Run("empty and negative orders are skipped", func(t *testing.T) {
		t.Parallel()
		mk := newEscrowKApp(t)
		marshalizer := marshal.NewProtoMarshalizer()
		negRaw, err := marshalizer.Marshal(&kapps.MarketOrderData{ID: []byte("neg"), RoyaltiesFixedDeposit: -100})
		require.NoError(t, err)
		goodRaw, err := marshalizer.Marshal(&kapps.MarketOrderData{ID: []byte("ok"), CurrencyID: []byte("KLV"), CurrentBid: 500, RoyaltiesFixedDeposit: 100})
		require.NoError(t, err)
		setApp(t, mk, appWithOrders(map[string][]byte{
			orderKey("empty"): nil, // deleted entry, skipped
			orderKey("neg"):   negRaw,
			orderKey("ok"):    goodRaw,
		}))
		total, err := mk.GetMarketEscrowTotal()
		require.NoError(t, err)
		require.Equal(t, int64(600), total)
	})

	t.Run("overflowing sum is skipped", func(t *testing.T) {
		t.Parallel()
		mk := newEscrowKApp(t)
		marshalizer := marshal.NewProtoMarshalizer()
		maxRaw, err := marshalizer.Marshal(&kapps.MarketOrderData{ID: []byte("max"), RoyaltiesFixedDeposit: math.MaxInt64})
		require.NoError(t, err)
		max2Raw, err := marshalizer.Marshal(&kapps.MarketOrderData{ID: []byte("max2"), RoyaltiesFixedDeposit: math.MaxInt64})
		require.NoError(t, err)
		setApp(t, mk, appWithOrders(map[string][]byte{
			orderKey("max"):  maxRaw,
			orderKey("max2"): max2Raw,
		}))
		total, err := mk.GetMarketEscrowTotal()
		require.NoError(t, err)
		require.Equal(t, int64(math.MaxInt64), total) // second entry skipped, no wrap-around
	})
}

// Sell fixes ReferralPercentage into every order but used to leave the beneficiary to
// settlement, which reloaded the live marketplace. Once FixAuditChangesV4 is active the
// address is captured at list time too, so both halves of the referral payout are decided
// when the bidder can still see them. Before the fork nothing is written, keeping the
// stored order bytes deterministic across the rollout.
func TestMarketKApp_Sell_SnapshotsReferralAddress(t *testing.T) {
	t.Parallel()

	const nonce = uint64(11)
	seed := []byte("rand-seed-refsnap")
	collection := []byte("REFSELL")
	nftNonce := []byte("1")
	marketplaceID := []byte("mp-refsnap")

	run := func(t *testing.T, fixActive bool) *kapps.MarketOrderData {
		marketKApp, accCacher, fc := createTestMarketKApp(t)
		fc.FixAuditChangesV4Value = fixActive

		seller := defaultAddr
		referral := makeAddress("referral-at-list")

		sellerAcc, err := accCacher.LoadUser(seller)
		require.NoError(t, err)
		require.NoError(t, sellerAcc.AddInternalKDA(collection, nftNonce, mock.NFTHolderRecord(1)))
		require.NoError(t, accCacher.UpdateUser(sellerAcc))

		marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
		require.NoError(t, err)
		require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
			ID: marketplaceID, OwnerAddress: seller, Name: []byte("refsnap"),
			ReferralAddress: referral, ReferralPercentage: 500,
		}))
		require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

		asset := &kapps.KDAData{
			AssetType:    kapps.KDAData_NonFungible,
			OwnerAddress: seller,
			Royalties: &kapps.RoyaltiesData{
				Address:          seller,
				MarketPercentage: 0,
				SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
			},
		}

		now := int64(1000000)
		blk := &block.Block{Header: &block.BlockHeader{Timestamp: now, RandSeed: seed}}
		receiptsStub := mock.NewReceiptsContextStub()
		var orderID []byte
		ctx := &mock.KAppContextStub{
			ContractIDCalled:    func() int { return 0 },
			ReceiptsCalled:      func() kapp.ReceiptsContext { return receiptsStub },
			BlockCalled:         func() *block.Block { return blk },
			TxNonceCalled:       func() uint64 { return nonce },
			SetReturnDataCalled: func(data [][]byte) { orderID = data[0] },
		}
		require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
			GetKDAKAppCalled: func() kapp.KDAKapp {
				return &stub.KDAKappStub{
					GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
						return nil, asset, nil
					},
				}
			},
		}))

		assetID := []byte(string(collection) + kapps.Sp + string(nftNonce))
		status, err := marketKApp.Sell(seller, &transaction.SellContract{
			MarketType:    transaction.SellContract_BuyItNowMarket,
			MarketplaceID: marketplaceID,
			AssetID:       assetID,
			Price:         int64(1000000),
			EndTime:       now + 3600,
		})
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		_, order, err := marketKApp.GetMarketOrder(orderID)
		require.NoError(t, err)
		return order
	}

	t.Run("ForkActive_SnapshotsLiveAddressAtList", func(t *testing.T) {
		order := run(t, true)
		require.True(t, order.ReferralSnapshotted, "order must be marked referral-snapshotted post-fork")
		require.Equal(t, makeAddress("referral-at-list"), order.ReferralAddress,
			"snapshot must capture the marketplace referral address at Sell")
		require.Equal(t, uint32(500), order.ReferralPercentage)
	})

	t.Run("ForkInactive_NoSnapshot", func(t *testing.T) {
		order := run(t, false)
		require.False(t, order.ReferralSnapshotted, "pre-fork orders must not be snapshotted")
		require.Empty(t, order.ReferralAddress)
		require.Equal(t, uint32(500), order.ReferralPercentage, "the percentage snapshot is unchanged")
	})
}

// The clearing bug KLC-2570 reported had a more severe sibling: settlement reloaded the
// live marketplace for the referral address, so an owner could call ConfigMarketplace
// mid-auction and repoint it to another address they control. The bid is already escrowed
// at that point, so the referral cut left for a party the bidder never agreed to, with no
// revert and nothing in the record marking the redirection.
//
// With the address snapshotted at Sell, the payout follows the order, not the marketplace.
func TestMarketKApp_ExecuteBuyMarket_RedirectedReferralAddress(t *testing.T) {
	t.Parallel()

	const (
		bid         = int64(1000000)
		referralPct = uint32(500) // 5%
	)
	collectionID := []byte("REDIR-COLL")
	assetID := []byte("1")
	marketplaceID := []byte("mp-redir")

	// run lists against referral address A, repoints the live marketplace to B, then
	// settles. It returns what A and B were credited.
	run := func(t *testing.T, snapshotted bool) (paidToListed, paidToRedirected int64) {
		marketKApp, accCacher, fc := createTestMarketKApp(t)
		fc.FixMarketBuyOverflowValue = true
		fc.FixAuditChangesV4Value = true

		seller := defaultAddr
		bidder := defaultOther
		listedReferral := makeAddress("referral-listed")
		redirectedReferral := makeAddress("referral-redirected")
		for _, addr := range [][]byte{seller, bidder, listedReferral, redirectedReferral} {
			acc, err := accCacher.LoadUser(addr)
			require.NoError(t, err)
			require.NoError(t, accCacher.UpdateUser(acc))
		}

		marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
		require.NoError(t, err)
		// The live marketplace already carries the redirected address: the owner
		// repointed it after the order was listed and before settlement.
		require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
			ID: marketplaceID, OwnerAddress: seller, Name: []byte("redir"),
			ReferralAddress: redirectedReferral, ReferralPercentage: referralPct,
		}))
		require.NoError(t, marketKappAcc.AddInternalKDA(collectionID, assetID, mock.NFTHolderRecord(1)))
		require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

		asset := &kapps.KDAData{
			OwnerAddress: seller,
			Royalties: &kapps.RoyaltiesData{
				Address:          seller,
				MarketPercentage: 0,
				SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
			},
		}

		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
		}
		require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
			GetKDAKAppCalled: func() kapp.KDAKapp {
				return &stub.KDAKappStub{
					GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
						return nil, asset, nil
					},
				}
			},
		}))

		order := &kapps.MarketOrderData{
			ID: []byte("order-redir"), MarketplaceID: marketplaceID,
			MarketType: kapps.MarketOrderData_BuyItNow, OwnerAddress: seller,
			CollectionID: collectionID, AssetID: assetID, CurrencyID: kdautils.KLVIdentifier,
			Price: bid, ReferralPercentage: referralPct, CurrentBid: bid, CurrentBidder: bidder,
		}
		if snapshotted {
			order.ReferralAddress = listedReferral
			order.ReferralSnapshotted = true
		}

		bidderAcc, err := accCacher.LoadUser(bidder)
		require.NoError(t, err)

		status, err := marketKApp.ExecuteBuyMarket(bidderAcc, marketKappAcc, order, kdautils.KLVIdentifier)
		require.NoError(t, err)
		require.Equal(t, transaction.Transaction_Ok, status)

		listedAcc, err := accCacher.LoadUser(listedReferral)
		require.NoError(t, err)
		redirectedAcc, err := accCacher.LoadUser(redirectedReferral)
		require.NoError(t, err)
		return listedAcc.GetBalance(kdautils.KLVIdentifier, false),
			redirectedAcc.GetBalance(kdautils.KLVIdentifier, false)
	}

	t.Run("SnapshottedOrderPaysTheAddressTheBidderSaw", func(t *testing.T) {
		paidToListed, paidToRedirected := run(t, true)
		require.Equal(t, int64(50000), paidToListed, "5%% of the bid must go to the listed referral address")
		require.Zero(t, paidToRedirected, "the mid-auction redirection must not divert the referral share")
	})

	t.Run("LegacyOrderWithoutSnapshotFollowsLiveMarketplace", func(t *testing.T) {
		// Pre-fork orders carry no snapshot, so they keep resolving the live address.
		// Documented, not endorsed: the snapshot is what closes the redirection, and it
		// can only apply to orders listed at or after the fork.
		paidToListed, paidToRedirected := run(t, false)
		require.Zero(t, paidToListed)
		require.Equal(t, int64(50000), paidToRedirected)
	})
}

// A snapshotted order whose captured address is empty must still settle. CreateMarketplace
// accepts a positive ReferralPercentage with no address, so the snapshot can be empty
// through no fault of the bidder; without the drop the payout would target the empty
// address and strand the escrowed asset exactly like the case KLC-2570 reported.
func TestMarketKApp_ExecuteBuyMarket_EmptySnapshottedReferralStillSettles(t *testing.T) {
	t.Parallel()

	const (
		bid         = int64(1000000)
		referralPct = uint32(500) // 5%
	)
	collectionID := []byte("EMPTY-SNAP")
	assetID := []byte("1")
	marketplaceID := []byte("mp-emptysnap")

	marketKApp, accCacher, fc := createTestMarketKApp(t)
	fc.FixMarketBuyOverflowValue = true
	fc.FixAuditChangesV4Value = true

	seller := defaultAddr
	bidder := defaultOther
	for _, addr := range [][]byte{seller, bidder} {
		acc, err := accCacher.LoadUser(addr)
		require.NoError(t, err)
		require.NoError(t, accCacher.UpdateUser(acc))
	}

	marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
	require.NoError(t, err)
	require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
		ID: marketplaceID, OwnerAddress: seller, Name: []byte("emptysnap"),
		ReferralPercentage: referralPct,
	}))
	require.NoError(t, marketKappAcc.AddInternalKDA(collectionID, assetID, mock.NFTHolderRecord(1)))
	require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

	asset := &kapps.KDAData{
		OwnerAddress: seller,
		Royalties: &kapps.RoyaltiesData{
			Address:          seller,
			MarketPercentage: 0,
			SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
		},
	}

	receiptsStub := mock.NewReceiptsContextStub()
	ctx := &mock.KAppContextStub{
		ContractIDCalled: func() int { return 0 },
		ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
	}
	require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
		GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
		GetKDAKAppCalled: func() kapp.KDAKapp {
			return &stub.KDAKappStub{
				GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
					return nil, asset, nil
				},
			}
		},
	}))

	order := &kapps.MarketOrderData{
		ID: []byte("order-emptysnap"), MarketplaceID: marketplaceID,
		MarketType: kapps.MarketOrderData_BuyItNow, OwnerAddress: seller,
		CollectionID: collectionID, AssetID: assetID, CurrencyID: kdautils.KLVIdentifier,
		Price: bid, ReferralPercentage: referralPct, CurrentBid: bid, CurrentBidder: bidder,
		ReferralSnapshotted: true,
	}

	bidderAcc, err := accCacher.LoadUser(bidder)
	require.NoError(t, err)

	status, err := marketKApp.ExecuteBuyMarket(bidderAcc, marketKappAcc, order, kdautils.KLVIdentifier)
	require.NoError(t, err)
	require.Equal(t, transaction.Transaction_Ok, status)

	// The dropped referral share folds into the order owner's proceeds rather than
	// stranding inside the KApp.
	sellerAcc, err := accCacher.LoadUser(seller)
	require.NoError(t, err)
	require.Equal(t, bid, sellerAcc.GetBalance(kdautils.KLVIdentifier, false))
}

// An ended auction whose reserve was met has a single exit: Claim, which settles through
// executeBuyMarket. The percentage royalty used to load its receiver with
// GetExistingUserAccount, so a collection owner could point ChangeRoyaltiesReceiver at an
// address that never had an account and every Claim failed from then on. CancelOrder refuses
// expired orders, so the asset and the bid stayed in escrow (KLC-2751).
//
// Once FixAuditChangesV6 is active the receiver is loaded like every other settlement payee,
// creating the account when it is missing. Before the fork the failure is kept, so a replay
// of history returns the same result.
func TestMarketKApp_Claim_EndedAuctionRoyaltyReceiverWithoutAccount(t *testing.T) {
	t.Parallel()

	const (
		bid        = int64(1000000)
		blockTime  = int64(1000000)
		royaltyPct = uint32(1000) // 10%
	)
	collectionID := []byte("NOACC-COLL")
	assetID := []byte("1")
	marketplaceID := []byte("mp-noacc")
	orderID := []byte("order-noacc")

	seller := defaultAddr
	bidder := defaultOther
	creator := makeAddress("creator")
	receiver := makeAddress("receiver-no-account")

	// Eight zero bytes followed by the WASM VM type: the layout of a smart contract address.
	scReceiver := make([]byte, 32)
	copy(scReceiver[core.NumInitCharactersForScAddress-core.VMTypeLen:], common.WasmVirtualMachine)
	copy(scReceiver[core.NumInitCharactersForScAddress:], []byte("sc-receiver"))
	require.True(t, core.IsSmartContractAddress(scReceiver))

	type settlement struct {
		status      transaction.Transaction_TXResultCode
		err         error
		accCacher   state.AccountsCacher
		storedOrder *kapps.MarketOrderData
	}

	// settleViaClaim stores an expired auction whose winning bid clears the reserve and
	// settles it through Claim(). royaltiesReceiver is the asset's royalties address at
	// settlement and never had an account created.
	settleViaClaim := func(t *testing.T, fixEnabled bool, royaltiesReceiver []byte) settlement {
		marketKApp, accCacher, fc := createTestMarketKApp(t)
		fc.FixMarketBuyOverflowValue = true
		fc.KdaFprValue = true
		fc.FixAuditChangesV6Value = fixEnabled

		for _, addr := range [][]byte{seller, bidder, creator} {
			acc, err := accCacher.LoadUser(addr)
			require.NoError(t, err)
			require.NoError(t, accCacher.UpdateUser(acc))
		}

		marketKappAcc, err := accCacher.LoadKApp(kapps.MarketKAppAddress)
		require.NoError(t, err)
		require.NoError(t, marketKApp.SetMarketplace(marketKappAcc, &kapps.Marketplace{
			ID: marketplaceID, OwnerAddress: seller, Name: []byte("noacc"),
		}))
		require.NoError(t, marketKappAcc.AddInternalKDA(collectionID, assetID, mock.NFTHolderRecord(1)))

		order := &kapps.MarketOrderData{
			ID: orderID, MarketplaceID: marketplaceID,
			MarketType: kapps.MarketOrderData_Auction, OwnerAddress: seller,
			CollectionID: collectionID, AssetID: assetID, CurrencyID: kdautils.KLVIdentifier,
			Price: bid, ReservePrice: bid, CurrentBid: bid, CurrentBidder: bidder,
			EndTime:           blockTime - 1, // expired auction → settles on claim
			RoyaltyPercentage: royaltyPct, RoyaltySnapshotted: true,
		}
		require.NoError(t, marketKApp.SetMarketOrder(marketKappAcc, order))
		require.NoError(t, accCacher.UpdateKapp(marketKappAcc))

		asset := &kapps.KDAData{
			OwnerAddress: creator,
			Royalties: &kapps.RoyaltiesData{
				Address:          royaltiesReceiver,
				MarketPercentage: royaltyPct,
				SplitRoyalties:   make(map[string]*kapps.RoyaltySplitData),
			},
		}

		blk := &block.Block{Header: &block.BlockHeader{Timestamp: blockTime}}
		receiptsStub := mock.NewReceiptsContextStub()
		ctx := &mock.KAppContextStub{
			ContractIDCalled: func() int { return 0 },
			ReceiptsCalled:   func() kapp.ReceiptsContext { return receiptsStub },
			BlockCalled:      func() *block.Block { return blk },
		}
		require.NoError(t, marketKApp.SetKAppController(&stub.KAppControllerStub{
			GetCurrentKAppContextCalled: func() kapp.KappContext { return ctx },
			GetKDAKAppCalled: func() kapp.KDAKapp {
				return &stub.KDAKappStub{
					GetKDACalled: func(_ []byte) (state.KAppAccountHandler, *kapps.KDAData, error) {
						return nil, asset, nil
					},
				}
			},
		}))

		status, err := marketKApp.Claim(bidder, &transaction.ClaimContract{
			ClaimType: transaction.ClaimContract_MarketClaim,
			ID:        orderID,
		})

		_, storedOrder, e := marketKApp.GetMarketOrder(orderID)
		require.NoError(t, e)
		return settlement{status: status, err: err, accCacher: accCacher, storedOrder: storedOrder}
	}

	balanceOf := func(t *testing.T, s settlement, addr []byte) int64 {
		acc, err := s.accCacher.GetExistingUser(addr)
		require.NoError(t, err)
		return acc.GetBalance(kdautils.KLVIdentifier, false)
	}

	requireStuck := func(t *testing.T, s settlement, missing []byte) {
		require.ErrorIs(t, s.err, common.ErrAccNotFound)
		require.Equal(t, transaction.Transaction_LoadAccountError, s.status)
		require.False(t, s.storedOrder.IsClaimed, "the failed claim must leave the order unsettled")
		_, err := s.accCacher.GetExistingUser(missing)
		require.ErrorIs(t, err, common.ErrAccNotFound, "the legacy path must not create the receiver")
		require.Zero(t, balanceOf(t, s, seller))
	}

	requireSettled := func(t *testing.T, s settlement, paid []byte) {
		require.NoError(t, s.err)
		require.Equal(t, transaction.Transaction_Ok, s.status)
		require.True(t, s.storedOrder.IsClaimed)
		require.Equal(t, int64(100000), balanceOf(t, s, paid), "10%% of the bid must reach the royalty receiver")
		require.Equal(t, int64(900000), balanceOf(t, s, seller), "the seller keeps the rest of the bid")
	}

	t.Run("ForkInactive_ClaimFailsAndOrderStaysStuck", func(t *testing.T) {
		requireStuck(t, settleViaClaim(t, false, receiver), receiver)
	})

	t.Run("ForkActive_ClaimSettlesAndCreditsReceiver", func(t *testing.T) {
		requireSettled(t, settleViaClaim(t, true, receiver), receiver)
	})

	t.Run("ForkInactive_SmartContractReceiverFails", func(t *testing.T) {
		requireStuck(t, settleViaClaim(t, false, scReceiver), scReceiver)
	})

	t.Run("ForkActive_SmartContractReceiverIsCredited", func(t *testing.T) {
		requireSettled(t, settleViaClaim(t, true, scReceiver), scReceiver)
	})
}
