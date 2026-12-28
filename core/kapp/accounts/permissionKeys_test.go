package accounts

import (
	"bytes"
	"crypto/mldsa"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"testing"

	commonMock "github.com/klever-io/klever-go/common/mock"
	"github.com/klever-io/klever-go/config"
	"github.com/klever-io/klever-go/core"
	"github.com/klever-io/klever-go/crypto/signing/keyid"
	"github.com/klever-io/klever-go/crypto/signing/mldsa44"
	"github.com/klever-io/klever-go/data/state"
	"github.com/klever-io/klever-go/data/transaction"
	integrationMock "github.com/klever-io/klever-go/integrationTest/mock"
	"github.com/klever-io/klever-go/kapps"
	"github.com/klever-io/klever-go/tools/marshal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var pqOwnerAddress = bytes.Repeat([]byte{0x0a}, 32)

var errSaveFailed = errors.New("save failed")

// pqKey is an ML-DSA-44 key made from a seed, with its key id and proof of possession
type pqKey struct {
	publicKey []byte
	id        []byte
	proof     []byte
}

func newPQKey(t *testing.T, seedByte byte) pqKey {
	t.Helper()
	private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), bytes.Repeat([]byte{seedByte}, 32))
	require.NoError(t, err)
	public := private.PublicKey().Bytes()
	id, err := keyid.KeyID(keyid.MLDSA44, public)
	require.NoError(t, err)
	message, err := keyid.PossessionMessage(id)
	require.NoError(t, err)
	proof, err := private.SignDeterministic(message, &mldsa.Options{Context: mldsa44.ProofContext})
	require.NoError(t, err)
	return pqKey{publicKey: public, id: id, proof: proof}
}

// proofRefusedText is the receipt for any proof of possession that doesn't verify
const proofRefusedText = "invalid signer proof of possession: it does not verify for algorithm 1"

// signPossessionWithTxContext signs the key's possession message under the transaction context,
// which registration must refuse
func signPossessionWithTxContext(t *testing.T, seedByte byte, id []byte) []byte {
	t.Helper()
	private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), bytes.Repeat([]byte{seedByte}, 32))
	require.NoError(t, err)
	message, err := keyid.PossessionMessage(id)
	require.NoError(t, err)
	proof, err := private.SignDeterministic(message, &mldsa.Options{Context: mldsa44.Context})
	require.NoError(t, err)
	return proof
}

// withProof lists the key with its bytes and proof, as an update that adds it does
func (k pqKey) withProof(weight int64) *transaction.AccKey {
	return &transaction.AccKey{
		Address: k.id, Weight: weight, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44,
		PublicKey: k.publicKey, Proof: k.proof,
	}
}

// byID lists the key by its id alone, as an update does once the account stores it
func (k pqKey) byID(weight int64) *transaction.AccKey {
	return &transaction.AccKey{Address: k.id, Weight: weight, Algorithm: transaction.SignatureAlgorithm_SigMLDSA44}
}

func ed25519Signer(b byte) *transaction.AccKey {
	return &transaction.AccKey{Address: bytes.Repeat([]byte{b}, 32), Weight: 1}
}

func ownerPermission(threshold int64, signers ...*transaction.AccKey) *transaction.AccPermission {
	return &transaction.AccPermission{Type: transaction.AccPermission_Owner, Threshold: threshold, Signers: signers}
}

func userPermission(signers ...*transaction.AccKey) *transaction.AccPermission {
	return &transaction.AccPermission{Type: transaction.AccPermission_User, Threshold: 1, Signers: signers}
}

// pqAccount is an account whose permissions and data trie live in memory
type pqAccount struct {
	permissions   []*state.Permission
	storage       map[string][]byte
	setPermsCalls int
	stub          *commonMock.UserAccountHandlerStub
}

func newPQAccount() *pqAccount {
	acc := &pqAccount{storage: make(map[string][]byte)}
	acc.stub = &commonMock.UserAccountHandlerStub{
		AddressBytesCalled:   func() []byte { return pqOwnerAddress },
		GetPermissionsCalled: func() []*state.Permission { return acc.permissions },
		SetPermissionsCalled: func(p []*state.Permission) {
			acc.setPermsCalls++
			acc.permissions = p
		},
		SaveKeyValueCalled: func(key, value []byte) error {
			if len(value) == 0 {
				delete(acc.storage, string(key))
				return nil
			}
			acc.storage[string(key)] = value
			return nil
		},
		RetrieveValueCalled: func(key []byte) ([]byte, error) { return acc.storage[string(key)], nil },
	}
	return acc
}

