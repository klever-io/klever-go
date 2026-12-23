package indexer

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/elastic/go-elasticsearch/v8"
	"github.com/elastic/go-elasticsearch/v8/esapi"
	"github.com/klever-io/klever-go/common"
	"github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/core/kapp"
	"github.com/klever-io/klever-go/core/kapp/validators"
	nodeData "github.com/klever-io/klever-go/data"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/state/factory"
	"github.com/klever-io/klever-go/data/trie"
	"github.com/klever-io/klever-go/indexer/data"
	imock "github.com/klever-io/klever-go/indexer/mock"
	"github.com/klever-io/klever-go/indexer/workItems"
	"github.com/klever-io/klever-go/kapps"
	"github.com/stretchr/testify/require"
)

func newTestAccountsDB(t *testing.T, accountFactory state.AccountFactory) (*state.AccountsDB, nodeData.Trie) {
	t.Helper()

	evictionWaitingList, err := mock.NewEvictionWaitingList(100, mock.NewMemDbMock(), &mock.ProtobufMarshalizerMock{})
	require.NoError(t, err)
	storageManager, err := trie.NewTrieStorageManager(mock.NewMemDbMock(), &mock.MarshalizerMock{}, &mock.HasherMock{},
		config.DBConfig{FilePath: t.TempDir()}, evictionWaitingList,
		config.TrieStorageManagerConfig{PruningBufferLen: 1000, SnapshotsBufferLen: 10, MaxSnapshots: 2})
	require.NoError(t, err)
	tr, err := trie.NewTrie(storageManager, &mock.MarshalizerMock{}, &mock.HasherMock{}, 5)
	require.NoError(t, err)
	adb, err := state.NewAccountsDB(tr, &mock.HasherMock{}, &mock.MarshalizerMock{}, accountFactory, core.Normal)
	require.NoError(t, err)

	return adb, tr
}

// rewardsState is the state PrepareAccountsRewards reads from, on real tries.
type rewardsState struct {
	accounts *state.AccountsDB
	kapps    *state.AccountsDB

	accountsTrie nodeData.Trie
	accountsRoot []byte
	kappsRoot    []byte
}

func newRewardsState(t *testing.T) *rewardsState {
	accounts, accountsTrie := newTestAccountsDB(t, factory.NewAccountCreator())
	kappAccounts, _ := newTestAccountsDB(t, factory.NewKAppAccountCreator())

	return &rewardsState{accounts: accounts, kapps: kappAccounts, accountsTrie: accountsTrie}
}

func (rs *rewardsState) commit(t *testing.T, allowances map[string]int64, pending map[string]uint64) {
	t.Helper()

	for address, allowance := range allowances {
		account, err := rs.accounts.LoadAccount([]byte(address))
		require.NoError(t, err)
		require.NoError(t, account.(state.UserAccountHandler).AddToAllowance(allowance))
		require.NoError(t, rs.accounts.SaveAccount(account))
	}
	validatorsKApp, err := rs.kapps.LoadAccount(kapps.ValidatorsKAppAddress)
	require.NoError(t, err)
	for address, amount := range pending {
		key := append([]byte(validators.PENDING_REWARDS+kapps.Sp), address...)
		value := binary.BigEndian.AppendUint64(nil, amount)
		require.NoError(t, validatorsKApp.(state.KAppAccountHandler).SetStorage(key, value))
	}
	require.NoError(t, rs.kapps.SaveAccount(validatorsKApp))

	rs.accountsRoot = commitAndPrune(t, rs.accounts, rs.accountsRoot)
	rs.kappsRoot = commitAndPrune(t, rs.kapps, rs.kappsRoot)
}

// commitAndPrune commits and prunes the previous root, as the next block does with pruning enabled.
func commitAndPrune(t *testing.T, adb *state.AccountsDB, oldRoot []byte) []byte {
	t.Helper()

	newRoot, err := adb.Commit()
	require.NoError(t, err)
	adb.CancelPrune(bytes.Clone(newRoot), nodeData.NewRoot)
	if len(oldRoot) > 0 && !bytes.Equal(oldRoot, newRoot) {
		adb.PruneTrie(bytes.Clone(oldRoot), nodeData.OldRoot)
	}

	return newRoot
}

func (rs *rewardsState) processor(dbWriter DatabaseClientHandler) *elasticProcessor {
	args := createMockElasticProcessorArgs()
	args.AccountsDB = rs.accounts
	args.KappsDB = rs.kapps

	return newTestElasticSearchDatabase(dbWriter, args)
}

