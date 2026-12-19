package accounts

import (
	"bytes"
	"crypto/mldsa"
	"errors"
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
	proof, err := private.SignDeterministic(message, &mldsa.Options{Context: mldsa44.Context})
	require.NoError(t, err)
	return pqKey{publicKey: public, id: id, proof: proof}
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
	return acc.storage[string(pqKeyStorageKey(id))]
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

	key := newPQKey(t, 1)
	withFields, plain := newPQAccount(), newPQAccount()

	code, err := newPQAccountsKapp(t, withFields, false).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1))))
	require.NoError(t, err)
	require.Equal(t, transaction.Transaction_Ok, code)

	code, err = newPQAccountsKapp(t, plain, false).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), &transaction.AccKey{Address: key.id, Weight: 1})))
	require.NoError(t, err)
	require.Equal(t, transaction.Transaction_Ok, code)

	assert.Equal(t, plain.permissions, withFields.permissions, "as v1.7 stores it")
	assert.Equal(t, uint32(0), withFields.signer(0, 1).Algorithm)
	assert.Empty(t, withFields.storage)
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

	cases := map[string]struct {
		signer *transaction.AccKey
		want   error
	}{
		"no proof":                  {noProof, ErrInvalidSignerProof},
		"another key's proof":       {otherProof, ErrInvalidSignerProof},
		"public key one byte short": {shortKey, ErrInvalidSignerPublicKey},
		"address not the key id":    {wrongID, ErrInvalidSignerPublicKey},
		"new key without its bytes": {noKey, ErrInvalidSignerPublicKey},
		"ML-DSA-65 not enabled":     {notEnabled, ErrSignerAlgorithmNotEnabled},
		"unknown algorithm":         {unknown, ErrSignerAlgorithmNotEnabled},
		"negative algorithm":        {negative, ErrSignerAlgorithmNotEnabled},
		"ed25519 with a public key": {edWithKey, ErrUnexpectedSignerKeyBytes},
		"ed25519 with a proof":      {edWithProof, ErrUnexpectedSignerKeyBytes},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			acc := newPQAccount()
			code, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
				update(ownerPermission(1, ed25519Signer(0x0a), c.signer)))
			assert.ErrorIs(t, err, c.want)
			assert.Equal(t, transaction.Transaction_ParameterInvalid, code)
			assert.Zero(t, acc.setPermsCalls, "permissions unchanged")
			assert.Empty(t, acc.storage, "nothing written")
		})
	}
}

func TestUpdatePermission_AStoredKeyIsNamedByIDOnly(t *testing.T) {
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

	// resending the bytes of a stored key is refused, even when they match
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1))))
	assert.ErrorIs(t, err, ErrUnexpectedSignerKeyBytes)

	// so is listing it under another algorithm
	other := key.byID(1)
	other.Algorithm = transaction.SignatureAlgorithm_SigMLDSA65
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(2, ed25519Signer(0x0a), other)))
	assert.ErrorIs(t, err, ErrSignerAlgorithmNotEnabled)
}

func TestUpdatePermission_AKeyInTwoPermissionsCarriesItsBytesOnce(t *testing.T) {
	t.Parallel()

	key := newPQKey(t, 1)

	acc := newPQAccount()
	_, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1)), userPermission(key.byID(1))))
	require.NoError(t, err)
	assert.Len(t, acc.storage, 1)

	acc = newPQAccount()
	_, err = newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1)), userPermission(key.withProof(1))))
	assert.ErrorIs(t, err, ErrUnexpectedSignerKeyBytes)

	// one address can't be both an ML-DSA-44 key and an ed25519 signer
	acc = newPQAccount()
	_, err = newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, ed25519Signer(0x0a), key.withProof(1)), userPermission(&transaction.AccKey{Address: key.id, Weight: 1})))
	assert.ErrorIs(t, err, ErrSignerAlgorithmMismatch)
	assert.Empty(t, acc.storage)
}

func TestUpdatePermission_OneAddressIsOneSignerWhateverItsAlgorithm(t *testing.T) {
	t.Parallel()

	key := newPQKey(t, 1)
	acc := newPQAccount()
	code, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(2, key.withProof(1), &transaction.AccKey{Address: key.id, Weight: 1})))
	assert.Error(t, err)
	assert.Equal(t, transaction.Transaction_ParameterInvalid, code)
	assert.Empty(t, acc.storage)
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

	perKey, _ := keyid.MLDSA44.PublicKeySize()
	fits := core.MaxStoredPermissionKeyBytes / perKey
	require.Equal(t, 24, fits)

	permissions := make([]*transaction.AccPermission, 0)
	signers := make([]*transaction.AccKey, 0)
	for i := 0; i <= fits; i++ {
		signer := newPQKey(t, byte(i+1)).withProof(1)
		signer.Proof = nil // the cap is checked first, so no proof is ever verified
		signers = append(signers, signer)
		if len(signers) == core.MaxPermissionSigners || i == fits {
			permissions = append(permissions, userPermission(signers...))
			signers = make([]*transaction.AccKey, 0)
		}
	}
	permissions = append(permissions, ownerPermission(1, ed25519Signer(0x0a)))

	acc := newPQAccount()
	_, err := newPQAccountsKapp(t, acc, true).UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(permissions...))
	assert.ErrorIs(t, err, ErrPermissionKeysTooLarge)
	assert.Empty(t, acc.storage)
}

func TestPQKeyStorageKey_IsUnderAProtectedPrefix(t *testing.T) {
	t.Parallel()

	key := pqKeyStorageKey(bytes.Repeat([]byte{1}, 32))
	assert.True(t, bytes.HasPrefix(key, []byte(kapps.ProtectedKLVKeyPrefix)), "contracts can't write it")
	assert.Equal(t, "KLV-PQKEY/", string(key[:10]))
	assert.Len(t, key, 10+32)
}

func TestUpdatePermission_DropsSeveralKeysInKeyOrder(t *testing.T) {
	t.Parallel()

	a, b := newPQKey(t, 1), newPQKey(t, 2)
	acc := newPQAccount()
	accKapp := newPQAccountsKapp(t, acc, true)
	_, err := accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress,
		update(ownerPermission(3, ed25519Signer(0x0a), a.withProof(1), b.withProof(1))))
	require.NoError(t, err)
	require.Len(t, acc.storage, 2)

	removed := make([][]byte, 0)
	save := acc.stub.SaveKeyValueCalled
	acc.stub.SaveKeyValueCalled = func(key, value []byte) error {
		removed = append(removed, key)
		return save(key, value)
	}
	_, err = accKapp.UpdatePermission(pqOwnerAddress, pqOwnerAddress, update(ownerPermission(1, ed25519Signer(0x0a))))
	require.NoError(t, err)
	assert.Empty(t, acc.storage)
	require.Len(t, removed, 2)
	assert.Negative(t, bytes.Compare(removed[0], removed[1]))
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