func (acc *pqAccount) storedKey(id []byte) []byte {
	return acc.storage[string(kapps.PermissionKeyStorageKey(id))]
}

func newPQAccountsKapp(t *testing.T, acc *pqAccount, pqFork bool) *accountsKapp {
	t.Helper()
	accKapp := setupAccountsKapp(t, config.EnableEpochs{})
	accKapp.forkController = &integrationMock.ForkControllerStub{
		PQSignaturesV1Called:    func() bool { return pqFork },
		FixAuditChangesV3Called: func() bool { return true },
	}
	_ = accKapp.SetAccountsCacher(&commonMock.AccountsCacherStub{
		GetExistingUserCalled: func([]byte) (state.UserAccountHandler, error) { return acc.stub, nil },
		UpdateUserCalled:      func(state.AccountHandler) error { return nil },
	})
	_ = accKapp.SetKAppController(setupKappController(nil))
	return accKapp
}

func update(permissions ...*transaction.AccPermission) *transaction.UpdateAccountPermissionContract {
	return &transaction.UpdateAccountPermissionContract{Permissions: permissions}
}

func (acc *pqAccount) signer(permission, index int) *state.Key {
	return acc.permissions[permission].Signers[index]
}

func TestUpdatePermission_BeforePQSignaturesV1_IgnoresTheNewSignerFields(t *testing.T) {
	t.Parallel()

	key, other := newPQKey(t, 1), newPQKey(t, 2)
	badProof := key.withProof(1)
	badProof.Proof = other.proof
	shortKey := key.withProof(1)
	shortKey.PublicKey = key.publicKey[:len(key.publicKey)-1]
	notEnabled := key.withProof(1)
	notEnabled.Algorithm = transaction.SignatureAlgorithm_SigMLDSA65
	negative := key.byID(1)
	negative.Algorithm = -1

	cases := map[string][]*transaction.AccPermission{
		"a valid key":          {ownerPermission(2, ed25519Signer(0x0a), key.withProof(1))},
		"a key without bytes":  {ownerPermission(2, ed25519Signer(0x0a), key.byID(1))},
		"another key's proof":  {ownerPermission(2, ed25519Signer(0x0a), badProof)},
		"a short public key":   {ownerPermission(2, ed25519Signer(0x0a), shortKey)},
		"ML-DSA-65":            {ownerPermission(2, ed25519Signer(0x0a), notEnabled)},
		"a negative algorithm": {ownerPermission(2, ed25519Signer(0x0a), negative)},
		"bytes twice":          {ownerPermission(2, ed25519Signer(0x0a), key.withProof(1)), userPermission(key.withProof(1))},
		"over the cap":         overCapPermissions(t),
	}
	for name, permissions := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			acc := newPQAccount()
			code, err := newPQAccountsKapp(t, acc, false).UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(permissions...))
			require.NoError(t, err)
			require.Equal(t, transaction.Transaction_Ok, code)

			for i, p := range permissions {
				for j, signer := range p.Signers {
					assert.Equal(t, &state.Key{Address: signer.Address, Weight: signer.Weight}, acc.signer(i, j), "as v1.7 stores it")
				}
			}
			assert.Empty(t, acc.storage)
		})
	}
}

// overCapPermissions lists one ML-DSA-44 key more than core.MaxStoredPermissionKeyBytes holds,
// each without its proof
func overCapPermissions(t *testing.T) []*transaction.AccPermission {
	t.Helper()
	keys := make([]*transaction.AccKey, 0)
	for i := 0; i <= keysThatFit(t); i++ {
		signer := newPQKey(t, byte(i+1)).withProof(1)
		signer.Proof = nil
		keys = append(keys, signer)
	}
	return append(userPermissions(keys), ownerPermission(1, ed25519Signer(0x0a)))
}

// userPermissions spreads signers over as few user permissions as the signer limit allows
func userPermissions(signers []*transaction.AccKey) []*transaction.AccPermission {
	permissions := make([]*transaction.AccPermission, 0)
	for len(signers) > 0 {
		n := min(len(signers), core.MaxPermissionSigners)
		permissions = append(permissions, userPermission(signers[:n]...))
		signers = signers[n:]
	}
	return permissions
}