func TestElasticProcessor_PrepareAccountsRewards(t *testing.T) {
	t.Parallel()

	t.Run("reads the state of the block it was prepared in", func(t *testing.T) {
		rs := newRewardsState(t)
		rs.commit(t, map[string]int64{"known": 50, "nothing pending": 3}, map[string]uint64{"known": 100, "no account": 7})

		read, err := rs.processor(&imock.DatabaseWriterStub{}).PrepareAccountsRewards()
		require.NoError(t, err)
		rs.commit(t, map[string]int64{"known": 1000}, map[string]uint64{"known": 2000, "later": 1})

		rewards, err := read()
		require.NoError(t, err)
		require.ElementsMatch(t, []data.AccountRewards{
			{Address: "known", Allowance: 50, PendingRewards: 100},
			{Address: "no account", Allowance: 0, PendingRewards: 7},
		}, rewards)
	})

	t.Run("an unreadable account does not drop the others", func(t *testing.T) {
		rs := newRewardsState(t)
		require.NoError(t, rs.accountsTrie.Update([]byte("broken"), []byte("not an account")))
		rs.commit(t, map[string]int64{"known": 50}, map[string]uint64{"known": 100, "broken": 9})

		read, err := rs.processor(&imock.DatabaseWriterStub{}).PrepareAccountsRewards()
		require.NoError(t, err)
		rewards, err := read()
		require.ErrorContains(t, err, "1 of 2 accounts not read")
		require.Equal(t, []data.AccountRewards{{Address: "known", Allowance: 50, PendingRewards: 100}}, rewards)
	})

	t.Run("a validators kapp that cannot be read is an error", func(t *testing.T) {
		rs := newRewardsState(t)
		rs.commit(t, map[string]int64{"known": 50}, nil)
		ep := rs.processor(&imock.DatabaseWriterStub{})
		ep.kappsDB = rs.accounts // a committed state without the validators kapp

		read, err := ep.PrepareAccountsRewards()
		require.NoError(t, err)
		rewards, err := read()
		require.ErrorIs(t, err, common.ErrAccNotFound)
		require.Empty(t, rewards)
	})

	t.Run("an address that cannot be encoded is left out", func(t *testing.T) {
		rs := newRewardsState(t)
		rs.commit(t, map[string]int64{"known": 50}, map[string]uint64{"known": 100, "bad": 9})
		ep := rs.processor(&imock.DatabaseWriterStub{})
		ep.addressPubkeyConverter = &mock.PubkeyConverterStub{EncodeCalled: func(address []byte) string {
			if string(address) == "bad" {
				return ""
			}
			return string(address)
		}}

		read, err := ep.PrepareAccountsRewards()
		require.NoError(t, err)
		rewards, err := read()
		require.ErrorIs(t, err, common.ErrInvalidAddressLength)
		require.Equal(t, []data.AccountRewards{{Address: "known", Allowance: 50, PendingRewards: 100}}, rewards)
	})

	t.Run("the state is kept until the read, then pruned", func(t *testing.T) {
		rs := newRewardsState(t)
		rs.commit(t, map[string]int64{"known": 50, "other": 1}, map[string]uint64{"known": 100, "other": 1})
		accountsRoot, kappsRoot := rs.accountsRoot, rs.kappsRoot
		read, err := rs.processor(&imock.DatabaseWriterStub{}).PrepareAccountsRewards()
		require.NoError(t, err)

		change := func() {
			rs.commit(t, map[string]int64{"known": 1, "other": 1}, map[string]uint64{"known": 200, "other": 2})
		}
		change()
		require.True(t, rs.accounts.IsRootHashAvailable(accountsRoot))
		require.True(t, rs.kapps.IsRootHashAvailable(kappsRoot))

		_, err = read()
		require.NoError(t, err)
		rs.commit(t, map[string]int64{"known": 1}, map[string]uint64{"known": 300})
		require.False(t, rs.accounts.IsRootHashAvailable(accountsRoot), "the accounts must be released")
		require.False(t, rs.kapps.IsRootHashAvailable(kappsRoot), "the kapps must be released")
	})

	t.Run("a state that is not committed is an error and leaves nothing pinned", func(t *testing.T) {
		rs := newRewardsState(t)
		ep := rs.processor(&imock.DatabaseWriterStub{})
		requireNotPrepared := func() {
			read, err := ep.PrepareAccountsRewards()
			require.ErrorIs(t, err, state.ErrStateRootUnavailable)
			require.Nil(t, read)
		}
		requireNotPrepared()

		addAllowance := func() {
			account, err := rs.accounts.LoadAccount([]byte("known"))
			require.NoError(t, err)
			require.NoError(t, account.(state.UserAccountHandler).AddToAllowance(1))
			require.NoError(t, rs.accounts.SaveAccount(account))
			rs.accountsRoot = commitAndPrune(t, rs.accounts, rs.accountsRoot)
		}
		addAllowance()
		accountsRoot := rs.accountsRoot
		requireNotPrepared() // only the kapps are missing
		addAllowance()
		require.False(t, rs.accounts.IsRootHashAvailable(accountsRoot), "the accounts must be released")
	})

	t.Run("disabled index reads and writes nothing", func(t *testing.T) {
		ep := newRewardsState(t).processor(&imock.DatabaseWriterStub{DoBulkRequestCalled: func(*bytes.Buffer, string) error {
			require.Fail(t, "must not write")
			return nil
		}})
		ep.enabledIndexes = map[string]struct{}{}

		read, err := ep.PrepareAccountsRewards()
		require.NoError(t, err)
		require.Nil(t, read)
		require.NoError(t, ep.SaveAccountsRewards([]data.AccountRewards{{Address: "known"}}))
	})
}

func TestElasticProcessor_SaveAccountsRewards(t *testing.T) {
	t.Parallel()

	var sent bytes.Buffer
	ep := newRewardsState(t).processor(&imock.DatabaseWriterStub{DoBulkRequestCalled: func(buff *bytes.Buffer, index string) error {
		require.Equal(t, accountsIndex, index)
		sent.Write(buff.Bytes())
		return nil
	}})

	require.NoError(t, ep.SaveAccountsRewards([]data.AccountRewards{{Address: "klv1a", Allowance: 50, PendingRewards: 100}}))

	lines := splitNDJSON(sent.Bytes())
	require.Len(t, lines, 2)
	require.JSONEq(t, `{"update":{"_index":"accounts","_id":"klv1a"}}`, string(lines[0]))
	require.JSONEq(t, `{
		"doc":{"allowance":50,"pendingRewards":100},
		"upsert":{"address":"klv1a","allowance":50,"pendingRewards":100}
	}`, string(lines[1]))
}

func TestDataIndexer_SaveEpochInfoRefreshesRewards(t *testing.T) {
	errRead := errors.New("read failed")
	errWrite := errors.New("write failed")
	reward := []data.AccountRewards{{Address: "klv1a", Allowance: 50, PendingRewards: 100}}

	tests := []struct {
		name       string
		errPrepare error
		rewards    []data.AccountRewards
		errRead    error
		saved      []string
	}{
		{name: "epoch then rewards", rewards: reward, saved: []string{"epoch", "rewards"}},
		{name: "partial read writes what was read", rewards: reward, errRead: errRead, saved: []string{"epoch", "rewards"}},
		{name: "failed read is not retried", errRead: errRead, saved: []string{"epoch"}},
		{name: "failed prepare keeps the epoch document", errPrepare: errRead, saved: []string{"epoch"}},
		{name: "nothing pending", saved: []string{"epoch"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var queued []workItems.WorkItemHandler
			var saved []string
			prepared, reads := false, 0
			failWrite := true

			arguments := NewDataIndexerArguments()
			arguments.ElasticProcessor = &imock.ElasticProcessorStub{
				PrepareAccountsRewardsCalled: func() (func() ([]data.AccountRewards, error), error) {
					prepared = true
					if tt.errPrepare != nil {
						return nil, tt.errPrepare
					}
					return func() ([]data.AccountRewards, error) {
						reads++
						return tt.rewards, tt.errRead
					}, nil
				},
				SaveEpochInfoCalled: func(uint32, []kapp.ValidatorAccountInfoHandler) error {
					saved = append(saved, "epoch")
					return nil
				},
				SaveAccountsRewardsCalled: func(rewards []data.AccountRewards) error {
					require.Equal(t, tt.rewards, rewards)
					if failWrite {
						failWrite = false
						return errWrite
					}
					saved = append(saved, "rewards")
					return nil
				},
			}
			arguments.DataDispatcher = &imock.DispatcherMock{
				AddCalled: func(item workItems.WorkItemHandler) { queued = append(queued, item) },
			}
			di, err := NewDataIndexer(arguments)
			require.NoError(t, err)

			di.SaveEpochInfo(7, nil)
			require.True(t, prepared, "the state must be pinned on the commit goroutine")
			require.Zero(t, reads, "the read must be left to the worker")
			require.Empty(t, saved)

			for _, item := range queued {
				err = item.Save()
				if err != nil { // the dispatcher tries again
					require.ErrorIs(t, err, errWrite)
					err = item.Save()
				}
				require.NoError(t, err)
			}
			require.Equal(t, tt.saved, saved)
			require.LessOrEqual(t, reads, 1)
		})
	}
}