func keysThatFit(t *testing.T) int {
	t.Helper()
	perKey, ok := keyid.MLDSA44.PublicKeySize()
	require.True(t, ok)
	fits := core.MaxStoredPermissionKeyBytes / perKey
	require.Equal(t, 24, fits)
	return fits
}

func TestUpdatePermission_RegistersAnMLDSA44Key(t *testing.T) {
	t.Parallel()

	key := newPQKey(t, 1)
	acc := newPQAccount()
	code, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1))))
	require.NoError(t, err)
	require.Equal(t, transaction.Transaction_Ok, code)

	stored := acc.signer(0, 1)
	assert.Equal(t, key.id, stored.Address)
	assert.Equal(t, uint32(keyid.MLDSA44), stored.Algorithm)
	assert.Empty(t, stored.PublicKey, "the leaf keeps the key id only")
	assert.Equal(t, uint32(0), acc.signer(0, 0).Algorithm)
	assert.Equal(t, key.publicKey, acc.storedKey(key.id))
	assert.Len(t, acc.storage, 1)
}

// The shared AccKey rows are what wallets build registrations from, so the chain must accept them
func TestUpdatePermission_AcceptsTheSharedAccKeyVectors(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile("../../../crypto/signing/keyid/testdata/envelope_vectors.json")
	require.NoError(t, err)
	var vectors struct {
		AccKeys []struct{ Name, Encoded string }
	}
	require.NoError(t, json.Unmarshal(data, &vectors))

	registered := 0
	for _, row := range vectors.AccKeys {
		encoded, err := hex.DecodeString(row.Encoded)
		require.NoError(t, err, row.Name)
		signer := &transaction.AccKey{}
		require.NoError(t, (&marshal.ProtoMarshalizer{}).Unmarshal(signer, encoded), row.Name)

		acc := newPQAccount()
		code, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
			update(ownerPermission(1, signer)))
		require.NoError(t, err, row.Name)
		require.Equal(t, transaction.Transaction_Ok, code, row.Name)

		assert.Equal(t, signer.GetAddress(), acc.signer(0, 0).Address, row.Name)
		if signerAlgorithm(signer) == keyid.Ed25519 {
			assert.Empty(t, acc.storage, row.Name)
			continue
		}
		assert.Equal(t, signer.GetPublicKey(), acc.storedKey(signer.GetAddress()), row.Name)
		registered++
	}
	assert.Equal(t, 1, registered, "the file has one row that registers a post-quantum key")
}

func TestUpdatePermission_RefusesBadNewKeys(t *testing.T) {
	t.Parallel()

	key, other := newPQKey(t, 1), newPQKey(t, 2)
	noProof := key.withProof(1)
	noProof.Proof = nil
	otherProof := key.withProof(1)
	otherProof.Proof = other.proof
	shortKey := key.withProof(1)
	shortKey.PublicKey = key.publicKey[:len(key.publicKey)-1]
	wrongID := key.withProof(1)
	wrongID.Address = other.id
	noKey := key.byID(1)
	notEnabled := key.withProof(1)
	notEnabled.Algorithm = transaction.SignatureAlgorithm_SigMLDSA65
	unknown := key.withProof(1)
	unknown.Algorithm = 99
	negative := key.withProof(1)
	negative.Algorithm = -1
	edWithKey := ed25519Signer(0x0b)
	edWithKey.PublicKey = bytes.Repeat([]byte{0x0b}, 32)
	edWithProof := ed25519Signer(0x0b)
	edWithProof.Proof = key.proof
	txContextProof := key.withProof(1)
	txContextProof.Proof = signPossessionWithTxContext(t, 1, key.id)

	// text pins receipts that name an algorithm or a size: they are consensus output, so they
	// never take their wording from the keyid package
	cases := map[string]struct {
		signer *transaction.AccKey
		want   error
		text   string
	}{
		"no proof":                   {noProof, ErrInvalidSignerProof, proofRefusedText},
		"another key's proof":        {otherProof, ErrInvalidSignerProof, proofRefusedText},
		"proof under the tx context": {txContextProof, ErrInvalidSignerProof, proofRefusedText},
		"public key one byte short":  {shortKey, ErrInvalidSignerPublicKey, "invalid signer public key: 1311 bytes, want 1312"},
		"address not the key id":     {wrongID, ErrInvalidSignerPublicKey, ""},
		"new key without its bytes":  {noKey, ErrInvalidSignerPublicKey, ""},
		"ML-DSA-65 not enabled":      {notEnabled, ErrSignerAlgorithmNotEnabled, "signer algorithm not enabled: algorithm 2"},
		"unknown algorithm":          {unknown, ErrSignerAlgorithmNotEnabled, "signer algorithm not enabled: algorithm 99"},
		"negative algorithm":         {negative, ErrSignerAlgorithmNotEnabled, "signer algorithm not enabled: algorithm 4294967295"},
		"ed25519 with a public key":  {edWithKey, ErrUnexpectedSignerKeyBytes, ""},
		"ed25519 with a proof":       {edWithProof, ErrUnexpectedSignerKeyBytes, ""},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			acc := newPQAccount()
			code, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
				update(ownerPermission(1, ed25519Signer(0x0a), c.signer)))
			assert.ErrorIs(t, err, c.want)
			if c.text != "" {
				assert.EqualError(t, err, c.text)
			}
			assert.Equal(t, transaction.Transaction_ParameterInvalid, code)
			assert.Zero(t, acc.setPermsCalls, "permissions unchanged")
			assert.Empty(t, acc.storage, "nothing written")
		})
	}
}

func TestUpdatePermission_AStoredKeyIsNamedByID(t *testing.T) {
	t.Parallel()

	key := newPQKey(t, 1)
	acc := newPQAccount()
	accKapp := newPQAccountsKapp(t, acc, true)
	_, err := accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1))))
	require.NoError(t, err)

	// a weight change names the stored key by id
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(3, ed25519Signer(0x0a), key.byID(2))))
	require.NoError(t, err)
	assert.Equal(t, int64(2), acc.signer(0, 1).Weight)
	assert.Equal(t, key.publicKey, acc.storedKey(key.id))
}

func TestUpdatePermission_AStoredKeyMayBeResent(t *testing.T) {
	t.Parallel()

	key, other := newPQKey(t, 1), newPQKey(t, 2)
	acc := newPQAccount()
	accKapp := newPQAccountsKapp(t, acc, true)
	_, err := accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1))))
	require.NoError(t, err)

	writes := 0
	save := acc.stub.SaveKeyValueCalled
	acc.stub.SaveKeyValueCalled = func(k, v []byte) error {
		writes++
		return save(k, v)
	}

	// resent bytes that check out are accepted and not written again
	code, err := accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(3, ed25519Signer(0x0a), key.withProof(2))))
	require.NoError(t, err)
	require.Equal(t, transaction.Transaction_Ok, code)
	assert.Equal(t, int64(2), acc.signer(0, 1).Weight)
	assert.Zero(t, writes)

	// resent bytes are checked like new ones
	badProof := key.withProof(1)
	badProof.Proof = other.proof
	before := acc.permissions
	code, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), badProof)))
	assert.ErrorIs(t, err, ErrInvalidSignerProof)
	assert.Equal(t, transaction.Transaction_ParameterInvalid, code)
	assert.Equal(t, before, acc.permissions)

	// the bytes must be the stored key's: another key signing for this id is refused
	message, err := keyid.PossessionMessage(key.id)
	require.NoError(t, err)
	private, err := mldsa.NewPrivateKey(mldsa.MLDSA44(), bytes.Repeat([]byte{2}, 32))
	require.NoError(t, err)
	foreign := key.withProof(1)
	foreign.PublicKey = other.publicKey
	foreign.Proof, err = private.SignDeterministic(message, &mldsa.Options{Context: mldsa44.ProofContext})
	require.NoError(t, err)
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), foreign)))
	assert.EqualError(t, err, "invalid signer public key: the address is not the key id of the public key")

	// and a stored key carries its bytes on one listing at most, like a new one
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1)), userPermission(key.withProof(1))))
	assert.EqualError(t, err, "unexpected signer public key or proof: a key's bytes appear once per update")

	assert.Equal(t, before, acc.permissions)
	assert.Zero(t, writes)
}