// Run with INDEXER_TEST_ES_URL pointing at a disposable Elasticsearch instance.
// The test creates and deletes its own uniquely named index.
func TestAccountsRewardsIntegration(t *testing.T) {
	endpoint := os.Getenv("INDEXER_TEST_ES_URL")
	if endpoint == "" {
		t.Skip("set INDEXER_TEST_ES_URL to run against Elasticsearch")
	}

	client, err := NewElasticClient(elasticsearch.Config{Addresses: []string{endpoint}})
	require.NoError(t, err)
	index := fmt.Sprintf("accounts-test-%d", time.Now().UnixNano())
	check := func(res *esapi.Response, err error) {
		t.Helper()
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		require.False(t, res.IsError(), res.String())
	}
	check(client.es.Indices.Create(index))
	t.Cleanup(func() { check(client.es.Indices.Delete([]string{index})) })

	put := func(address, document string) {
		t.Helper()
		check(client.es.Index(index, strings.NewReader(document), client.es.Index.WithDocumentID(address)))
	}
	send := func(fill func(buffSlice *data.BufferSlice) error) {
		t.Helper()
		buffSlice := data.NewBufferSlice(data.DefaultMaxBulkSize)
		require.NoError(t, fill(buffSlice))
		for _, buff := range buffSlice.Buffers() {
			require.NoError(t, client.DoBulkRequest(t.Context(), buff, index))
		}
	}
	refresh := func(rewards ...data.AccountRewards) {
		t.Helper()
		send(func(buffSlice *data.BufferSlice) error { return serializeAccountsRewards(rewards, buffSlice, index) })
	}
	requireDocument := func(address, want string) {
		t.Helper()
		res, err := client.es.GetSource(index, address)
		require.NoError(t, err)
		defer func() { _ = res.Body.Close() }()
		require.False(t, res.IsError(), res.String())
		var document json.RawMessage
		require.NoError(t, json.NewDecoder(res.Body).Decode(&document))
		require.JSONEq(t, want, string(document))
	}

	// written before pendingRewards existed, with the pending rewards in the allowance
	put("old", `{"address":"old","nonce":4,"name":"x","balance":9,"allowance":70,"timestamp":1000}`)

	refresh(
		data.AccountRewards{Address: "old", Allowance: 50, PendingRewards: 100},
		data.AccountRewards{Address: "absent", PendingRewards: 7},
	)
	requireDocument("old", `{"address":"old","nonce":4,"name":"x","balance":9,"allowance":50,"pendingRewards":100,"timestamp":1000}`)
	requireDocument("absent", `{"address":"absent","allowance":0,"pendingRewards":7}`)

	// both accounts claim: the block writes the whole documents
	send(func(buffSlice *data.BufferSlice) error {
		return serializedDataForUpdateAccounts(map[string]*data.AccountInfo{
			"old":    {Nonce: 5, Name: "x", Balance: 159, UpdatedAt: 2000},
			"absent": {Nonce: 1, Balance: 7, UpdatedAt: 2000, CodeHash: "c0de", CodeMetadata: "0500"},
		}, buffSlice, index)
	})
	claimed := `{"address":"%s","nonce":%d,"name":"%s","rootHash":"","balance":%d,"frozenBalance":0,"unfrozenBalance":0,` +
		`"allowance":0,"pendingRewards":0,"permissions":[],"timestamp":%d,"updatedAt":2000%s}`
	requireDocument("old", fmt.Sprintf(claimed, "old", 5, "x", 159, 1000, ""))
	requireDocument("absent", fmt.Sprintf(claimed, "absent", 1, "", 7, 2000, `,"codeHash":"c0de","codeMetadata":"0500"`))
}