func TestUpdatePermission_AStoredKeyKeepsItsAlgorithm(t *testing.T) {
	t.Parallel()

	key := newPQKey(t, 1)
	acc := newPQAccount()
	accKapp := newPQAccountsKapp(t, acc, true)
	_, err := accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1))))
	require.NoError(t, err)
	before, setPerms := acc.permissions, acc.setPermsCalls

	// listed as ed25519, the key id would become an address field 2 signs for
	asEd25519 := &transaction.AccKey{Address: key.id, Weight: 1}
	code, err := accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), asEd25519)))
	assert.ErrorIs(t, err, ErrSignerAlgorithmMismatch)
	assert.Equal(t, transaction.Transaction_ParameterInvalid, code)

	// an algorithm not enabled is refused before the stored algorithm is compared
	asMLDSA65 := key.byID(1)
	asMLDSA65.Algorithm = transaction.SignatureAlgorithm_SigMLDSA65
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), asMLDSA65)))
	assert.ErrorIs(t, err, ErrSignerAlgorithmNotEnabled)

	assert.Equal(t, setPerms, acc.setPermsCalls, "permissions unchanged")
	assert.Equal(t, before, acc.permissions)
	assert.Equal(t, key.publicKey, acc.storedKey(key.id))
}

func TestUpdatePermission_AKeyInTwoPermissionsCarriesItsBytesOnce(t *testing.T) {
	t.Parallel()

	key := newPQKey(t, 1)

	acc := newPQAccount()
	_, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1)), userPermission(key.byID(1))))
	require.NoError(t, err)
	assert.Len(t, acc.storage, 1)

	// the bytes may sit on any one listing of the key
	acc = newPQAccount()
	_, err = newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.byID(1)), userPermission(key.withProof(1))))
	require.NoError(t, err)
	assert.Equal(t, key.publicKey, acc.storedKey(key.id))

	acc = newPQAccount()
	_, err = newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1)), userPermission(key.withProof(1))))
	assert.ErrorIs(t, err, ErrUnexpectedSignerKeyBytes)
	assert.Zero(t, acc.setPermsCalls)
	assert.Empty(t, acc.storage)

	// one address can't be both an ML-DSA-44 key and an ed25519 signer
	acc = newPQAccount()
	_, err = newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1)), userPermission(&transaction.AccKey{Address: key.id, Weight: 1})))
	assert.ErrorIs(t, err, ErrSignerAlgorithmMismatch)
	assert.Zero(t, acc.setPermsCalls)
	assert.Empty(t, acc.storage)
}

func TestUpdatePermission_OneAddressIsOneSignerWhateverItsAlgorithm(t *testing.T) {
	t.Parallel()

	key := newPQKey(t, 1)
	asEd25519 := &transaction.AccKey{Address: key.id, Weight: 1}
	cases := map[string]struct {
		permissions []*transaction.AccPermission
		want        string
	}{
		"ML-DSA-44 first": {
			[]*transaction.AccPermission{ownerPermission(2, ed25519Signer(0x0a), key.withProof(1)), userPermission(asEd25519)},
			"signer listed under two algorithms: algorithm 1 and algorithm 0",
		},
		"ed25519 first": {
			[]*transaction.AccPermission{ownerPermission(2, ed25519Signer(0x0a), asEd25519), userPermission(key.withProof(1))},
			"signer listed under two algorithms: algorithm 0 and algorithm 1",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			acc := newPQAccount()
			code, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(c.permissions...))
			assert.EqualError(t, err, c.want)
			assert.Equal(t, transaction.Transaction_ParameterInvalid, code)
			assert.Zero(t, acc.setPermsCalls)
			assert.Empty(t, acc.storage)
		})
	}
}

func TestUpdatePermission_NamesTheFirstNewKeyWithoutBytes(t *testing.T) {
	t.Parallel()

	first, second := newPQKey(t, 1), newPQKey(t, 2)
	for range 10 { // receipts carry the text: it must not depend on map order
		acc := newPQAccount()
		_, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
			update(ownerPermission(3, ed25519Signer(0x0a), second.byID(1), first.byID(1))))
		require.EqualError(t, err, fmt.Sprintf("invalid signer public key: new key %x carries no public key", second.id))
	}
}

func TestUpdatePermission_DroppedKeysLeaveTheDataTrie(t *testing.T) {
	t.Parallel()

	key, kept := newPQKey(t, 1), newPQKey(t, 2)
	acc := newPQAccount()
	accKapp := newPQAccountsKapp(t, acc, true)
	_, err := accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1)), userPermission(kept.withProof(1))))
	require.NoError(t, err)
	require.Len(t, acc.storage, 2)

	// an ed25519-only owner, as a KVM update builds it, drops the key from the owner
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(1, ed25519Signer(0x0a)), userPermission(kept.byID(1))))
	require.NoError(t, err)
	assert.Nil(t, acc.storedKey(key.id))
	assert.Equal(t, kept.publicKey, acc.storedKey(kept.id))

	// adding it back needs its bytes and proof again
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), key.byID(1))))
	assert.ErrorIs(t, err, ErrInvalidSignerPublicKey)
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1))))
	require.NoError(t, err)
	assert.Equal(t, key.publicKey, acc.storedKey(key.id))
	assert.Nil(t, acc.storedKey(kept.id), "the user permission was dropped with it")
}

func TestUpdatePermission_CapsTheStoredKeysBeforeCheckingProofs(t *testing.T) {
	t.Parallel()

	acc := newPQAccount()
	code, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(overCapPermissions(t)...))
	assert.ErrorIs(t, err, ErrPermissionKeysTooLarge, "the cap is checked first, so no proof is verified")
	assert.Equal(t, transaction.Transaction_ParameterInvalid, code)
	assert.Zero(t, acc.setPermsCalls)
	assert.Empty(t, acc.storage)
}

func TestUpdatePermission_StoresKeysUpToTheCapCountingEachOnce(t *testing.T) {
	t.Parallel()

	fits := keysThatFit(t)
	keys := make([]pqKey, fits)
	signers := make([]*transaction.AccKey, 0, fits)
	for i := range keys {
		keys[i] = newPQKey(t, byte(i+1))
		signers = append(signers, keys[i].withProof(1))
	}
	// the owner lists the first key again: it is stored once and counted once
	permissions := append(userPermissions(signers), ownerPermission(1, ed25519Signer(0x0a), keys[0].byID(1)))

	acc := newPQAccount()
	code, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(permissions...))
	require.NoError(t, err)
	require.Equal(t, transaction.Transaction_Ok, code)
	assert.Len(t, acc.storage, fits)
}

func TestUpdatePermission_TheCapCountsTheKeysAlreadyStored(t *testing.T) {
	t.Parallel()

	fits := keysThatFit(t)
	keys := make([]pqKey, fits+1)
	for i := range keys {
		keys[i] = newPQKey(t, byte(i+1))
	}
	register := make([]*transaction.AccKey, 0, fits)
	for _, k := range keys[:fits-1] {
		register = append(register, k.withProof(1))
	}
	acc := newPQAccount()
	accKapp := newPQAccountsKapp(t, acc, true)
	_, err := accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(append(userPermissions(register), ownerPermission(1, ed25519Signer(0x0a)))...))
	require.NoError(t, err)

	// 23 stored and one new fit
	listing := make([]*transaction.AccKey, 0, fits+1)
	for _, k := range keys[:fits-1] {
		listing = append(listing, k.byID(1))
	}
	listing = append(listing, keys[fits-1].withProof(1))
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(append(userPermissions(listing), ownerPermission(1, ed25519Signer(0x0a)))...))
	require.NoError(t, err)
	require.Len(t, acc.storage, fits)

	// 24 stored and one new don't, though only one key is written
	listing[fits-1] = keys[fits-1].byID(1)
	listing = append(listing, keys[fits].withProof(1))
	setPerms := acc.setPermsCalls
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(append(userPermissions(listing), ownerPermission(1, ed25519Signer(0x0a)))...))
	assert.EqualError(t, err, "stored permission keys too large: 32800 bytes, the limit is 32768")
	assert.Equal(t, setPerms, acc.setPermsCalls)
	assert.Len(t, acc.storage, fits)
}

func TestDroppedPermissionKeys_AreTheUnlistedStoredKeysInKeyOrder(t *testing.T) {
	t.Parallel()

	stored := make(map[string]keyid.Algorithm)
	listed := make(map[string]keyid.Algorithm)
	for _, b := range []byte{0x90, 0x10, 0xf0, 0x30, 0x70, 0x50, 0xd0, 0xb0} {
		stored[string(bytes.Repeat([]byte{b}, 32))] = keyid.MLDSA44
	}
	listed[string(bytes.Repeat([]byte{0x30}, 32))] = keyid.MLDSA44
	listed[string(bytes.Repeat([]byte{0xd0}, 32))] = keyid.MLDSA44
	listed[string(bytes.Repeat([]byte{0x0a}, 32))] = keyid.Ed25519

	want := make([][]byte, 0)
	for _, b := range []byte{0x10, 0x50, 0x70, 0x90, 0xb0, 0xf0} {
		want = append(want, bytes.Repeat([]byte{b}, 32))
	}
	for range 20 { // map order changes between runs; the result must not
		assert.Equal(t, want, droppedPermissionKeys(stored, listed))
	}
}

func TestUpdatePermission_DropsEveryUnlistedKey(t *testing.T) {
	t.Parallel()

	a, b := newPQKey(t, 1), newPQKey(t, 2)
	acc := newPQAccount()
	accKapp := newPQAccountsKapp(t, acc, true)
	_, err := accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(3, ed25519Signer(0x0a), a.withProof(1), b.withProof(1))))
	require.NoError(t, err)
	require.Len(t, acc.storage, 2)

	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(1, ed25519Signer(0x0a))))
	require.NoError(t, err)
	assert.Empty(t, acc.storage)
}

func TestUpdatePermission_ReportsADataTrieWriteError(t *testing.T) {
	t.Parallel()

	key := newPQKey(t, 1)
	acc := newPQAccount()
	acc.stub.SaveKeyValueCalled = func([]byte, []byte) error { return errSaveFailed }
	code, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1))))
	assert.ErrorIs(t, err, errSaveFailed)
	assert.Equal(t, transaction.Transaction_SaveAccountError, code)
}

func TestUpdatePermission_AnAccountWithPostQuantumKeysMustListItsOwner(t *testing.T) {
	t.Parallel()

	key := newPQKey(t, 1)
	contract := bytes.Repeat([]byte{0x0c}, 32)
	hybridOwner := update(ownerPermission(1, ed25519Signer(0x0a), &transaction.AccKey{Address: contract, Weight: 1}, key.withProof(1)))
	keyInAUserPermission := update(ownerPermission(1, ed25519Signer(0x0a)), userPermission(key.withProof(1)))
	cases := map[string]struct {
		registered *transaction.UpdateAccountPermissionContract
		authorizer []byte
		update     *transaction.UpdateAccountPermissionContract
	}{
		"only a user permission":            {hybridOwner, pqOwnerAddress, update(userPermission(ed25519Signer(0x0b)))},
		"a user permission keeps the key":   {hybridOwner, pqOwnerAddress, update(userPermission(key.byID(1)))},
		"a contract updating the account":   {hybridOwner, contract, update(userPermission(ed25519Signer(0x0b)))},
		"the key only in a user permission": {keyInAUserPermission, pqOwnerAddress, update(userPermission(ed25519Signer(0x0b)))},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			acc := newPQAccount()
			accKapp := newPQAccountsKapp(t, acc, true)
			_, err := accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, c.registered)
			require.NoError(t, err)

			code, err := accKapp.UpdatePermission(c.authorizer, pqOwnerAddress, c.update)
			require.ErrorIs(t, err, ErrOwnerPermissionRequired)
			assert.EqualError(t, err, "owner permission required: the account stores post-quantum keys")
			assert.Equal(t, transaction.Transaction_ParameterInvalid, code)
			assert.Equal(t, 1, acc.setPermsCalls, "permissions untouched")
			assert.Equal(t, key.publicKey, acc.storedKey(key.id))
		})
	}
}

func TestUpdatePermission_WithoutStoredKeysOrBeforeTheFork_TheOwnerDefaultsAsBefore(t *testing.T) {
	t.Parallel()

	key := newPQKey(t, 1)
	cases := map[string]struct {
		current []*state.Permission
		pqFork  bool
	}{
		"no stored key":   {nil, true},
		"before the fork": {[]*state.Permission{{Type: state.Permission_Owner, Threshold: 1, Signers: []*state.Key{{Address: key.id, Weight: 1, Algorithm: uint32(keyid.MLDSA44)}}}}, false},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			acc := newPQAccount()
			acc.permissions = c.current
			code, err := newPQAccountsKapp(t, acc, c.pqFork).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
				update(userPermission(ed25519Signer(0x0b))))
			require.NoError(t, err)
			require.Equal(t, transaction.Transaction_Ok, code)
			require.Len(t, acc.permissions, 2)
			assert.Equal(t, state.Permission_Owner, acc.permissions[1].Type)
			assert.Equal(t, []*state.Key{{Address: pqOwnerAddress, Weight: 1}}, acc.permissions[1].Signers)
		})
	}
}
